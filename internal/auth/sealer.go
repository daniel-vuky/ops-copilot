package auth

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// MaxSealedLen is the longest sealed login value, in bytes, that Seal
// produces and Open reads (ADR 0007 §7). It keeps the cookie under the
// 4,096-byte limit browsers apply to a cookie's name and value.
const MaxSealedLen = 3800

// sealVersion is the "v" of every payload Seal writes.
const sealVersion = 1

// sealAAD binds a sealed value to its use: it is authenticated but not
// encrypted, so a value sealed for anything else under the same key cannot
// be opened as a login.
var sealAAD = []byte("ops-copilot login v1")

// ErrSealTooLarge reports that a sealed payload would exceed MaxSealedLen.
var ErrSealTooLarge = errors.New("auth: sealed login too large")

// ErrSealInvalid reports a sealed login value that cannot be used: tampered,
// sealed under another key (for example before a restart), of an unknown
// version or kind, or expired.
var ErrSealInvalid = errors.New("auth: sealed login invalid")

// LoginKind says what a sealed login holds.
type LoginKind string

// The kinds of ADR 0007 §3.
const (
	// LoginPending is a sign-in waiting for Google's callback.
	LoginPending LoginKind = "pending"
	// LoginRefused is a sign-in the allowlist refused; Email is set.
	LoginRefused LoginKind = "refused"
	// LoginFailed is a sign-in that failed for any other reason.
	LoginFailed LoginKind = "failed"
)

func (k LoginKind) valid() bool {
	return k == LoginPending || k == LoginRefused || k == LoginFailed
}

// LoginPayload is the content of the __Host-oc_login cookie.
type LoginPayload struct {
	Kind     LoginKind
	State    string
	Nonce    string
	Verifier string
	ReturnTo string
	Email    string
	// Exp is when the payload stops opening. It is kept to the millisecond.
	Exp time.Time
}

// sealedPayload is the JSON form of a LoginPayload. Exp is Unix ms.
type sealedPayload struct {
	V        int       `json:"v"`
	Kind     LoginKind `json:"kind"`
	State    string    `json:"state,omitempty"`
	Nonce    string    `json:"nonce,omitempty"`
	Verifier string    `json:"verifier,omitempty"`
	ReturnTo string    `json:"returnTo"`
	Email    string    `json:"email,omitempty"`
	Exp      int64     `json:"exp"`
}

// LoginSealer seals and opens login payloads with AES-256-GCM under a key
// made when it is created and never stored (ADR 0007 §3). One sealer serves
// the process; a restart makes every earlier value unreadable. It is safe
// for concurrent use.
type LoginSealer struct {
	aead cipher.AEAD
}

// NewLoginSealer returns a sealer with a fresh random 32-byte key.
func NewLoginSealer() (*LoginSealer, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("auth: login sealer key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("auth: login sealer cipher: %w", err)
	}
	// A random 12-byte nonce per seal, written before the ciphertext.
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("auth: login sealer GCM: %w", err)
	}
	return &LoginSealer{aead: aead}, nil
}

// Seal returns p as base64url without padding of nonce ‖ ciphertext ‖ tag.
// It fails when p has an unknown kind or a zero Exp, and with ErrSealTooLarge
// when the result would exceed MaxSealedLen.
func (s *LoginSealer) Seal(p LoginPayload) (string, error) {
	if !p.Kind.valid() {
		return "", fmt.Errorf("auth: seal login: unknown kind %q", p.Kind)
	}
	if p.Exp.IsZero() {
		return "", errors.New("auth: seal login: no expiry")
	}
	// json.Marshal would write "&", "<" and ">" as six-byte \u escapes, so a
	// target of them could triple in size; the encoder keeps them as is.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(sealedPayload{
		V:        sealVersion,
		Kind:     p.Kind,
		State:    p.State,
		Nonce:    p.Nonce,
		Verifier: p.Verifier,
		ReturnTo: p.ReturnTo,
		Email:    p.Email,
		Exp:      p.Exp.UnixMilli(),
	})
	if err != nil {
		return "", fmt.Errorf("auth: seal login: %w", err)
	}
	// Encode ends the value with a newline; it is not part of the JSON.
	return s.sealBytes(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
}

// sealBytes seals plain as Seal does, with no check of its content.
func (s *LoginSealer) sealBytes(plain []byte) (string, error) {
	sealedLen := len(plain) + s.aead.NonceSize() + s.aead.Overhead()
	if base64.RawURLEncoding.EncodedLen(sealedLen) > MaxSealedLen {
		return "", ErrSealTooLarge
	}
	// The AEAD from NewGCMWithRandomNonce draws a fresh random nonce for every
	// Seal and requires a nil nonce argument.
	// #nosec G407 -- the nonce is random per seal, as said above.
	sealed := s.aead.Seal(nil, nil, plain, sealAAD)
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Open returns the payload sealed in v when v was sealed by this sealer, is
// of version 1 and a known kind, and expires after now. Any other value
// fails with an error wrapping ErrSealInvalid.
func (s *LoginSealer) Open(v string, now time.Time) (LoginPayload, error) {
	if v == "" || len(v) > MaxSealedLen {
		return LoginPayload{}, ErrSealInvalid
	}
	sealed, err := base64.RawURLEncoding.Strict().DecodeString(v)
	if err != nil || len(sealed) < s.aead.NonceSize()+s.aead.Overhead() {
		return LoginPayload{}, ErrSealInvalid
	}
	plain, err := s.aead.Open(nil, nil, sealed, sealAAD)
	if err != nil {
		return LoginPayload{}, ErrSealInvalid
	}
	var sp sealedPayload
	if err := json.Unmarshal(plain, &sp); err != nil {
		return LoginPayload{}, fmt.Errorf("%w: bad payload", ErrSealInvalid)
	}
	if sp.V != sealVersion {
		return LoginPayload{}, fmt.Errorf("%w: unknown version", ErrSealInvalid)
	}
	if !sp.Kind.valid() {
		return LoginPayload{}, fmt.Errorf("%w: unknown kind", ErrSealInvalid)
	}
	exp := time.UnixMilli(sp.Exp).UTC()
	if sp.Exp <= 0 || !exp.After(now) {
		return LoginPayload{}, fmt.Errorf("%w: expired", ErrSealInvalid)
	}
	return LoginPayload{
		Kind:     sp.Kind,
		State:    sp.State,
		Nonce:    sp.Nonce,
		Verifier: sp.Verifier,
		ReturnTo: sp.ReturnTo,
		Email:    sp.Email,
		Exp:      exp,
	}, nil
}
