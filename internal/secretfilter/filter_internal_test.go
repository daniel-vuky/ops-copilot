package secretfilter

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestStageOrder pins the order of ADR 0012 §11: private_key first, then
// bearer, basic_auth and jwt, then the other known formats, then
// connection_string, secret and high_entropy.
func TestStageOrder(t *testing.T) {
	var kinds []string
	for _, st := range textStages {
		kinds = append(kinds, st.kind)
	}
	want := []string{
		"private_key",
		"bearer", "basic_auth", "jwt",
		"aws_access_key", "github_token", "gitlab_token",
		"azure_key", "azure_client_secret",
		"google_api_key", "google_token",
		"slack_token", "slack_webhook",
		"newrelic_key",
		"connection_string", "secret", "high_entropy",
	}
	if !slices.Equal(kinds, want) {
		t.Errorf("stage kinds = %v, want %v", kinds, want)
	}
	kindRE := regexp.MustCompile(`^[a-z_]+$`)
	for _, st := range textStages {
		if !kindRE.MatchString(st.kind) {
			t.Errorf("kind %q is not lower case letters and underscores", st.kind)
		}
		if st.find == nil {
			t.Errorf("stage %s has no find function", st.kind)
		}
		for _, lit := range st.literals {
			if st.fold && lit != strings.ToLower(lit) {
				t.Errorf("stage %s: fold literal %q is not lower case", st.kind, lit)
			}
		}
	}
}

func TestRunFailsClosedOnPanic(t *testing.T) {
	const secret = "input-that-must-not-leak"
	boom := stage{kind: "boom", find: func(string, Options) []span { panic(secret) }}
	got, err := run("before "+secret, Options{}, []stage{boom})
	if !errors.Is(err, ErrInternal) {
		t.Fatalf("error = %v, want ErrInternal", err)
	}
	if got != "" {
		t.Errorf("output = %q, want none", got)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("error text %q quotes the input", err)
	}
}

func TestRunFailsClosedOnBadSpans(t *testing.T) {
	tests := map[string][]span{
		"empty":       {{2, 2}},
		"reversed":    {{3, 1}},
		"overlapping": {{0, 3}, {2, 4}},
		"unsorted":    {{3, 4}, {0, 1}},
		"past end":    {{0, 99}},
		"negative":    {{-1, 2}},
	}
	for name, spans := range tests {
		bad := stage{kind: "bad", find: func(string, Options) []span { return spans }}
		got, err := run("abcdef", Options{}, []stage{bad})
		if !errors.Is(err, ErrInternal) || got != "" {
			t.Errorf("%s: run = %q, %v; want no output and ErrInternal", name, got, err)
		}
	}
}

// TestReplacedPiecesAreOpaque shows the rule "text already replaced is not
// matched again" across stages, and that marker text in the input is not
// treated as replaced.
func TestReplacedPiecesAreOpaque(t *testing.T) {
	first := stage{kind: "first", find: matchAll("abc")}
	// later would match the marker text, and across the replaced piece.
	later := stage{kind: "later", find: matchAll(`REDACTED|x\[|\]y|ABC`)}
	got, err := run("x abc y [REDACTED:z] ABC abc tail", Options{}, []stage{first, later})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	want := "x [REDACTED:first] y [[REDACTED:later]:z] [REDACTED:later] [REDACTED:first] tail"
	if got != want {
		t.Errorf("run =\n %q\nwant\n %q", got, want)
	}
}

