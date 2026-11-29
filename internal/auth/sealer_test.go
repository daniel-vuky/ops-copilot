package auth_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

var sealNow = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

func newSealer(t *testing.T) *auth.LoginSealer {
	t.Helper()
	s, err := auth.NewLoginSealer()
	if err != nil {
		t.Fatalf("NewLoginSealer: %v", err)
	}
	return s
}

func pendingPayload() auth.LoginPayload {
	return auth.LoginPayload{
		Kind:     auth.LoginPending,
		State:    strings.Repeat("s", 43),
		Nonce:    strings.Repeat("n", 43),
		Verifier: strings.Repeat("v", 43),
		ReturnTo: "/alerts?x=1",
		Exp:      sealNow.Add(10 * time.Minute),
	}
}

func TestLoginSealerRoundTrip(t *testing.T) {
	t.Parallel()

	s := newSealer(t)
	payloads := []auth.LoginPayload{
		pendingPayload(),
		{Kind: auth.LoginRefused, Email: "stranger@example.com", ReturnTo: "/", Exp: sealNow.Add(time.Minute)},
		{Kind: auth.LoginFailed, ReturnTo: "/alerts", Exp: sealNow.Add(time.Minute)},
	}
	for _, p := range payloads {
		v, err := s.Seal(p)
		if err != nil {
			t.Fatalf("Seal(%s): %v", p.Kind, err)
		}
		if strings.ContainsAny(v, "+/=") {
			t.Errorf("Seal(%s) = %q, want unpadded base64url", p.Kind, v)
		}
		got, err := s.Open(v, sealNow)
		if err != nil {
			t.Fatalf("Open(%s): %v", p.Kind, err)
		}
		if !got.Exp.Equal(p.Exp) {
			t.Errorf("Open(%s).Exp = %v, want %v", p.Kind, got.Exp, p.Exp)
		}
		got.Exp, p.Exp = time.Time{}, time.Time{}
		if got != p {
			t.Errorf("Open(%s) = %+v, want %+v", p.Kind, got, p)
		}
	}
}

func TestLoginSealerNonceIsRandom(t *testing.T) {
	t.Parallel()

	s := newSealer(t)
	a, err := s.Seal(pendingPayload())
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Seal(pendingPayload())
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Error("two seals of the same payload are equal, want a fresh nonce each time")
	}
}

func TestLoginSealerOpenRefuses(t *testing.T) {
	t.Parallel()

	s := newSealer(t)
	v, err := s.Seal(pendingPayload())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil {
		t.Fatalf("sealed value is not base64url: %v", err)
	}

	flipped := func(i int) string {
		b := append([]byte(nil), raw...)
		b[i] ^= 0x01
		return base64.RawURLEncoding.EncodeToString(b)
	}
	other := newSealer(t)
	tests := []struct {
		name string
		in   string
		now  time.Time
	}{
		{"empty", "", sealNow},
		{"not base64", "!!!" + v, sealNow},
		{"padded", v + "=", sealNow},
		{"truncated", v[:len(v)-4], sealNow},
		{"too short", base64.RawURLEncoding.EncodeToString(raw[:8]), sealNow},
		{"flipped nonce byte", flipped(0), sealNow},
		{"flipped ciphertext byte", flipped(20), sealNow},
		{"flipped tag byte", flipped(len(raw) - 1), sealNow},
		{"oversize", strings.Repeat("A", auth.MaxSealedLen+1), sealNow},
		{"expired", v, sealNow.Add(10 * time.Minute)},
		{"long expired", v, sealNow.Add(time.Hour)},
	}
	for _, tt := range tests {
		if got, err := s.Open(tt.in, tt.now); !errors.Is(err, auth.ErrSealInvalid) {
			t.Errorf("%s: Open = %+v, %v; want ErrSealInvalid", tt.name, got, err)
		}
	}
	if got, err := other.Open(v, sealNow); !errors.Is(err, auth.ErrSealInvalid) {
		t.Errorf("Open with another sealer's key = %+v, %v; want ErrSealInvalid", got, err)
	}
	if _, err := s.Open(v, sealNow.Add(10*time.Minute-time.Millisecond)); err != nil {
		t.Errorf("Open 1 ms before expiry: %v, want success", err)
	}
}

func TestLoginSealerSealRefuses(t *testing.T) {
	t.Parallel()

	s := newSealer(t)

	big := pendingPayload()
	big.ReturnTo = "/" + strings.Repeat("a", auth.MaxSealedLen)
	if _, err := s.Seal(big); !errors.Is(err, auth.ErrSealTooLarge) {
		t.Errorf("Seal(oversize) = %v, want ErrSealTooLarge", err)
	}

	unknown := pendingPayload()
	unknown.Kind = "bogus"
	if _, err := s.Seal(unknown); err == nil {
		t.Error("Seal(unknown kind) = nil error, want an error")
	}

	noExp := pendingPayload()
	noExp.Exp = time.Time{}
	if _, err := s.Seal(noExp); err == nil {
		t.Error("Seal(zero Exp) = nil error, want an error")
	}
}

// TestLoginSealerLargestTarget checks that a pending payload whose return
// target is the longest SPAReturnTarget accepts (2,048 bytes) still seals.
func TestLoginSealerLargestTarget(t *testing.T) {
	t.Parallel()

	s := newSealer(t)
	p := pendingPayload()
	p.ReturnTo = auth.SPAReturnTarget("/" + strings.Repeat("a", 2047)).String()
	v, err := s.Seal(p)
	if err != nil {
		t.Fatalf("Seal(2,048-byte target): %v", err)
	}
	if len(v) > auth.MaxSealedLen {
		t.Errorf("sealed length = %d, want at most %d", len(v), auth.MaxSealedLen)
	}
}

// TestLoginSealerDoesNotEscapeHTML checks that "&", "<" and ">" are sealed as
// themselves: escaped as \u0026 they would take six bytes each, and a
// 2,048-byte target full of them would not fit.
func TestLoginSealerDoesNotEscapeHTML(t *testing.T) {
	t.Parallel()

	s := newSealer(t)
	p := pendingPayload()
	p.ReturnTo = "/" + strings.Repeat("&", 2047)
	v, err := s.Seal(p)
	if err != nil {
		t.Fatalf("Seal(2,048-byte target of &): %v", err)
	}
	got, err := s.Open(v, sealNow)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got.ReturnTo != p.ReturnTo {
		t.Errorf("ReturnTo did not round-trip")
	}

	p.ReturnTo = "/a?x=<b>&y"
	if v, err = s.Seal(p); err != nil {
		t.Fatal(err)
	}
	if got, err = s.Open(v, sealNow); err != nil || got.ReturnTo != p.ReturnTo {
		t.Errorf("Open = %q, %v; want %q", got.ReturnTo, err, p.ReturnTo)
	}
}
