package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
)

// tokenBytes is the size of a random id before encoding (ADR 0007 §4).
const tokenBytes = 32

// TokenLen is the length of a token: 32 bytes as base64url without padding.
const TokenLen = 43

// csrfLabel separates the CSRF derivation from any other use of the session
// value (ADR 0007 §5).
const csrfLabel = "ops-copilot csrf v1\x00"

// NewToken returns 32 bytes from crypto/rand as base64url without padding:
// 43 characters. It is used for session ids, state, nonce and PKCE verifiers.
func NewToken() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("auth: new token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// ValidToken reports whether s has the form NewToken returns: exactly 43
// base64url characters that decode canonically to 32 bytes. Callers check
// it before hashing a value from a cookie.
func ValidToken(s string) bool {
	if len(s) != TokenLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	// Strict refuses a last character whose unused low bits are not zero,
	// so each 32-byte id has exactly one valid text.
	_, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return err == nil
}

// HashToken returns the SHA-256 of the token's text (not of its decoded
// bytes). Only this hash is stored (ADR 0002 §5, ADR 0007 §4).
func HashToken(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

// CSRFToken returns the SPA's CSRF token for a session: base64url without
// padding of SHA-256("ops-copilot csrf v1\x00" + session) (ADR 0007 §5). It is
// derived, never stored.
func CSRFToken(session string) string {
	sum := sha256.Sum256([]byte(csrfLabel + session))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// CheckCSRF reports whether token is the CSRF token of session, comparing in
// constant time. It is false when session is not a valid token.
func CheckCSRF(session, token string) bool {
	if !ValidToken(session) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(CSRFToken(session)), []byte(token)) == 1
}
