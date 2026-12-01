package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// Lifetimes and limits of ADR 0007 §2–4.
const (
	// loginTTL is how long a sealed login cookie, pending or outcome, opens.
	loginTTL = 10 * time.Minute
	// sessionTTL is how long a session lasts from sign-in, never extended.
	sessionTTL = 7 * 24 * time.Hour
	// writeTimeout bounds each Transactor.Write of this service.
	writeTimeout = 5 * time.Second
	// maxExchanges is how many code exchanges may run at once.
	maxExchanges = 4
	// defaultSlotWait is how long a callback waits for an exchange slot.
	defaultSlotWait = 5 * time.Second
	// exchangeTimeout bounds one Exchange once it holds a slot.
	exchangeTimeout = 10 * time.Second
)

// Reason codes of a sign-in that did not succeed. They are the only detail
// of a failure that may be logged at info; the email, the raw error
// parameter and the provider's error text never are.
const (
	ReasonLoginCookieInvalid = "login_cookie_invalid"
	ReasonLoginReused        = "login_reused"
	ReasonStateMismatch      = "state_mismatch"
	ReasonProviderError      = "provider_error"
	ReasonExchangeFailed     = "exchange_failed"
	ReasonEmailNotVerified   = "email_not_verified"
	ReasonNotAllowed         = "not_allowed"
	ReasonStoreError         = "store_error"
	ReasonBusy               = "busy"
	ReasonRateLimited        = "rate_limited"
	// ReasonCancelled: the callback's context ended while it waited for
	// an exchange slot, usually because the browser went away.
	ReasonCancelled = "cancelled"
	// ReasonProviderUnavailable: the identity provider could not start a
	// sign-in (ErrProviderUnavailable).
	ReasonProviderUnavailable = "provider_unavailable"
	// ReasonStartFailed: a sign-in could not start for any other reason,
	// such as crypto/rand or sealing.
	ReasonStartFailed = "start_failed"
)

var (
	// ErrLoginFailed reports a sign-in that failed for any reason other
	// than the allowlist; the Finish holds the reason code.
	ErrLoginFailed = errors.New("auth: sign-in failed")

	// ErrProviderUnavailable reports that the identity provider could not
	// start a sign-in, for example because discovery failed.
	ErrProviderUnavailable = errors.New("auth: identity provider unavailable")
)

// ServiceDeps are what a Service is built from. Every field is required.
type ServiceDeps struct {
	Sessions  SessionStore
	Provider  IdentityProvider
	Tx        store.Transactor
	Clock     clock.Clock
	Allowlist Allowlist
	Sealer    *LoginSealer
}

// Service runs web sign-in and sessions (ADR 0002 §4–5, ADR 0007 §1–4). It
// is safe for concurrent use.
type Service struct {
	sessions  SessionStore
	provider  IdentityProvider
	tx        store.Transactor
	clock     clock.Clock
	allowlist Allowlist
	sealer    *LoginSealer

	// seal seals login payloads; tests replace it to make sealing fail.
	seal func(LoginPayload) (string, error)
	// slots holds one value per code exchange running.
	slots chan struct{}
	// slotWait is how long FinishLogin waits for a free slot.
	slotWait time.Duration
}

// NewService returns a Service over d. It panics when a required
// dependency is nil, so a wiring mistake fails at start, not at the first
// sign-in.
func NewService(d ServiceDeps) *Service {
	for _, dep := range []struct {
		name    string
		missing bool
	}{
		{"Sessions", d.Sessions == nil},
		{"Provider", d.Provider == nil},
		{"Tx", d.Tx == nil},
		{"Clock", d.Clock == nil},
		{"Sealer", d.Sealer == nil},
	} {
		if dep.missing {
			panic("auth: NewService: ServiceDeps." + dep.name + " is nil")
		}
	}
	return &Service{
		sessions:  d.Sessions,
		provider:  d.Provider,
		tx:        d.Tx,
		clock:     d.Clock,
		allowlist: d.Allowlist,
		sealer:    d.Sealer,
		seal:      d.Sealer.Seal,
		slots:     make(chan struct{}, maxExchanges),
		slotWait:  defaultSlotWait,
	}
}

