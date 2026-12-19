package investigations_test

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

func TestParseReport(t *testing.T) {
	t.Parallel()

	const obj = `{"summary":"Disk full","finding":"The log volume filled up.","fix":{"kind":"text","text":"Rotate logs."}}`
	want := investigations.Report{Summary: "Disk full", Finding: "The log volume filled up.", Fix: "Rotate logs.", FixKind: investigations.FixText}
	noFix := investigations.Report{Summary: "s", Finding: "f"}
	const diff = "--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-a\n+b\n"
	long300 := strings.Repeat("x", 300<<10)
	nested := strings.Repeat("{", 100_000)
	closedNested := strings.Repeat("{", 100_000) + strings.Repeat("}", 100_000)

	cases := []struct {
		name string
		text string
		want investigations.Report // zero: the fallback, with the whole text
		ok   bool
	}{
		{"plain object", obj, want, true},
		{"fenced json block", "Here is my report.\n```json\n" + obj + "\n```\n", want, true},
		{"prose before and after", "I looked at the metrics.\n" + obj + "\nThat is all.", want, true},
		{"two objects, the last wins", `{"summary":"old","finding":"old"} then ` + obj, want, true},
		{"braces inside strings", `{"summary":"a } and { b","finding":"\"{\" \\ }"}`, investigations.Report{Summary: "a } and { b", Finding: `"{" \ }`}, true},
		{"duplicate keys, the last wins", `{"summary":"first","summary":"s","finding":"x","finding":"f"}`, noFix, true},
		{"other members ignored, exact case", `{"Summary":"no","summary":"s","finding":"f","extra":[1,2]}`, noFix, true},
		{"fix absent", `{"summary":"s","finding":"f"}`, noFix, true},
		{"fix null", `{"summary":"s","finding":"f","fix":null}`, noFix, true},
		{"fix text empty", `{"summary":"s","finding":"f","fix":{"kind":"text","text":""}}`, noFix, true},
		{"fix text absent", `{"summary":"s","finding":"f","fix":{"kind":"text"}}`, noFix, true},
		{"fix kind patch is text", `{"summary":"s","finding":"f","fix":{"kind":"patch","text":"do x"}}`,
			investigations.Report{Summary: "s", Finding: "f", Fix: "do x", FixKind: investigations.FixText}, true},
		{"fix kind absent is text", `{"summary":"s","finding":"f","fix":{"text":"do x"}}`,
			investigations.Report{Summary: "s", Finding: "f", Fix: "do x", FixKind: investigations.FixText}, true},
		{"fix kind a number is text", `{"summary":"s","finding":"f","fix":{"kind":3,"text":"do x"}}`,
			investigations.Report{Summary: "s", Finding: "f", Fix: "do x", FixKind: investigations.FixText}, true},
		{"diff without @@ is text", `{"summary":"s","finding":"f","fix":{"kind":"diff","text":"change a to b"}}`,
			investigations.Report{Summary: "s", Finding: "f", Fix: "change a to b", FixKind: investigations.FixText}, true},
		{"diff with @@", `{"summary":"s","finding":"f","fix":{"kind":"diff","text":` + jsonString(diff) + `}}`,
			investigations.Report{Summary: "s", Finding: "f", Fix: diff, FixKind: investigations.FixDiff}, true},
		{"diff starting with @@", `{"summary":"s","finding":"f","fix":{"kind":"diff","text":"@@ -1 +1 @@\n-a\n+b"}}`,
			investigations.Report{Summary: "s", Finding: "f", Fix: "@@ -1 +1 @@\n-a\n+b", FixKind: investigations.FixDiff}, true},
		{"diff with @@ inside a line only", `{"summary":"s","finding":"f","fix":{"kind":"diff","text":"x @@ y"}}`,
			investigations.Report{Summary: "s", Finding: "f", Fix: "x @@ y", FixKind: investigations.FixText}, true},

		{"no object", "I could not find the cause.", investigations.Report{}, false},
		{"empty text", "", investigations.Report{}, false},
		{"missing summary", `{"finding":"f"}`, investigations.Report{}, false},
		{"empty finding", `{"summary":"s","finding":""}`, investigations.Report{}, false},
		{"null summary", `{"summary":null,"finding":"f"}`, investigations.Report{}, false},
		{"summary a number", `{"summary":42,"finding":"f"}`, investigations.Report{}, false},
		{"finding an object", `{"summary":"s","finding":{"a":1}}`, investigations.Report{}, false},
		{"fix a string", `{"summary":"s","finding":"f","fix":"do x"}`, investigations.Report{}, false},
		{"fix text a number", `{"summary":"s","finding":"f","fix":{"kind":"text","text":1}}`, investigations.Report{}, false},
		{"last object not JSON", obj + ` and {not json}`, investigations.Report{}, false},
		{"odd quotes in prose before", `He said "it broke. ` + obj, investigations.Report{}, false},
		{"stray brace in prose before", `Note { this. ` + obj, investigations.Report{}, false},
		{"window starts inside a string", `{"summary":"s","finding":"` + strings.Repeat("y", 256<<10) + `"} ` + obj, investigations.Report{}, false},
		{"300 KiB before the object", long300 + obj, want, true},
		{"object only before the last 256 KiB", obj + long300, investigations.Report{}, false},
		{"100,000 nested braces", nested, investigations.Report{}, false},
		{"100,000 nested braces closed", closedNested, investigations.Report{}, false},
		{"100,000 nested braces before an object", nested + obj, investigations.Report{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := investigations.ParseReport(tc.text)
			if ok != tc.ok {
				t.Errorf("ok = %v, want %v", ok, tc.ok)
			}
			w := tc.want
			if !tc.ok {
				w = investigations.Report{Summary: investigations.SummaryNotFormatted, Finding: tc.text}
			}
			if got != w {
				t.Errorf("got %s, want %s", short(got), short(w))
			}
		})
	}
}

