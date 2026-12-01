package auth_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// fixedSession is a well-formed 43-character session value for the vectors
// below.
var fixedSession = strings.Repeat("A", 43)

func TestNewToken(t *testing.T) {
	t.Parallel()

	seen := make(map[string]bool)
	for range 64 {
		tok, err := auth.NewToken()
		if err != nil {
			t.Fatalf("NewToken: %v", err)
		}
		if len(tok) != 43 || !auth.ValidToken(tok) {
			t.Fatalf("NewToken() = %q, want 43 base64url characters", tok)
		}
		if seen[tok] {
			t.Fatalf("NewToken() repeated %q", tok)
		}
		seen[tok] = true
	}
}

func TestValidToken(t *testing.T) {
	t.Parallel()

	valid := []string{
		fixedSession,
		"abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN-_0",
		"0123456789-_0123456789-_0123456789-_012345A",
	}
	for _, s := range valid {
		if !auth.ValidToken(s) {
			t.Errorf("ValidToken(%q) = false, want true", s)
		}
	}

	invalid := []string{
		"",
		strings.Repeat("A", 42),
		strings.Repeat("A", 44),
		strings.Repeat("A", 42) + "=",
		strings.Repeat("A", 42) + "+",
		strings.Repeat("A", 42) + "/",
		strings.Repeat("A", 42) + ".",
		strings.Repeat("A", 42) + " ",
		strings.Repeat("A", 42) + "\n",
		strings.Repeat("A", 41) + "\r\n",
		strings.Repeat("A", 41) + "\u00e9",
		// Non-canonical: the last character carries non-zero padding bits.
		strings.Repeat("A", 42) + "B",
	}
	for _, s := range invalid {
		if auth.ValidToken(s) {
			t.Errorf("ValidToken(%q) = true, want false", s)
		}
	}
}

func TestHashToken(t *testing.T) {
	t.Parallel()

	// SHA-256 of the 43-character text, not of the decoded bytes.
	const wantHex = "0f007385b6f9d4b7eeb2748605afe1a984a0a3bfa3f014d09e2a784ce9e5cd1a"
	if got := hex.EncodeToString(auth.HashToken(fixedSession)); got != wantHex {
		t.Errorf("HashToken = %s, want %s", got, wantHex)
	}
}

func TestCSRFToken(t *testing.T) {
	t.Parallel()

	// base64url-unpadded(SHA-256("ops-copilot csrf v1\x00" + fixedSession)),
	// computed outside Go.
	const wantCSRF = "TDX4k59w9Z-pWBV5YGVOmCAWRY0M4v8sGSNnInEGrOE"
	if got := auth.CSRFToken(fixedSession); got != wantCSRF {
		t.Errorf("CSRFToken = %q, want %q", got, wantCSRF)
	}
	if !auth.CheckCSRF(fixedSession, wantCSRF) {
		t.Error("CheckCSRF(fixedSession, wantCSRF) = false, want true")
	}

	other, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	refused := []struct{ name, session, token string }{
		{"empty token", fixedSession, ""},
		{"other session's token", fixedSession, auth.CSRFToken(other)},
		{"one character off", fixedSession, wantCSRF[:42] + "F"},
		{"truncated", fixedSession, wantCSRF[:42]},
		{"padded", fixedSession, wantCSRF + "="},
		{"session itself", fixedSession, fixedSession},
		{"invalid session", "short", auth.CSRFToken("short")},
		{"empty session", "", auth.CSRFToken("")},
	}
	for _, tt := range refused {
		if auth.CheckCSRF(tt.session, tt.token) {
			t.Errorf("%s: CheckCSRF = true, want false", tt.name)
		}
	}
}

func TestFormToken(t *testing.T) {
	t.Parallel()

	const (
		consentLabel = "ops-copilot consent v1"
		signoutLabel = "ops-copilot oauth signout v1"
	)
	subject := strings.Repeat("B", 42) + "A"

	// ADR 0011 §7: base64url(SHA-256(label + "\x00" + session + "\x00" +
	// subject)), without padding.
	sum := sha256.Sum256([]byte(consentLabel + "\x00" + fixedSession + "\x00" + subject))
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	got := auth.FormToken(consentLabel, fixedSession, subject)
	if got != want {
		t.Errorf("FormToken = %q, want %q", got, want)
	}
	if !auth.CheckFormToken(consentLabel, fixedSession, subject, got) {
		t.Error("CheckFormToken(own token) = false, want true")
	}

	other, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	distinct := map[string]string{
		"base":          got,
		"other label":   auth.FormToken(signoutLabel, fixedSession, subject),
		"other session": auth.FormToken(consentLabel, other, subject),
		"other subject": auth.FormToken(consentLabel, fixedSession, other),
		"csrf":          auth.CSRFToken(fixedSession),
	}
	seen := map[string]string{}
	for name, tok := range distinct {
		if prev, ok := seen[tok]; ok {
			t.Errorf("%s and %s share the token %q", name, prev, tok)
		}
		seen[tok] = name
	}

	refused := []struct{ name, label, session, subject, token string }{
		{"empty token", consentLabel, fixedSession, subject, ""},
		{"other label's token", consentLabel, fixedSession, subject, distinct["other label"]},
		{"other session's token", consentLabel, fixedSession, subject, distinct["other session"]},
		{"other subject's token", consentLabel, fixedSession, subject, distinct["other subject"]},
		{"csrf token", consentLabel, fixedSession, subject, distinct["csrf"]},
		{"one character off", consentLabel, fixedSession, subject, got[:42] + "x"},
		{"truncated", consentLabel, fixedSession, subject, got[:42]},
		{"padded", consentLabel, fixedSession, subject, got + "="},
		{"invalid session", consentLabel, "short", subject, auth.FormToken(consentLabel, "short", subject)},
		{"empty session", consentLabel, "", subject, auth.FormToken(consentLabel, "", subject)},
		{"empty label", "", fixedSession, subject, auth.FormToken("", fixedSession, subject)},
		{"label with NUL", consentLabel + "\x00", fixedSession, subject,
			auth.FormToken(consentLabel+"\x00", fixedSession, subject)},
	}
	for _, tt := range refused {
		if auth.CheckFormToken(tt.label, tt.session, tt.subject, tt.token) {
			t.Errorf("%s: CheckFormToken = true, want false", tt.name)
		}
	}
}
