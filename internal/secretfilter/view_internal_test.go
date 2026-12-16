package secretfilter

import (
	"errors"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// checkPieces checks that the pieces of v cover s in order and without a
// gap: their raw lengths add up to len(s), each starts where the view says,
// and each free piece is the text of s there.
func checkPieces(t *testing.T, v *View, s string) {
	t.Helper()
	pos := 0
	for i, p := range v.pieces {
		if v.starts[i] != pos {
			t.Fatalf("piece %d of %q starts at %d, want %d", i, s, v.starts[i], pos)
		}
		if p.kind == "" && !strings.HasPrefix(s[pos:], p.text) {
			t.Fatalf("piece %d of %q is %q, which is not the text at %d", i, s, p.text, pos)
		}
		pos += rawLen(p)
		if pos > len(s) {
			break
		}
	}
	if pos != len(s) {
		t.Fatalf("the pieces of %q cover %d bytes, want %d", s, pos, len(s))
	}
}

// TestViewSliceJoinedStages checks that the stages that read markers keep
// the length of what each piece replaced, where one value runs across an
// earlier marker and so becomes several pieces.
func TestViewSliceJoinedStages(t *testing.T) {
	t.Parallel()
	jwt := "ey" + "JhbGciOiJub25lIn0.eyJzdWIiOiJleGFtcGxlIn0.ZXhhbXBsZQ"
	s := "Cookie: a=b; auth=" + jwt + "; sid=x"
	v, err := filterView(s, Options{}, textStages)
	if err != nil {
		t.Fatalf("filterView: %v", err)
	}
	want := []piece{
		{text: "Cookie: "},
		{kind: "secret", raw: len("a=b; auth=")},
		{kind: "jwt", raw: len(jwt)},
		{kind: "secret", raw: len("; sid=x")},
	}
	if !slices.Equal(v.pieces, want) {
		t.Errorf("pieces = %+v, want %+v", v.pieces, want)
	}
	checkPieces(t, v, s)

	tokens := []string{
		"Cookie: ", "password=", "token: ", `"`, "'", ";", "; ", "=", " ", "\n", "a=b", "x", "ư", "[", "]", "{", "}",
		"Bearer ", "AccountKey=", "Server=h;Pwd=", "://u:", "@h", "[REDACTED:secret]", jwt, "AK" + "IAIOSFODNN7EXAMPLE",
	}
	r := rand.New(rand.NewSource(20261217)) //nolint:gosec // G404: a fixed seed, not a secret
	for range 20000 {
		var b strings.Builder
		for k := r.Intn(12); k > 0; k-- {
			b.WriteString(tokens[r.Intn(len(tokens))])
		}
		s := b.String()
		v, err := filterView(s, Options{}, textStages)
		if err != nil {
			t.Fatalf("filterView(%q): %v", s, err)
		}
		checkPieces(t, v, s)
	}
}

func TestFilterFailsClosed(t *testing.T) {
	t.Parallel()
	v, err := Filter(strings.Repeat("a", MaxInput+1), Options{})
	if !errors.Is(err, ErrInput) || v != nil {
		t.Errorf("Filter over MaxInput = %v, %v; want nil and ErrInput", v != nil, err)
	}

	const secret = "input-that-must-not-leak"
	boom := stage{kind: "boom", find: func(string, Options) []span { panic(secret) }}
	v, err = filterView("before "+secret, Options{}, []stage{boom})
	if !errors.Is(err, ErrInternal) || v != nil {
		t.Fatalf("filterView with a failing stage = %v, %v; want nil and ErrInternal", v != nil, err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("error text %q quotes the input", err)
	}
}
