package investigations_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

func TestStepSource(t *testing.T) {
	t.Parallel()

	cases := []struct{ tool, want string }{
		{"search_docs", "docs"},
		{"get_doc", "docs"},
		{"newrelic_nrql", "newrelic"},
		{"company_read_file", "company"},
		{"newrelic", "other"},
		{"company", "other"},
		{"docs", "other"},
		{"", "other"},
	}
	for _, c := range cases {
		t.Run(c.tool, func(t *testing.T) {
			t.Parallel()
			if got := investigations.StepSource(c.tool); got != c.want {
				t.Errorf("StepSource(%q) = %q, want %q", c.tool, got, c.want)
			}
		})
	}
}

func TestCutPreview(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, text, want string
		more             bool
	}{
		{"empty", "", "", false},
		{"exactly the limit", strings.Repeat("a", 500), strings.Repeat("a", 500), false},
		{"one past the limit", strings.Repeat("a", 501), strings.Repeat("a", 500), true},
		{"code points, not bytes", strings.Repeat("a", 499) + "é€", strings.Repeat("a", 499) + "é", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, more := investigations.CutPreview(c.text)
			if got != c.want || more != c.more {
				t.Errorf("CutPreview = %q, %t, want %q, %t", got, more, c.want, c.more)
			}
			if !utf8.ValidString(got) {
				t.Errorf("CutPreview = %q, not valid UTF-8", got)
			}
		})
	}
}