func TestPartialReport(t *testing.T) {
	t.Parallel()

	got := investigations.PartialReport("Done.\n"+`{"summary":"s","finding":"f","fix":{"kind":"text","text":"x"}}`, investigations.SummaryStopped)
	want := investigations.Report{Summary: "s", Finding: "f", Fix: "x", FixKind: investigations.FixText}
	if got != want {
		t.Errorf("well-formed: got %s, want %s", short(got), short(want))
	}

	const prose = "So far the database looks slow; checking deployments next."
	summary := investigations.BudgetSummary(investigations.ReasonBudgetTurns)
	got = investigations.PartialReport(prose, summary)
	want = investigations.Report{Summary: summary, Finding: prose}
	if got != want {
		t.Errorf("prose: got %s, want %s", short(got), short(want))
	}

	if got := investigations.PartialReport("", investigations.SummaryStopped); got != (investigations.Report{}) {
		t.Errorf("empty text: got %s, want no report", short(got))
	}
}

func TestFilterReportCleansAndCuts(t *testing.T) {
	t.Parallel()

	gh := githubToken()
	in := investigations.Report{
		Summary: "a\x00b\xffc " + gh,
		Finding: "finding " + gh,
		Fix:     "fix " + gh,
		FixKind: investigations.FixText,
	}
	got, err := investigations.FilterReport(in)
	if err != nil {
		t.Fatalf("FilterReport: %v", err)
	}
	want := investigations.Report{
		Summary: "a\uFFFDb\uFFFDc [REDACTED:github_token]",
		Finding: "finding [REDACTED:github_token]",
		Fix:     "fix [REDACTED:github_token]",
		FixKind: investigations.FixText,
	}
	if got != want {
		t.Errorf("got %s, want %s", short(got), short(want))
	}

	// Cuts by characters, never splitting a marker.
	for _, tc := range []struct {
		name string
		max  int
		set  func(r *investigations.Report, s string)
		get  func(r investigations.Report) string
	}{
		{"summary", 2_000, func(r *investigations.Report, s string) { r.Summary = s }, func(r investigations.Report) string { return r.Summary }},
		{"finding", 64_000, func(r *investigations.Report, s string) { r.Finding = s }, func(r investigations.Report) string { return r.Finding }},
		{"fix", 128_000, func(r *investigations.Report, s string) { r.Fix = s }, func(r investigations.Report) string { return r.Fix }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var r investigations.Report
			tc.set(&r, strings.Repeat("é", tc.max+1000))
			r.FixKind = fixKindFor(r.Fix)
			out, err := investigations.FilterReport(r)
			if err != nil {
				t.Fatalf("FilterReport: %v", err)
			}
			if n := utf8.RuneCountInString(tc.get(out)); n != tc.max {
				t.Errorf("want %d characters, got %d", tc.max, n)
			}

			// A token whose marker would straddle the bound is cut before it.
			r = investigations.Report{}
			tc.set(&r, strings.Repeat("é", tc.max-10)+" "+gh+" tail")
			r.FixKind = fixKindFor(r.Fix)
			out, err = investigations.FilterReport(r)
			if err != nil {
				t.Fatalf("FilterReport: %v", err)
			}
			got := tc.get(out)
			if strings.Contains(got, "[REDACTED") || strings.Contains(got, gh[:4]) {
				t.Errorf("the cut split a marker or kept the token: tail %q", got[max(0, len(got)-40):])
			}
			if n := utf8.RuneCountInString(got); n != tc.max-9 {
				t.Errorf("want the cut moved back to before the marker (%d characters), got %d", tc.max-9, n)
			}
		})
	}

	// A filter error drops every part.
	for _, part := range []string{"summary", "finding", "fix"} {
		r := investigations.Report{Summary: "s", Finding: "f", Fix: "x", FixKind: investigations.FixText}
		big := strings.Repeat("a", 4<<20+1)
		switch part {
		case "summary":
			r.Summary = big
		case "finding":
			r.Finding = big
		case "fix":
			r.Fix = big
		}
		got, err := investigations.FilterReport(r)
		if !errors.Is(err, investigations.ErrFilter) {
			t.Errorf("%s over the bound: want an error wrapping ErrFilter, got %v", part, err)
		}
		if got != (investigations.Report{}) {
			t.Errorf("%s over the bound: want no report, got %s", part, short(got))
		}
	}
}

