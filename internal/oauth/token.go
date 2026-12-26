package oauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// Lifetimes of a code exchange's grant (ADR 0002 §11, ADR 0011 §3).
const (
	// connectionTTL is how long a connection lives after its code was
	// created.
	connectionTTL = 30 * 24 * time.Hour
	// accessTTL is how long an access token lives, at most: it also ends
	// at its connection's expiry.
	accessTTL = time.Hour
)

// Bounds of a code_verifier (RFC 7636 §4.1).
const (
	minVerifierLen = 43
	maxVerifierLen = 128
)

// tokenTypeBearer is the token_type of every answer (ADR 0011 §15).
const tokenTypeBearer = "Bearer"

// TokenResponse is a successful token answer (RFC 6749 §5.1, ADR 0011
// §15). The adapter sends it as JSON with Cache-Control: no-store and
// Pragma: no-cache.
type TokenResponse struct {
	AccessToken string `json:"access_token"`
	// TokenType is always "Bearer".
	TokenType string `json:"token_type"`
	// ExpiresIn is the whole seconds until the access token expires: 3600
	// when more than an hour of its connection remains.
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	// Scope is always "docs:read".
	Scope string `json:"scope"`
}

// Token answers POST /oauth/token (RFC 6749 §3.2, ADR 0011 §11–13 and
// §15). form is the request body as the adapter parsed it, and creds the
// client's credentials as it read them from the header and the body.
//
// The client authenticates first (authenticateClient). Then grant_type
// picks the grant: authorization_code exchanges a code (exchangeCode),
// refresh_token refreshes (refreshGrant); a missing or empty grant_type
// answers invalid_request, and any other unsupported_grant_type. A
// parameter sent more than once answers invalid_request (RFC 6749 §3.2)
// before anything is read or written.
func (s *Service) Token(ctx context.Context, form url.Values, creds ClientCredentials) (TokenResponse, *TokenError) {
	for _, key := range []string{"grant_type", "client_id", "client_secret"} {
		if len(form[key]) > 1 {
			return TokenResponse{}, tokenError(http.StatusBadRequest, errInvalidRequest, descRepeatedParam)
		}
	}
	client, terr := s.authenticateClient(ctx, creds)
	if terr != nil {
		return TokenResponse{}, terr
	}
	switch form.Get("grant_type") {
	case "":
		return TokenResponse{}, tokenError(http.StatusBadRequest, errInvalidRequest, descGrantTypeMissing)
	case grantAuthorizationCode:
		return s.exchangeCode(ctx, form, client)
	case grantRefreshToken:
		return s.refreshGrant(ctx, form, client)
	default:
		return TokenResponse{}, tokenError(http.StatusBadRequest, errUnsupportedGrantType, descGrantType)
	}
}