// Finish is how a callback ends.
//
// On success SessionID is the new session cookie value (43 characters) and
// OutcomeCookie is empty: the login cookie is cleared. Otherwise SessionID
// is empty and OutcomeCookie is the sealed refused or failed outcome that
// replaces the login cookie; it is empty only when sealing failed. ReturnTo
// is where the browser goes next: the pending target, or "/" when none
// could be read. Reason is the reason code of a failure, empty on success.
type Finish struct {
	SessionID     string
	OutcomeCookie string
	ReturnTo      string
	Reason        string
}

// SignInState is the outcome GET /oauth/google/result reports (ADR 0007 §2).
type SignInState string

// The states of ADR 0007 §2.
const (
	SignInRefused SignInState = "refused"
	SignInFailed  SignInState = "failed"
	SignInNone    SignInState = "none"
)

// Result is the outcome of the last sign-in in a browser. Email is set for
// SignInRefused only. ReturnTo is the target the login cookie holds, set for
// SignInRefused and SignInFailed only, so a page built on a server-built
// target shows an outcome only when it is its own (ADR 0011 §6).
type Result struct {
	State    SignInState
	Email    string
	ReturnTo string
}

// StartLogin begins a sign-in that returns to target. It makes a random
// state, nonce and PKCE verifier, seals them with the target in a pending
// login cookie that opens for 10 minutes, and asks the provider for the URL
// to send the browser to. A target whose cookie would be too large becomes
// "/" (ADR 0007 §7). Nothing is written to the database.
//
// When the provider cannot start a sign-in, StartLogin returns an error
// matching ErrProviderUnavailable, an empty redirectURL and, as
// loginCookie, a sealed failed outcome for the same target, so the sign-in
// screen can say the sign-in did not finish.
func (s *Service) StartLogin(ctx context.Context, target ReturnTarget) (loginCookie, redirectURL string, err error) {
	var tokens [3]string
	for i := range tokens {
		if tokens[i], err = NewToken(); err != nil {
			return "", "", fmt.Errorf("auth: start login: %w", err)
		}
	}
	state, nonce, verifier := tokens[0], tokens[1], tokens[2]

	pending := LoginPayload{
		Kind:     LoginPending,
		State:    state,
		Nonce:    nonce,
		Verifier: verifier,
		ReturnTo: target.String(),
		Exp:      s.clock.Now().Add(loginTTL),
	}
	loginCookie, err = s.seal(pending)
	if errors.Is(err, ErrSealTooLarge) {
		pending.ReturnTo = RootTarget().String()
		loginCookie, err = s.seal(pending)
	}
	if err != nil {
		return "", "", fmt.Errorf("auth: start login: %w", err)
	}

	// No Write is open here, so the provider's network calls hold no
	// writer.
	redirectURL, err = s.provider.AuthCodeURL(ctx, state, nonce, verifier)
	if err != nil {
		failed, _ := s.outcome(LoginPayload{Kind: LoginFailed, ReturnTo: pending.ReturnTo})
		return failed, "", fmt.Errorf("%w: %w", ErrProviderUnavailable, err)
	}
	return loginCookie, redirectURL, nil
}

