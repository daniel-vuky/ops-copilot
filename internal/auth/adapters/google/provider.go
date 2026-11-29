// Package google signs people in with Google's OpenID Connect provider
// (ADR 0002 §4, ADR 0007 §2): the authorization code flow with PKCE, state
// and nonce, through github.com/coreos/go-oidc and golang.org/x/oauth2.
package google

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// GoogleIssuer is Google's OpenID Connect issuer.
const GoogleIssuer = "https://accounts.google.com"

const (
	// clientTimeout bounds every request to the provider when Config has no
	// HTTP client: discovery, JWKS and the token exchange.
	clientTimeout = 10 * time.Second
	// discoveryTimeout bounds one discovery attempt.
	discoveryTimeout = 5 * time.Second
	// discoveryBackoff is how long calls fail fast after a failed discovery.
	discoveryBackoff = 30 * time.Second
)

// errBackoff is returned without a request while a failed discovery is
// less than discoveryBackoff old.
var errBackoff = errors.New("google: provider discovery failed recently")

var _ auth.IdentityProvider = (*Provider)(nil)

// Config configures a Provider.
type Config struct {
	// Issuer is GoogleIssuer in production, a fake in tests.
	Issuer       string
	ClientID     string
	ClientSecret config.Secret
	// RedirectURL is PUBLIC_URL + "/oauth/google/callback".
	RedirectURL string
	// HTTPClient makes every request to the provider. Nil means a client
	// with a 10 s timeout that never follows a redirect. A client supplied
	// here must have a non-zero Timeout and should not follow redirects, so
	// the token request body is never re-sent to another host.
	HTTPClient *http.Client
	// Clock checks ID token expiry and the discovery back-off. Nil means
	// clock.System.
	Clock clock.Clock
	// Logger receives one warning per failed exchange, with a category and
	// never a code, verifier, token, secret or response body. Nil means
	// slog.Default().
	Logger *slog.Logger
}

// Provider implements auth.IdentityProvider for Google. It discovers the
// provider on first use, never at construction, so the binary starts while
// Google is unreachable (ADR 0007 §2).
type Provider struct {
	issuer       string
	clientID     string
	clientSecret config.Secret
	redirectURL  string
	client       *http.Client
	clock        clock.Clock
	logger       *slog.Logger

	discoveryTimeout time.Duration

	mu       sync.Mutex
	ready    *discovered // set once discovery succeeds, then never changed
	inflight *attempt    // the discovery running now, if any
	failedAt time.Time   // when the last discovery failed; zero if none
}

// discovered is what a successful discovery yields.
type discovered struct {
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
}

// attempt is one discovery that concurrent callers share.
type attempt struct {
	done chan struct{}
	d    *discovered
	err  error
}

// New returns a Provider for cfg. It makes no request.
func New(cfg Config) *Provider {
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: clientTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	clk := cfg.Clock
	if clk == nil {
		clk = clock.System{}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Provider{
		issuer:           cfg.Issuer,
		clientID:         cfg.ClientID,
		clientSecret:     cfg.ClientSecret,
		redirectURL:      cfg.RedirectURL,
		client:           client,
		clock:            clk,
		logger:           logger,
		discoveryTimeout: discoveryTimeout,
	}
}

// AuthCodeURL implements auth.IdentityProvider. It asks for the openid,
// email and profile scopes, the nonce, the S256 challenge of verifier and
// prompt=select_account (ADR 0007 §2).
func (p *Provider) AuthCodeURL(ctx context.Context, state, nonce, verifier string) (string, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return "", err
	}
	return d.oauth.AuthCodeURL(state,
		oauth2.S256ChallengeOption(verifier),
		oidc.Nonce(nonce),
		oauth2.SetAuthURLParam("prompt", "select_account"),
	), nil
}

// claims are the ID token claims the adapter reads.
type claims struct {
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	HostedDomain  string `json:"hd"`
	Name          string `json:"name"`
}

// Failure categories of Exchange, logged and put in its errors.
const (
	failTokenEndpoint  = "token_endpoint"
	failIDTokenInvalid = "id_token_invalid"
	failNonceMismatch  = "nonce_mismatch"
	failMissingEmail   = "missing_email"
	failTimeout        = "timeout"
	// failCancelled is a caller that went away, logged at debug only: a
	// client abort is not a provider problem.
	failCancelled = "cancelled"
)

// maxOAuthErrorLen bounds the OAuth error code copied into a log line.
const maxOAuthErrorLen = 64

