package oauth

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// codeTTL is how long an authorization code lives (ADR 0011 §3).
const codeTTL = 10 * time.Minute

// errAccessDenied is the error a refused authorization redirects with
// (RFC 6749 §4.1.2.1, ADR 0011 §7).
const errAccessDenied = "access_denied"

// errClientGone is returned inside the code's Write when the client was
// deleted after the request was stored, so that nothing is written.
var errClientGone = errors.New("oauth: client deleted")

// errRequestExpired is returned inside the code's Write when the pending
// request expired during the wait for the writer, so that nothing is
// written.
var errRequestExpired = errors.New("oauth: request expired")

// DecideOutcome is the result of Decide: RedirectTo or ShowPage.
type DecideOutcome interface {
	isDecideOutcome()
}

func (ShowPage) isDecideOutcome()   {}
func (RedirectTo) isDecideOutcome() {}

// Decide answers the pending request requestID with the person's
// decision, posted from the consent page (ADR 0011 §7, ADR 0002 §10). The
// HTTP adapter has already checked the web session and the consent token;
// p is that session's person.
//
// The answer consumes the request first, whatever it is, so a request is
// answered once: a request that is unknown, older than 10 minutes, already
// answered or lost to a restart shows PageExpired.
//
// Deny (allow false) redirects to the request's redirect_uri with
// error=access_denied, state (when one was sent) and iss (RFC 9207).
//
// Allow checks p against the allowlist (ADR 0007 §1). A person it refuses
// gets no code, and the client is told access_denied as for Deny. Then,
// in one write transaction, the client is read again and a code is stored
// by its SHA-256 hash, bound to the client, the redirect_uri as sent, the
// code_challenge, resource, scope, p's email and hd, and expiring 10
// minutes after the transaction's clock reading (ADR 0011 §3, ADR 0037
// §2). By that reading a pending request whose 10 minutes ended during the
// wait for the writer shows PageExpired, and a client deleted meanwhile
// shows PageUnknownApp; both store nothing. The answer redirects
// with code, state (when one was sent) and iss. A store failure is logged
// and shows PageCannotComplete.
//
// The code itself is never stored, logged or put in an error (ADR 0011
// §17).
func (s *Service) Decide(ctx context.Context, requestID string, p auth.Principal, allow bool) DecideOutcome {
	req, ok := s.TakeRequest(requestID)
	if !ok {
		return ShowPage{Page: PageExpired}
	}
	answer := func(params url.Values) DecideOutcome {
		params.Set("iss", s.publicURL)
		if req.State != "" {
			params.Set("state", req.State)
		}
		return RedirectTo{URL: clientRedirect(req.RedirectURI, params)}
	}
	deny := func() DecideOutcome { return answer(url.Values{"error": {errAccessDenied}}) }

	if !allow {
		return deny()
	}
	if _, err := s.allowlist.Check(p.Email, p.HostedDomain); err != nil {
		return deny()
	}

	code, err := auth.NewToken()
	if err != nil {
		return s.decideFailed(ctx, err)
	}
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		now := s.clock.Now()
		if expired(req, now) {
			return errRequestExpired
		}
		_, found, err := s.repo.ClientByRowID(ctx, req.ClientRowID)
		if err != nil {
			return err
		}
		if !found {
			return errClientGone
		}
		return s.repo.InsertCode(ctx, Code{
			Hash:         auth.HashToken(code),
			ClientRowID:  req.ClientRowID,
			RedirectURI:  req.RedirectURI,
			Challenge:    req.Challenge,
			Resource:     req.Resource,
			Scope:        req.Scope,
			Email:        p.Email,
			HostedDomain: p.HostedDomain,
			CreatedAt:    now,
			ExpiresAt:    now.Add(codeTTL),
		})
	})
	if errors.Is(err, errRequestExpired) {
		return ShowPage{Page: PageExpired}
	}
	if errors.Is(err, errClientGone) {
		return ShowPage{Page: PageUnknownApp}
	}
	if err != nil {
		return s.decideFailed(ctx, err)
	}
	return answer(url.Values{"code": {code}})
}

// decideFailed logs err, which holds no code, state or person, and shows
// PageCannotComplete.
func (s *Service) decideFailed(ctx context.Context, err error) DecideOutcome {
	s.log.ErrorContext(ctx, "oauth: consent: issue code", slog.Any("err", err))
	return ShowPage{Page: PageCannotComplete}
}