// exchangeCode is the authorization_code grant (RFC 6749 §4.1.3, RFC 7636
// §4.6) by the rules of ADR 0011 §11, for client, already authenticated:
//
//   - A missing code, or code, redirect_uri, code_verifier or resource
//     sent more than once, answers invalid_request and changes nothing.
//   - An unknown code, or a code of another client, answers invalid_grant
//     and changes nothing, so the code stays unused. It is found out on the
//     readers first (knownCode), without a write transaction (ADR 0037 §4).
//   - The rest is one write transaction, whose times all come from one
//     clock reading inside it (ADR 0037 §2). A code whose row cleanup has
//     deleted, but from which a connection of this client was made, was
//     used already: that connection is revoked, as below (ADR 0037 §3).
//   - The code is marked used only if it was unused. If it was used
//     already, the connection made from it is revoked (revokeConnection),
//     the transaction commits, and the answer is invalid_grant (ADR 0002
//     §10).
//   - Otherwise the code must be unexpired; redirect_uri must be sent and
//     equal the one of the authorization request; code_verifier must be
//     43 to 128 unreserved characters whose S256 is the code_challenge;
//     resource, when sent, must equal the code's; and the allowlist must
//     admit the person. A failed check commits the code as used, so a
//     code is never tried twice, and answers invalid_grant.
//   - On success it creates the connection (created_at the code's,
//     expires_at 30 days later), an access token (1 hour, capped at the
//     connection's expiry) and a refresh token (the connection's expiry),
//     and sets the client's completed_at if unset.
//
// An empty parameter counts as absent (RFC 6749 §3.1). A store failure
// rolls the transaction back, is logged without the request's values and
// answers server_error. The code, tokens and verifier never enter a log
// line or an error (ADR 0011 §17).
func (s *Service) exchangeCode(ctx context.Context, form url.Values, client Client) (TokenResponse, *TokenError) {
	for _, key := range []string{"code", "redirect_uri", "code_verifier", "resource"} {
		if len(form[key]) > 1 {
			return TokenResponse{}, tokenError(http.StatusBadRequest, errInvalidRequest, descRepeatedParam)
		}
	}
	code := form.Get("code")
	if code == "" {
		return TokenResponse{}, tokenError(http.StatusBadRequest, errInvalidRequest, descCodeMissing)
	}
	invalidGrant := tokenError(http.StatusBadRequest, errInvalidGrant, descGrant)
	if !auth.ValidToken(code) {
		// No code has this form, so it is unknown.
		return TokenResponse{}, invalidGrant
	}
	hash := auth.HashToken(code)
	known, err := s.knownCode(ctx, hash, client)
	if err != nil {
		return s.tokenFailed(ctx, "look up code", err)
	}
	if !known {
		return TokenResponse{}, invalidGrant
	}
	access, err := auth.NewToken()
	if err != nil {
		return s.tokenFailed(ctx, "new access token", err)
	}
	refresh, err := auth.NewToken()
	if err != nil {
		return s.tokenFailed(ctx, "new refresh token", err)
	}

	var resp TokenResponse
	var terr *TokenError
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		now := s.clock.Now()
		resp, terr = TokenResponse{}, nil
		c, found, err := s.repo.CodeByHash(ctx, hash)
		if err != nil {
			return err
		}
		if !found {
			terr = invalidGrant
			return s.revokeReusedCode(ctx, hash, client, now)
		}
		if c.ClientRowID != client.RowID {
			terr = invalidGrant
			return nil
		}
		used, err := s.repo.UseCode(ctx, hash, now)
		if err != nil {
			return err
		}
		if !used {
			terr = invalidGrant
			return s.revokeReusedCode(ctx, hash, client, now)
		}
		if !s.codeGrantHolds(c, now, form) {
			terr = invalidGrant
			return nil
		}

		conn := Connection{
			ClientRowID:  client.RowID,
			CodeHash:     hash,
			RedirectURI:  c.RedirectURI,
			Email:        c.Email,
			HostedDomain: c.HostedDomain,
			Resource:     c.Resource,
			Scope:        c.Scope,
			CreatedAt:    c.CreatedAt,
			ExpiresAt:    c.CreatedAt.Add(connectionTTL),
		}
		if conn.ID, err = s.repo.CreateConnection(ctx, conn); err != nil {
			return err
		}
		accessExpiry := now.Add(accessTTL)
		if conn.ExpiresAt.Before(accessExpiry) {
			accessExpiry = conn.ExpiresAt
		}
		for _, t := range []Token{
			{Hash: auth.HashToken(access), ConnectionID: conn.ID, Kind: KindAccess, CreatedAt: now, ExpiresAt: accessExpiry},
			{Hash: auth.HashToken(refresh), ConnectionID: conn.ID, Kind: KindRefresh, CreatedAt: now, ExpiresAt: conn.ExpiresAt},
		} {
			if err := s.repo.InsertToken(ctx, t); err != nil {
				return err
			}
		}
		if err := s.repo.MarkCompleted(ctx, client.RowID, now); err != nil {
			return err
		}
		resp = TokenResponse{
			AccessToken:  access,
			TokenType:    tokenTypeBearer,
			ExpiresIn:    int64(accessExpiry.Sub(now) / time.Second),
			RefreshToken: refresh,
			Scope:        ScopeDocsRead,
		}
		return nil
	})
	if err != nil {
		return s.tokenFailed(ctx, "exchange code", err)
	}
	return resp, terr
}

