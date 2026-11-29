package auth

import (
	"strconv"
	"testing"
	"time"
)

// TestLoginSealerOpenRefusesBadPlaintext seals plaintexts that Seal never
// produces, under the sealer's own key, and checks that Open refuses them.
func TestLoginSealerOpenRefusesBadPlaintext(t *testing.T) {
	t.Parallel()

	s, err := NewLoginSealer()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	exp := `,"exp":` + strconv.FormatInt(now.Add(time.Minute).UnixMilli(), 10)

	tests := []struct{ name, plain string }{
		{"unknown version", `{"v":2,"kind":"failed","returnTo":"/"` + exp + `}`},
		{"no version", `{"kind":"failed","returnTo":"/"` + exp + `}`},
		{"unknown kind", `{"v":1,"kind":"bogus","returnTo":"/"` + exp + `}`},
		{"no kind", `{"v":1,"returnTo":"/"` + exp + `}`},
		{"no exp", `{"v":1,"kind":"failed","returnTo":"/"}`},
		{"not JSON", `v=1`},
		{"trailing data", `{"v":1,"kind":"failed","returnTo":"/"` + exp + `}{}`},
	}
	for _, tt := range tests {
		v, err := s.sealBytes([]byte(tt.plain))
		if err != nil {
			t.Fatalf("%s: sealBytes: %v", tt.name, err)
		}
		if got, err := s.Open(v, now); err == nil {
			t.Errorf("%s: Open = %+v, nil; want an error", tt.name, got)
		}
	}

	// The same shape with v 1 opens, so the rows above fail for the reason
	// they name.
	v, err := s.sealBytes([]byte(`{"v":1,"kind":"failed","returnTo":"/"` + exp + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(v, now); err != nil {
		t.Errorf("Open(valid v1 plaintext): %v", err)
	}
}