// FinishLogin completes the sign-in in loginCookie with the provider's
// callback parameters state, code and oauthError (the raw "error"
// parameter). oldSession is the session cookie the browser already holds,
// if any; a valid one is replaced (ADR 0007 §4).
//
// In order: the cookie must open and be pending; state must match it,
// compared in constant time before anything else is done with the callback;
// oauthError must be empty and code set; the code exchange must succeed
// within its slot (at most 4 at once, a 5 s wait for a slot, 10 s for the
// exchange); the email must be verified; the allowlist must admit it. Only
// then does one Write delete oldSession and insert the new session, valid 7
// days. A refused or failed sign-in writes nothing.
//
// A refusal returns ErrNotAllowed and a refused outcome carrying the
// lower-cased email; any other failure returns an error matching
// ErrLoginFailed and a failed outcome. Neither the Finish nor the error
// carries the provider's error text; a store error is wrapped.
func (s *Service) FinishLogin(ctx context.Context, loginCookie, state, code, oauthError, oldSession string) (Finish, error) {
	p, err := s.sealer.Open(loginCookie, s.clock.Now())
	if err != nil {
		return s.failed(RootTarget().String(), ReasonLoginCookieInvalid), loginFailed(ReasonLoginCookieInvalid)
	}
	returnTo := p.ReturnTo
	if returnTo == "" {
		returnTo = RootTarget().String()
	}
	if p.Kind != LoginPending {
		return s.failed(returnTo, ReasonLoginReused), loginFailed(ReasonLoginReused)
	}
	if p.State == "" || subtle.ConstantTimeCompare([]byte(state), []byte(p.State)) != 1 {
		return s.failed(returnTo, ReasonStateMismatch), loginFailed(ReasonStateMismatch)
	}
	// A callback without a code is a provider error too, and takes no slot.
	if oauthError != "" || code == "" {
		return s.failed(returnTo, ReasonProviderError), loginFailed(ReasonProviderError)
	}

	id, reason := s.exchange(ctx, code, p.Verifier, p.Nonce)
	if reason != "" {
		return s.failed(returnTo, reason), loginFailed(reason)
	}
	if !id.EmailVerified {
		return s.failed(returnTo, ReasonEmailNotVerified), loginFailed(ReasonEmailNotVerified)
	}
	if _, err := s.allowlist.Check(id.Email, id.HostedDomain); err != nil {
		cookie, to := s.outcome(LoginPayload{Kind: LoginRefused, Email: refusedEmail(id.Email), ReturnTo: returnTo})
		return Finish{OutcomeCookie: cookie, ReturnTo: to, Reason: ReasonNotAllowed}, err
	}

	sessionID, err := s.createSession(ctx, id, oldSession)
	if err != nil {
		return s.failed(returnTo, ReasonStoreError), fmt.Errorf("%w (%s): %w", ErrLoginFailed, ReasonStoreError, err)
	}
	return Finish{SessionID: sessionID, ReturnTo: returnTo}, nil
}

// RejectLogin ends the sign-in in loginCookie without looking at the
// callback, for a callback refused before it reaches FinishLogin (reason
// rate_limited). It returns a failed outcome for the cookie's target, or
// for "/" when the cookie cannot be read.
func (s *Service) RejectLogin(loginCookie, reason string) Finish {
	returnTo := RootTarget().String()
	if p, err := s.sealer.Open(loginCookie, s.clock.Now()); err == nil && p.ReturnTo != "" {
		returnTo = p.ReturnTo
	}
	return s.failed(returnTo, reason)
}

// Authenticate returns the person a session cookie value signs in, with the
// session's hd as HostedDomain. A value that is not a 43-character token,
// an unknown or expired session, give ErrSessionNotFound; a session whose
// email the allowlist no longer admits gives ErrNotAllowed, and its row is
// left in place. Any other error is the store's, passed through, so a
// transient fault never reads as signed out.
func (s *Service) Authenticate(ctx context.Context, session string) (Principal, error) {
	if !ValidToken(session) {
		return Principal{}, ErrSessionNotFound
	}
	sess, err := s.sessions.SessionByHash(ctx, HashToken(session), s.clock.Now())
	if err != nil {
		return Principal{}, err
	}
	role, err := s.allowlist.Check(sess.Email, sess.HostedDomain)
	if err != nil {
		return Principal{}, err
	}
	return Principal{Email: sess.Email, Name: sess.Name, HostedDomain: sess.HostedDomain, Role: role}, nil
}

// SignOut deletes the session of a cookie value in one Write with a 5 s
// deadline. A value that is not a token names no session; nothing is
// written and SignOut returns nil.
func (s *Service) SignOut(ctx context.Context, session string) error {
	if !ValidToken(session) {
		return nil
	}
	hash := HashToken(session)
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if err := s.tx.Write(ctx, func(ctx context.Context) error {
		return s.sessions.DeleteSession(ctx, hash)
	}); err != nil {
		return fmt.Errorf("auth: sign out: %w", err)
	}
	return nil
}

// SignInResult reads the outcome in a login cookie: refused with the email,
// failed, or none for a pending, unreadable, expired or missing cookie. A
// refused or failed outcome carries its target, "/" when it holds none.
func (s *Service) SignInResult(loginCookie string) Result {
	p, err := s.sealer.Open(loginCookie, s.clock.Now())
	if err != nil {
		return Result{State: SignInNone}
	}
	returnTo := p.ReturnTo
	if returnTo == "" {
		returnTo = RootTarget().String()
	}
	switch p.Kind {
	case LoginRefused:
		return Result{State: SignInRefused, Email: p.Email, ReturnTo: returnTo}
	case LoginFailed:
		return Result{State: SignInFailed, ReturnTo: returnTo}
	default:
		return Result{State: SignInNone}
	}
}