// knownCode reports whether hash names a code that client may present: a
// code issued to client, used, expired or not, or one that cleanup has
// deleted but from which a connection of client was made. It reads on the
// reader connections, so that a made-up or foreign code does not take the
// writer (ADR 0037 §4). true decides nothing: the write transaction reads
// the code again.
func (s *Service) knownCode(ctx context.Context, hash []byte, client Client) (bool, error) {
	c, found, err := s.repo.CodeByHash(ctx, hash)
	if err != nil {
		return false, err
	}
	if found {
		return c.ClientRowID == client.RowID, nil
	}
	conn, found, err := s.repo.ConnectionByCode(ctx, hash)
	if err != nil || !found {
		return false, err
	}
	return conn.ClientRowID == client.RowID, nil
}

// revokeReusedCode revokes the connection made from the code of hash at
// at, if one was made for client (ADR 0011 §11, ADR 0037 §3). It runs in
// the exchange's Write.
func (s *Service) revokeReusedCode(ctx context.Context, hash []byte, client Client, at time.Time) error {
	conn, found, err := s.repo.ConnectionByCode(ctx, hash)
	if err != nil || !found || conn.ClientRowID != client.RowID {
		return err
	}
	return s.revokeConnection(ctx, conn.ID, at)
}

// codeGrantHolds reports whether the exchange in form may redeem c at now
// (ADR 0011 §11): c is unexpired, redirect_uri is sent and equal to c's,
// code_verifier is valid and matches c's challenge, resource is absent or
// c's, and the allowlist admits c's person.
func (s *Service) codeGrantHolds(c Code, now time.Time, form url.Values) bool {
	if !now.Before(c.ExpiresAt) {
		return false
	}
	if redirect := form.Get("redirect_uri"); redirect == "" || redirect != c.RedirectURI {
		return false
	}
	if !verifierMatches(form.Get("code_verifier"), c.Challenge) {
		return false
	}
	if resource := form.Get("resource"); resource != "" && resource != c.Resource {
		return false
	}
	_, err := s.allowlist.Check(c.Email, c.HostedDomain)
	return err == nil
}

// verifierMatches reports whether verifier is a code_verifier of 43 to 128
// unreserved characters (RFC 7636 §4.1) whose S256 transform is challenge
// (RFC 7636 §4.6), comparing in constant time.
func verifierMatches(verifier, challenge string) bool {
	if len(verifier) < minVerifierLen || len(verifier) > maxVerifierLen {
		return false
	}
	for i := 0; i < len(verifier); i++ {
		c := verifier[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') &&
			c != '-' && c != '.' && c != '_' && c != '~' {
			return false
		}
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}

// tokenFailed logs err, which holds no code, token, verifier or person,
// under op (logFault), and returns the server error.
func (s *Service) tokenFailed(ctx context.Context, op string, err error) (TokenResponse, *TokenError) {
	s.logFault(ctx, "oauth: token: "+op, err)
	return TokenResponse{}, tokenError(http.StatusInternalServerError, errServerError, descTokenServerError)
}

// logFault logs err, a store fault or an ended wait met while answering a
// request with ctx, under msg: at error level, or at debug level once ctx
// has ended, since a client that went away is not a fault of the server.
// Neither msg nor err may hold a code, token, client or person.
func (s *Service) logFault(ctx context.Context, msg string, err error) {
	level := slog.LevelError
	if ctx.Err() != nil {
		level = slog.LevelDebug
	}
	s.log.LogAttrs(context.WithoutCancel(ctx), level, msg, slog.Any("err", err))
}
