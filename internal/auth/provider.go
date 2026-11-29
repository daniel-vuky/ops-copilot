package auth

import "context"

// IdentityProvider is the OpenID Connect provider people sign in with
// (Google, ADR 0002 §4). The adapter lives in internal/auth/adapters/google.
//
// Both methods make network calls and must return promptly, with an error,
// once ctx ends: the Service bounds each Exchange with a deadline and holds
// one of a few exchange slots while it runs.
type IdentityProvider interface {
	// AuthCodeURL returns the URL that sends the browser to the provider
	// with state, nonce and the S256 challenge the adapter derives from
	// verifier. It may discover the provider first (ADR 0007 §2), so it can
	// fail when the provider is unreachable.
	AuthCodeURL(ctx context.Context, state, nonce, verifier string) (string, error)

	// Exchange trades code and verifier for an ID token, verifies the
	// token's signature, issuer, audience, expiry and nonce, and returns the
	// identity it names. EmailVerified false is reported in the Identity,
	// not as an error.
	Exchange(ctx context.Context, code, verifier, nonce string) (Identity, error)
}