func TestFilterReportFixKind(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   investigations.Report
		want investigations.Report
	}{
		{"no fix drops a kind", investigations.Report{Summary: "s", Finding: "f", FixKind: investigations.FixDiff},
			investigations.Report{Summary: "s", Finding: "f"}},
		{"a fix with no kind is text", investigations.Report{Summary: "s", Finding: "f", Fix: "x"},
			investigations.Report{Summary: "s", Finding: "f", Fix: "x", FixKind: investigations.FixText}},
		{"an unknown kind is text", investigations.Report{Summary: "s", Finding: "f", Fix: "x", FixKind: "patch"},
			investigations.Report{Summary: "s", Finding: "f", Fix: "x", FixKind: investigations.FixText}},
		{"a diff keeps its kind", investigations.Report{Summary: "s", Finding: "f", Fix: "@@ -1 +1 @@\n-a\n+b", FixKind: investigations.FixDiff},
			investigations.Report{Summary: "s", Finding: "f", Fix: "@@ -1 +1 @@\n-a\n+b", FixKind: investigations.FixDiff}},
		{"a diff with no hunk is text", investigations.Report{Summary: "s", Finding: "f", Fix: "a to b", FixKind: investigations.FixDiff},
			investigations.Report{Summary: "s", Finding: "f", Fix: "a to b", FixKind: investigations.FixText}},
	}
	for _, tc := range cases {
		got, err := investigations.FilterReport(tc.in)
		if err != nil {
			t.Fatalf("%s: FilterReport: %v", tc.name, err)
		}
		if got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, short(got), short(tc.want))
		}
	}

	// The invariant of the fix_kind CHECK holds over a spread of inputs.
	for _, fix := range []string{"", "x", "@@ -1 +1 @@", "\x00", strings.Repeat("é", 130_000), "@@\n" + githubToken()} {
		for _, kind := range []investigations.FixKind{"", investigations.FixText, investigations.FixDiff, "other"} {
			got, err := investigations.FilterReport(investigations.Report{Summary: "s", Finding: "f", Fix: fix, FixKind: kind})
			if err != nil {
				t.Fatalf("FilterReport: %v", err)
			}
			if (got.Fix == "") != (got.FixKind == "") || (got.FixKind != "" && got.FixKind != investigations.FixText && got.FixKind != investigations.FixDiff) {
				t.Errorf("fix %q kind %q: got fix of %d bytes with kind %q", short1(fix), kind, len(got.Fix), got.FixKind)
			}
		}
	}

	// ParseReport and PartialReport keep the same invariant.
	for _, text := range []string{
		`{"summary":"s","finding":"f","fix":{"kind":"diff","text":""}}`,
		`{"summary":"s","finding":"f","fix":{"kind":"diff","text":"x"}}`,
		`{"summary":"s","finding":"f","fix":{"kind":"diff","text":"@@"}}`,
		"prose",
	} {
		for _, r := range []investigations.Report{func() investigations.Report { r, _ := investigations.ParseReport(text); return r }(),
			investigations.PartialReport(text, investigations.SummaryStopped)} {
			if (r.Fix == "") != (r.FixKind == "") {
				t.Errorf("%q: fix %q with kind %q", text, r.Fix, r.FixKind)
			}
		}
	}
}