// exchange runs the provider's code exchange in one of the maxExchanges
// slots. It waits up to slotWait for a slot and gives the exchange
// exchangeTimeout. It returns the identity, or a reason code: busy when no
// slot came free, cancelled when ctx ended first, exchange_failed when the
// exchange failed. The provider's error is dropped here so its text cannot
// reach a log.
func (s *Service) exchange(ctx context.Context, code, verifier, nonce string) (Identity, string) {
	select {
	case s.slots <- struct{}{}:
	default:
		timer := time.NewTimer(s.slotWait)
		defer timer.Stop()
		select {
		case s.slots <- struct{}{}:
		case <-timer.C:
			return Identity{}, ReasonBusy
		case <-ctx.Done():
			return Identity{}, ReasonCancelled
		}
	}
	defer func() { <-s.slots }()

	ctx, cancel := context.WithTimeout(ctx, exchangeTimeout)
	defer cancel()
	id, err := s.provider.Exchange(ctx, code, verifier, nonce)
	if err != nil {
		return Identity{}, ReasonExchangeFailed
	}
	return id, ""
}

// createSession stores a new 7-day session for the admitted identity id and
// deletes oldSession, when it is a token, in the same Write. It returns the
// new session cookie value.
func (s *Service) createSession(ctx context.Context, id Identity, oldSession string) (string, error) {
	sessionID, err := NewToken()
	if err != nil {
		return "", err
	}
	// The allowlist admitted id.Email, so it normalises.
	email, _ := NormalizeEmail(id.Email)
	// An hd that is not a domain admits no one by domain, so it is not kept.
	hd, _ := NormalizeDomain(id.HostedDomain)
	now := s.clock.Now()
	sess := Session{
		IDHash:       HashToken(sessionID),
		Email:        email,
		Name:         DisplayName(id.Name, email),
		HostedDomain: hd,
		CreatedAt:    now,
		ExpiresAt:    now.Add(sessionTTL),
	}

	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		if ValidToken(oldSession) {
			if err := s.sessions.DeleteSession(ctx, HashToken(oldSession)); err != nil {
				return err
			}
		}
		return s.sessions.CreateSession(ctx, sess)
	})
	if err != nil {
		return "", err
	}
	return sessionID, nil
}

// failed returns the Finish of a failed sign-in for returnTo.
func (s *Service) failed(returnTo, reason string) Finish {
	cookie, to := s.outcome(LoginPayload{Kind: LoginFailed, ReturnTo: returnTo})
	return Finish{OutcomeCookie: cookie, ReturnTo: to, Reason: reason}
}

// outcome seals p, an outcome payload, to open for 10 minutes. When the
// payload is too large for its target it is sealed again for "/", keeping
// its kind and email, so a refusal is still shown. It returns the cookie
// and the target it holds, or an empty cookie and "/" when sealing fails.
func (s *Service) outcome(p LoginPayload) (cookie, returnTo string) {
	p.Exp = s.clock.Now().Add(loginTTL)
	cookie, err := s.seal(p)
	if errors.Is(err, ErrSealTooLarge) {
		p.ReturnTo = RootTarget().String()
		cookie, err = s.seal(p)
	}
	if err != nil {
		return "", RootTarget().String()
	}
	return cookie, p.ReturnTo
}

// loginFailed returns an error matching ErrLoginFailed that names reason.
func loginFailed(reason string) error {
	return fmt.Errorf("%w (%s)", ErrLoginFailed, reason)
}

// refusedEmail returns the email a refused outcome shows the person: the
// normalised email, or, for one NormalizeEmail refuses, its text folded to
// lower case, without unsafe characters and cut to 254 bytes.
func refusedEmail(raw string) string {
	if e, ok := NormalizeEmail(raw); ok {
		return e
	}
	return truncateRunes(stripUnsafe(asciiLower(raw)), maxEmailLen)
}