// TestApplyJoined checks a stage that reads markers (stage.markers): find
// sees the text with each replaced piece as its marker, its spans are cut
// to the free text, and the markers stay as they are.
func TestApplyJoined(t *testing.T) {
	first := stage{kind: "first", find: matchAll("abc")}
	tests := []struct {
		name, expr, in, want string
	}{
		{"a span across a marker", `1[^ ]*`, "x 1abc2 y",
			"x [REDACTED:later][REDACTED:first][REDACTED:later] y"},
		{"a span across two markers", `x[^ ]*`, "xabcabc2 y",
			"[REDACTED:later][REDACTED:first][REDACTED:first][REDACTED:later] y"},
		{"a span that ends at a marker", `1[^\[]*`, "x 1abc y",
			"x [REDACTED:later][REDACTED:first] y"},
		{"a span inside a marker only", `REDACTED`, "abc y", "[REDACTED:first] y"},
		{"the marker text as context", `\]y`, "abcy y", "[REDACTED:first][REDACTED:later] y"},
		{"no match", `zzz`, "abc y", "[REDACTED:first] y"},
		{"absent", `.+`, "abc", "[REDACTED:first]"},
	}
	for _, tt := range tests {
		later := stage{kind: "later", literals: []string{"y", "x"}, markers: true, find: matchAll(tt.expr)}
		got, err := run(tt.in, Options{}, []stage{first, later})
		if err != nil {
			t.Fatalf("%s: run: %v", tt.name, err)
		}
		if got != tt.want {
			t.Errorf("%s: run =\n %q\nwant\n %q", tt.name, got, tt.want)
		}
	}
}

func TestApplyJoinedFailsClosedOnBadSpans(t *testing.T) {
	for name, spans := range map[string][]span{
		"empty":       {{2, 2}},
		"overlapping": {{0, 3}, {2, 4}},
		"past end":    {{0, 99}},
	} {
		bad := stage{kind: "bad", markers: true, find: func(string, Options) []span { return spans }}
		got, err := run("abcdef", Options{}, []stage{bad})
		if !errors.Is(err, ErrInternal) || got != "" {
			t.Errorf("%s: run = %q, %v; want no output and ErrInternal", name, got, err)
		}
	}
}

func TestPrefilter(t *testing.T) {
	calls := 0
	counting := func(string, Options) []span { calls++; return nil }
	tests := []struct {
		name  string
		st    stage
		in    string
		calls int
	}{
		{"absent", stage{kind: "k", literals: []string{"AKIA"}, find: counting}, "no key", 0},
		{"present", stage{kind: "k", literals: []string{"x", "AKIA"}, find: counting}, "an AKIA", 1},
		{"case differs", stage{kind: "k", literals: []string{"AKIA"}, find: counting}, "akia", 0},
		{"fold", stage{kind: "k", literals: []string{"sig="}, fold: true, find: counting}, "SIG=1", 1},
		{"no literals", stage{kind: "k", find: counting}, "anything", 1},
	}
	for _, tt := range tests {
		calls = 0
		if _, err := run(tt.in, Options{}, []stage{tt.st}); err != nil {
			t.Fatalf("%s: run: %v", tt.name, err)
		}
		if calls != tt.calls {
			t.Errorf("%s: find ran %d times, want %d", tt.name, calls, tt.calls)
		}
	}
}

func TestContainsFoldASCII(t *testing.T) {
	tests := []struct {
		s, lower string
		want     bool
	}{
		{"", "", true},
		{"abc", "", true},
		{"", "a", false},
		{"AccountKey=x", "accountkey=", true},
		{"xx HOOKS.SLACK.COM/SERVICES/", "hooks.slack.com/services/", true},
		{"accountke", "accountkey", false},
		{"İ k", "i", false}, // only ASCII letters fold
	}
	for _, tt := range tests {
		if got := containsFoldASCII(tt.s, tt.lower); got != tt.want {
			t.Errorf("containsFoldASCII(%q, %q) = %v, want %v", tt.s, tt.lower, got, tt.want)
		}
	}
}

// matchAll returns a find function giving every match of expr.
func matchAll(expr string) func(string, Options) []span {
	re := regexp.MustCompile(expr)
	return func(s string, _ Options) []span {
		var out []span
		for _, loc := range re.FindAllStringIndex(s, -1) {
			out = append(out, span{loc[0], loc[1]})
		}
		return out
	}
}