func TestFilterFinding(t *testing.T) {
	t.Parallel()

	got, err := investigations.FilterFinding("so far\x00 " + githubToken() + " " + strings.Repeat("é", 70_000))
	if err != nil {
		t.Fatalf("FilterFinding: %v", err)
	}
	if !strings.HasPrefix(got, "so far\uFFFD [REDACTED:github_token] ") {
		t.Errorf("not cleaned and filtered: %q", got[:min(len(got), 60)])
	}
	if n := utf8.RuneCountInString(got); n != 64_000 {
		t.Errorf("want 64,000 characters, got %d", n)
	}

	got, err = investigations.FilterFinding(strings.Repeat("a", 4<<20+1))
	if !errors.Is(err, investigations.ErrFilter) || got != "" {
		t.Errorf("over the bound: want no text and an error wrapping ErrFilter, got %d bytes and %v", len(got), err)
	}
}

func TestCleanText(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		"":                 "",
		"plain":            "plain",
		"a\x00b":           "a\uFFFDb",
		"a\xffb":           "a\uFFFDb",
		"\xff\xfe":         "\uFFFD\uFFFD",
		"\xe2\x82":         "\uFFFD\uFFFD",
		"keeps \uFFFD é 日": "keeps \uFFFD é 日",
	} {
		if got := investigations.CleanText(in); got != want {
			t.Errorf("CleanText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBudgetSummary(t *testing.T) {
	t.Parallel()

	for r, want := range map[investigations.EndReason]string{
		investigations.ReasonBudgetTokens:       "Partial finding: the run reached its token budget.",
		investigations.ReasonBudgetTurns:        "Partial finding: the run reached its turn budget.",
		investigations.ReasonBudgetTime:         "Partial finding: the run reached its time budget.",
		investigations.ReasonFilterFailed:       "",
		investigations.ReasonQueueFull:          "",
		investigations.ReasonInvestigatorFailed: "",
		"":                                      "",
	} {
		if got := investigations.BudgetSummary(r); got != want {
			t.Errorf("BudgetSummary(%q) = %q, want %q", r, got, want)
		}
	}
	if investigations.SummaryNotFormatted != "The investigator's answer was not in the report format." {
		t.Errorf("SummaryNotFormatted = %q", investigations.SummaryNotFormatted)
	}
	if investigations.SummaryStopped != "Partial finding: the run was stopped." {
		t.Errorf("SummaryStopped = %q", investigations.SummaryStopped)
	}
}

// githubToken builds a made-up GitHub token at run time.
func githubToken() string { return "gh" + "p_" + strings.Repeat("a1B2c3D4", 5)[:36] }

func fixKindFor(fix string) investigations.FixKind {
	if fix == "" {
		return ""
	}
	return investigations.FixText
}

func jsonString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}

func short1(s string) string {
	if len(s) > 40 {
		return s[:40] + "…"
	}
	return s
}

func short(r investigations.Report) string {
	return "{summary " + short1(r.Summary) + ", finding " + short1(r.Finding) + ", fix " + short1(r.Fix) + ", kind " + string(r.FixKind) + "}"
}
