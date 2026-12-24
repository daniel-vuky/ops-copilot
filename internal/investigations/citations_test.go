package investigations_test

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// citationCase is one case of testdata/citations.json, the table the SPA's
// tokeniser reads too (ADR 0027 decision 19). Its tokens are for the SPA
// only.
type citationCase struct {
	Name string  `json:"name"`
	Text string  `json:"text"`
	Refs []int64 `json:"refs"`
}

func citationCases(tb testing.TB) []citationCase {
	tb.Helper()
	b, err := os.ReadFile("testdata/citations.json")
	if err != nil {
		tb.Fatalf("read the citation fixture: %v", err)
	}
	var cases []citationCase
	if err := json.Unmarshal(b, &cases); err != nil {
		tb.Fatalf("decode the citation fixture: %v", err)
	}
	if len(cases) == 0 {
		tb.Fatal("the citation fixture has no case")
	}
	return cases
}

func TestDocRefsFixture(t *testing.T) {
	t.Parallel()

	for _, c := range citationCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			if got := investigations.DocRefs(c.Text); !slices.Equal(got, c.Refs) {
				t.Errorf("DocRefs(%q) = %v, want %v", c.Text, got, c.Refs)
			}
		})
	}
}

func TestDocRefsAcrossTexts(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		texts []string
		want  []int64
	}{
		{"no text", nil, nil},
		{"distinct, in order of first appearance", []string{"doc 2", "doc 1 doc 2"}, []int64{2, 1}},
		{"a boundary before is no character", []string{"x", "doc 4"}, []int64{4}},
		{"a boundary after is no character", []string{"doc 4", "x"}, []int64{4}},
		{"no citation spans two texts", []string{"doc ", "4"}, nil},
		{"a text that ends inside the word", []string{"failed", "do", "doc", "Doc"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := investigations.DocRefs(c.texts...); !slices.Equal(got, c.want) {
				t.Errorf("DocRefs(%q) = %v, want %v", c.texts, got, c.want)
			}
		})
	}
}

func TestDocRefsCap(t *testing.T) {
	t.Parallel()

	var b strings.Builder
	var want []int64
	for n := int64(60); n > 0; n-- {
		fmt.Fprintf(&b, "doc %d, ", n)
		if len(want) < 50 {
			want = append(want, n)
		}
	}
	if got := investigations.DocRefs(b.String()); !slices.Equal(got, want) {
		t.Errorf("DocRefs of 60 citations = %v, want %v", got, want)
	}
	if got := investigations.DocRefs(b.String(), "doc 61"); !slices.Equal(got, want) {
		t.Errorf("DocRefs with a second text past the cap = %v, want %v", got, want)
	}
}

func FuzzDocRefs(f *testing.F) {
	for _, c := range citationCases(f) {
		f.Add(c.Text, "")
		f.Add("Doc 9", c.Text)
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		refs := investigations.DocRefs(a, b)
		if len(refs) > investigations.MaxDocRefs {
			t.Errorf("DocRefs(%q, %q) returned %d numbers", a, b, len(refs))
		}
		joined := a + "\n" + b
		seen := make(map[int64]bool, len(refs))
		for _, ref := range refs {
			n := strconv.FormatInt(ref, 10)
			if !strings.Contains(joined, "doc "+n) && !strings.Contains(joined, "Doc "+n) {
				t.Errorf("DocRefs(%q, %q) returned %s, which no text cites", a, b, n)
			}
			if seen[ref] {
				t.Errorf("DocRefs(%q, %q) returned %s twice", a, b, n)
			}
			seen[ref] = true
		}
	})
}