// Exchange implements auth.IdentityProvider. It trades code for tokens with
// verifier, verifies the ID token's signature, issuer, audience and expiry,
// then compares its nonce with nonce. A failure is logged once at warn with
// its category; neither the log line nor the error carries the code, the
// verifier, a token, the client secret or a response body.
func (p *Provider) Exchange(ctx context.Context, code, verifier, nonce string) (auth.Identity, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return auth.Identity{}, err
	}
	ctx = oidc.ClientContext(ctx, p.client)
	tok, err := d.oauth.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		if re, ok := errors.AsType[*oauth2.RetrieveError](err); ok {
			status := 0
			if re.Response != nil {
				status = re.Response.StatusCode
			}
			oauthErr := re.ErrorCode
			if len(oauthErr) > maxOAuthErrorLen {
				oauthErr = oauthErr[:maxOAuthErrorLen]
			}
			p.logFailure(ctx, failTokenEndpoint,
				slog.Int("status", status), slog.String("oauth_error", oauthErr))
			return auth.Identity{}, fmt.Errorf("google: %s: status %d, error %q",
				failTokenEndpoint, status, oauthErr)
		}
		return auth.Identity{}, p.fail(ctx, failTokenEndpoint, err)
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok || raw == "" {
		return auth.Identity{}, p.reject(ctx, failIDTokenInvalid, errors.New("token response has no id_token"))
	}
	idt, err := d.verifier.Verify(ctx, raw)
	if err != nil {
		return auth.Identity{}, p.fail(ctx, failIDTokenInvalid, err)
	}
	if nonce == "" || subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(nonce)) != 1 {
		return auth.Identity{}, p.reject(ctx, failNonceMismatch, errors.New("id_token nonce does not match"))
	}
	var c claims
	if err := idt.Claims(&c); err != nil {
		return auth.Identity{}, p.reject(ctx, failIDTokenInvalid, err)
	}
	if c.Email == "" {
		return auth.Identity{}, p.reject(ctx, failMissingEmail, errors.New("id_token has no email"))
	}
	return auth.Identity{
		Email:         c.Email,
		EmailVerified: c.EmailVerified,
		HostedDomain:  c.HostedDomain,
		Name:          c.Name,
	}, nil
}

// fail handles a failed network step (the token request or Verify, which
// may fetch the JWKS). It logs under category, under failTimeout when err is
// a timeout or ctx's deadline passed, or at debug under failCancelled when
// ctx was cancelled; ctx is consulted because go-oidc does not always wrap
// the context error. It returns err wrapped with that category. err must
// not carry the code, the verifier or a token: go-oidc and the HTTP client
// errors used here name neither.
func (p *Provider) fail(ctx context.Context, category string, err error) error {
	ctxErr := ctx.Err()
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(ctxErr, context.Canceled):
		category = failCancelled
	case isTimeout(err) || errors.Is(ctxErr, context.DeadlineExceeded):
		category = failTimeout
	}
	return p.reject(ctx, category, err)
}

// reject logs a failed exchange under category and returns err wrapped with
// it. It is for checks that make no request, so ctx does not change the
// category.
func (p *Provider) reject(ctx context.Context, category string, err error) error {
	p.logFailure(ctx, category)
	return fmt.Errorf("google: %s: %w", category, err)
}

func (p *Provider) logFailure(ctx context.Context, category string, attrs ...slog.Attr) {
	level := slog.LevelWarn
	if category == failCancelled {
		level = slog.LevelDebug
	}
	attrs = append([]slog.Attr{slog.String("category", category)}, attrs...)
	p.logger.LogAttrs(ctx, level, "google sign-in exchange failed", attrs...)
}

// isTimeout reports whether err comes from a deadline or a network timeout.
func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	ne, ok := errors.AsType[net.Error](err)
	return ok && ne.Timeout()
}

// discover returns the discovered provider, running discovery if none has
// succeeded yet. Concurrent callers share one attempt. For discoveryBackoff
// after a failure, callers get errBackoff without a request; a "now" before
// the failure (a clock stepped back) counts as due. The attempt runs on a
// context detached from the caller's, bounded by discoveryTimeout, so one
// caller going away cannot fail it for the others.
func (p *Provider) discover(ctx context.Context) (*discovered, error) {
	p.mu.Lock()
	if p.ready != nil {
		d := p.ready
		p.mu.Unlock()
		return d, nil
	}
	a := p.inflight
	if a == nil {
		if !p.failedAt.IsZero() {
			now := p.clock.Now()
			if !now.Before(p.failedAt) && now.Sub(p.failedAt) < discoveryBackoff {
				p.mu.Unlock()
				return nil, errBackoff
			}
		}
		a = &attempt{done: make(chan struct{})}
		p.inflight = a
		go p.run(context.WithoutCancel(ctx), a)
	}
	p.mu.Unlock()

	select {
	case <-a.done:
		return a.d, a.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// run performs one discovery attempt and publishes its result.
func (p *Provider) run(ctx context.Context, a *attempt) {
	ctx, cancel := context.WithTimeout(oidc.ClientContext(ctx, p.client), p.discoveryTimeout)
	defer cancel()

	prov, err := oidc.NewProvider(ctx, p.issuer)
	if err != nil {
		a.err = fmt.Errorf("google: discover provider: %w", err)
	} else {
		// Credentials in the form body: one token request per exchange,
		// where AuthStyleAutoDetect retries a refused one.
		endpoint := prov.Endpoint()
		endpoint.AuthStyle = oauth2.AuthStyleInParams
		a.d = &discovered{
			oauth: oauth2.Config{
				ClientID:     p.clientID,
				ClientSecret: p.clientSecret.Reveal(),
				Endpoint:     endpoint,
				RedirectURL:  p.redirectURL,
				Scopes:       []string{oidc.ScopeOpenID, "email", "profile"},
			},
			// The key set uses the client of the discovery context.
			verifier: prov.Verifier(&oidc.Config{
				ClientID: p.clientID,
				Now:      p.clock.Now,
			}),
		}
	}

	p.mu.Lock()
	if a.err != nil {
		p.failedAt = p.clock.Now()
	} else {
		p.ready = a.d
	}
	p.inflight = nil
	p.mu.Unlock()
	close(a.done)
}
