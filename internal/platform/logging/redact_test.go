package logging_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// hookTok is a synthetic webhook token (43 base64url characters, like the
// real ones of ADR 0012 §6). It is not a secret.
const hookTok = "EXAMPLEwebhookTOKEN0000000000000000000000ab"

// hexTok is a synthetic webhook token whose first characters are hex digits,
// so a stray '%' before it decodes as an escape and eats part of it. It is
// not a secret.
const hexTok = "ab12cd34EXAMPLEhexLEADINGwebhookTOKEN000000"

// logged runs emit against a fresh logging.New logger and returns the one
// JSON line it wrote, decoded.
func logged(t *testing.T, emit func(l *slog.Logger)) (string, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	emit(logging.New(&buf, slog.LevelDebug))
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("output is not one JSON object: %v: %q", err, buf.String())
	}
	return buf.String(), line
}

// carriers are the places a value can reach a log line: the message, plain,
// grouped and With attributes, an error, and the ErrorLog *log.Logger.
var carriers = []struct {
	name string
	emit func(l *slog.Logger, v string)
}{
	{"message", func(l *slog.Logger, v string) { l.Info(v) }},
	{"message in a sentence", func(l *slog.Logger, v string) { l.Info("request to " + v + " failed") }},
	{"string attr", func(l *slog.Logger, v string) { l.Info("m", slog.String("path", v)) }},
	{"grouped attr", func(l *slog.Logger, v string) {
		l.Info("m", slog.Group("req", slog.Group("url", slog.String("path", v))))
	}},
	{"With attr", func(l *slog.Logger, v string) { l.With(slog.String("path", v)).Info("m") }},
	{"With in a group", func(l *slog.Logger, v string) { l.WithGroup("g").With(slog.String("path", v)).Info("m") }},
	{"error", func(l *slog.Logger, v string) {
		l.Info("m", slog.Any("error", fmt.Errorf("post %q: %w", v, errors.New("refused"))))
	}},
	{"ErrorLog", func(l *slog.Logger, v string) {
		slog.NewLogLogger(l.Handler(), slog.LevelError).Printf("http: read %s: connection reset", v)
	}},
}

// encoded escapes "/" n extra times: 0 gives %2F, 1 gives %252F. Decoding it
// back to "/" takes n+1 rounds.
func encoded(n int) string {
	s := "%2F"
	for range n {
		s = strings.ReplaceAll(s, "%", "%25")
	}
	return s
}

func TestRedactHooks(t *testing.T) {
	t.Parallel()

	paths := []string{
		"/hooks/azure/" + hookTok,
		"/HOOKS/newrelic/" + hookTok,
		"/Hooks/Azure/" + hookTok,
		"%2Fhooks%2Fazure%2F" + hookTok,
		"/%68ooks/azure/" + hookTok,
		"/%2568ooks/azure/" + hookTok,
		"%252Fhooks%252Fazure%252F" + hookTok,
		"/hooks%25252Fazure%25252F" + hookTok,
		"/hooks" + encoded(5) + "azure" + encoded(5) + hookTok,
		"/hooks" + encoded(20) + "azure" + encoded(20) + hookTok,
		"/hooks/" + hookTok,
		"/hooks//azure/" + hookTok,
		"/x/hooks/../hooks/azure/" + hookTok,
		"/hooks/azure/" + hookTok + "?x=1#f",
		"/hooks/azure/" + hookTok + " 100% done",
		"/hooks/azure/" + hookTok + "%zz",
		"https://example.test/hooks/newrelic/" + hookTok,
		// Exempt-form tricks.
		"/hooks/azure/[redacted]" + hookTok,
		"/hooks/azure/[redacted]/" + hookTok,
		"/hooks/newrelic/[redacted]" + hookTok,
		"/hooks/[redacted]" + hookTok,
		"/hooks/[redacted]/" + hookTok,
		"/hooks/newrelic/{token}" + hookTok,
		"/hooks/newrelic/{token}/" + hookTok,
		"POST /hooks/azure/{token}" + hookTok,
		"/HOOKS/azure/[redacted]%2F" + hookTok,
		"/hooks/azure/%5Bredacted%5D" + hookTok,
		"/hooks/azure/[redacted]%25252F" + hookTok,
		"/hooks/azure/[redacted] /hooks/azure/" + hookTok,
		// An escape that decodes to a terminator does not end the tail.
		"/hooks/azure/%20" + hookTok,
		"/hooks/azure/abc%0A" + hookTok,
		"/hooks/azure/x%22" + hookTok,
		"/hooks/azure/x%27" + hookTok,
		"/hooks/azure/x%23" + hookTok,
		"/hooks/azure/x%2520" + hookTok,
		"/hooks/azure/[redacted]%3F" + hookTok,
		"/hooks/azure/[redacted]%20" + hookTok,
		"/hooks/azure/[redacted]%09" + hookTok,
		// JSON-escaped slashes.
		`hooks\/azure\/` + hookTok,
		`\/hooks\/azure\/` + hookTok,
		`/hooks\/azure/[redacted]\/` + hookTok,
		// A kept terminator escape right before "hooks" is a segment boundary.
		"x%20hooks/azure/" + hookTok,
		"q=%22hooks/azure/" + hookTok + "%22",
		"x%2520hooks/azure/" + hookTok,
		"x%09hooks/newrelic/" + hookTok,
		// Bound edges: 8 rounds still decode, 9 replace the whole value.
		"/hooks" + encoded(7) + "azure" + encoded(7) + hookTok,
		"/hooks" + encoded(8) + "azure" + encoded(8) + hookTok,
	}
	for _, p := range paths {
		for _, c := range carriers {
			t.Run(c.name+"/"+p, func(t *testing.T) {
				t.Parallel()

				out, _ := logged(t, func(l *slog.Logger) { c.emit(l, p) })
				if strings.Contains(out, hookTok) {
					t.Fatalf("token in log line: %s", out)
				}
				if !strings.Contains(out, "[redacted]") {
					t.Errorf("no [redacted] marker in log line: %s", out)
				}
			})
		}
	}
}

func TestRedactHooksExactForms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in, want string
	}{
		{"/hooks/azure/" + hookTok, "/hooks/[redacted]"},
		{"/HOOKS/newrelic/" + hookTok, "/HOOKS/[redacted]"},
		{"/x/hooks/../hooks/azure/" + hookTok, "/x/hooks/[redacted]"},
		{"/hooks/azure/" + hookTok + "?x=1#f", "/hooks/[redacted]?x=1#f"},
		{"/hooks/azure/" + hookTok + "#f", "/hooks/[redacted]#f"},
		{`post "/hooks/azure/` + hookTok + `": refused`, `post "/hooks/[redacted]": refused`},
		{"post '/hooks/azure/" + hookTok + "' x", "post '/hooks/[redacted]' x"},
		{"%2Fhooks%2Fazure%2F" + hookTok, "/hooks/[redacted]"},
		{"/%68ooks/azure/" + hookTok, "/hooks/[redacted]"},
		{"/hooks%25252Fazure%25252F" + hookTok, "/hooks/[redacted]"},
		{"/hooks/azure/[redacted]" + hookTok, "/hooks/[redacted]"},
		{"/HOOKS/azure/[redacted]%2F" + hookTok, "/HOOKS/[redacted]"},
		{"/hooks/azure/[redacted] /hooks/azure/" + hookTok, "/hooks/azure/[redacted] /hooks/[redacted]"},
		{"a /hooks/azure/" + hookTok + "\tb", "a /hooks/[redacted]\tb"},
		{"/hooks/azure/" + hookTok + " 100% done", "/hooks/[redacted] 100% done"},
		{"/hooks/azure/%20" + hookTok + " x", "/hooks/[redacted] x"},
		{"/hooks/azure/[redacted]%3F" + hookTok, "/hooks/[redacted]"},
		{"/hooks/azure/x%2520" + hookTok, "/hooks/[redacted]"},
		{`hooks\/azure\/` + hookTok, `hooks\/[redacted]`},
		{`"hooks\\/azure\\/` + hookTok + `"`, `"hooks\\/[redacted]"`},
		{`{"path":"\/hooks\/azure\/` + hookTok + `"}`, `{"path":"\/hooks\/[redacted]"}`},
		{"/hooks" + encoded(7) + "azure" + encoded(7) + hookTok, "/hooks/[redacted]"},
		{"/hooks" + encoded(8) + "azure" + encoded(8) + hookTok, "[redacted]"},
		{"x%20hooks/azure/" + hookTok, "x%20hooks/[redacted]"},
		{"q=%22hooks/azure/" + hookTok + "%22", "q=%22hooks/[redacted]"},
		{"plain" + encoded(7), "plain" + encoded(7)},
		{"plain" + encoded(8), "[redacted]"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()

			_, line := logged(t, func(l *slog.Logger) { l.Info("m", slog.String("v", tt.in)) })
			if got := line["v"]; got != tt.want {
				t.Errorf("v = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRedactHooksLeavesOtherValues(t *testing.T) {
	t.Parallel()

	unchanged := []string{
		"",
		"100% done",
		"50%2",
		"/api/projects/%2F",
		"/api/webhooks/azure",
		"webhooks/azure/x",
		"/hooks",
		"/hooks/",
		"/hooks?x=1",
		"/hooks/[redacted]",
		"/hooks/azure/[redacted]",
		"/hooks/newrelic/[redacted]",
		"/hooks/azure/[redacted]?x=1",
		"/hooks/azure/[redacted]#f",
		`"/hooks/azure/[redacted]"`,
		"/hooks/azure/[redacted] and more",
		"POST /hooks/azure/{token}",
		"POST /hooks/newrelic/{token}",
		"hooks are fine",
		"the hooks/ dir",
		"/api/x%20y",
		`\/hooks\/azure\/[redacted]`,
		`"\/hooks\/newrelic\/[redacted]"`,
		`"\\/hooks\\/azure\\/[redacted]"`,
	}
	for _, v := range unchanged {
		t.Run(v, func(t *testing.T) {
			t.Parallel()

			_, line := logged(t, func(l *slog.Logger) { l.Info(v, slog.String("v", v)) })
			if line["msg"] != v || line["v"] != v {
				t.Errorf("msg = %q, v = %q, want both %q", line["msg"], line["v"], v)
			}
		})
	}
}

func TestRedactHooksRoutePatternOnlyExact(t *testing.T) {
	t.Parallel()

	for _, v := range []string{
		"GET /hooks/azure/{token}",
		"POST /hooks/github/{token}",
		"POST /hooks/azure/{token} ",
		" POST /hooks/azure/{token}",
		"POST /hooks/azure/{token}x",
		"post /hooks/azure/{token}",
	} {
		t.Run(v, func(t *testing.T) {
			t.Parallel()

			_, line := logged(t, func(l *slog.Logger) { l.Info("m", slog.String("route", v)) })
			got, _ := line["route"].(string)
			if strings.Contains(got, "{token}") || !strings.Contains(got, "/hooks/[redacted]") {
				t.Errorf("route = %q, want the token part redacted", got)
			}
		})
	}
}

func TestRedactHooksAnyValuesBecomeText(t *testing.T) {
	t.Parallel()

	u, err := url.Parse("https://example.test/hooks/azure/" + hookTok + "?x=1")
	if err != nil {
		t.Fatal(err)
	}
	escaped, err := url.Parse("https://example.test/%68ooks/azure%2F" + hookTok)
	if err != nil {
		t.Fatal(err)
	}
	out, line := logged(t, func(l *slog.Logger) {
		l.Info("m",
			slog.Any("url", u),
			slog.Any("escaped", escaped),
			slog.Any("error", errors.New("dial /hooks/newrelic/"+hookTok)),
			slog.Any("plain_error", errors.New("boom")),
			slog.Any("nil", nil),
			slog.Any("bytes", []byte("POST /hooks/azure/"+hookTok)),
		)
	})
	if strings.Contains(out, hookTok) {
		t.Fatalf("token in log line: %s", out)
	}
	if got := line["url"]; got != "https://example.test/hooks/[redacted]?x=1" {
		t.Errorf("url = %#v, want the redacted URL text", got)
	}
	if got := line["error"]; got != "dial /hooks/[redacted]" {
		t.Errorf("error = %#v, want %q", got, "dial /hooks/[redacted]")
	}
	if got := line["plain_error"]; got != "boom" {
		t.Errorf("plain_error = %#v, want %q", got, "boom")
	}
	if got := line["bytes"]; got != "POST /hooks/[redacted]" {
		t.Errorf("bytes = %#v, want %q", got, "POST /hooks/[redacted]")
	}
	if v, ok := line["nil"]; !ok || v != nil {
		t.Errorf("nil = %#v (present %v), want JSON null", v, ok)
	}
}

func TestRedactHooksKeepsOtherKinds(t *testing.T) {
	t.Parallel()

	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	_, line := logged(t, func(l *slog.Logger) {
		l.Warn("m",
			slog.Int("n", 42),
			slog.Float64("f", 1.5),
			slog.Bool("b", true),
			slog.Duration("d", 2*time.Second),
			slog.Time("t", when),
			slog.Uint64("u", 7),
		)
	})
	if line["level"] != "WARN" {
		t.Errorf("level = %#v, want WARN", line["level"])
	}
	if line["n"] != float64(42) || line["f"] != 1.5 || line["u"] != float64(7) {
		t.Errorf("numbers = %#v %#v %#v, want JSON numbers 42, 1.5, 7", line["n"], line["f"], line["u"])
	}
	if line["b"] != true {
		t.Errorf("b = %#v, want JSON true", line["b"])
	}
	if line["d"] != float64(2*time.Second) {
		t.Errorf("d = %#v, want the duration as a JSON number of nanoseconds", line["d"])
	}
	if line["t"] != "2026-01-02T03:04:05Z" {
		t.Errorf("t = %#v, want the time as the handler formats it", line["t"])
	}
}

// TestRedactHooksLinear checks that the redactor stays linear on large
// adversarial values: each one must be logged well within a second, with the
// token still redacted.
func TestRedactHooksLinear(t *testing.T) {
	t.Parallel()

	const mib = 1 << 20
	tail := " /x/hooks/azure/" + hookTok
	tests := []struct {
		name string
		in   string
	}{
		{"backslash run in a tail", "/x/hooks/" + strings.Repeat(`\`, mib) + hookTok},
		{"escaped backslash run in a tail", "/x/hooks/" + strings.Repeat("%5C", mib) + hookTok},
		{"backslash run after hooks", "/hooks" + strings.Repeat(`\`, mib) + "x" + tail},
		{"alternating backslashes in a tail", "/x/hooks/" + strings.Repeat(`\x`, mib/2) + hookTok},
		{"backslash runs before slashes in a tail", "/x/hooks/" + strings.Repeat(`\\/`, mib/3) + hookTok},
		{"many hooks without a slash", strings.Repeat("/hooks", mib/6) + tail},
		{"many hooks inside a word", strings.Repeat("xhooks", mib/6) + tail},
		{"many exempt forms", strings.Repeat("/hooks/azure/[redacted] ", mib/24) + tail},
		{"many empty tails", strings.Repeat("/hooks/ ", mib/8) + tail},
		{"many terminator escapes before hooks", strings.Repeat("%20hooks", mib/8) + tail},
		{"percent run", strings.Repeat("%", mib) + tail},
		{"invalid escapes", strings.Repeat("%2", mib/2) + tail},
		{"kept terminator escapes", strings.Repeat("%20", mib/3) + tail},
		{"escapes at the decode bound", strings.Repeat(encoded(7), mib/len(encoded(7))) + tail},
		{"escapes past the decode bound", strings.Repeat(encoded(8), mib/len(encoded(8))) + tail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			start := time.Now()
			out, _ := logged(t, func(l *slog.Logger) { l.Info("m", slog.String("v", tt.in)) })
			if d := time.Since(start); d > time.Second {
				t.Errorf("logging a %d-byte value took %v, want under 1s", len(tt.in), d)
			}
			if strings.Contains(out, hookTok) {
				t.Errorf("token in log line (%d bytes)", len(out))
			}
		})
	}
}

// TestHasHooksWord checks the access log's test of ADR 0013 §8: "hooks" in
// any ASCII case and any depth of percent-encoding, as a whole word between
// bytes that cannot be part of a segment name.
func TestHasHooksWord(t *testing.T) {
	tests := []struct {
		p    string
		want bool
	}{
		{"/hooks/azure/" + hookTok, true},
		{"/HOOKS/azure/ " + hookTok, true},
		{"/Hooks/azure/\t" + hookTok, true},
		{"/%68ooks/azure/" + hookTok, true},
		{"/%2568ooks/azure/#" + hookTok, true},
		{"/%252568ooks/azure/?" + hookTok, true},
		{"/hooks /azure/" + hookTok, true},
		{"/hooks?/azure/" + hookTok, true},
		{"/hooks#/azure/" + hookTok, true},
		{"/x\"hooks\"/azure/" + hookTok, true},
		{"/x?hooks /azure/" + hookTok, true},
		{"/a%2Fhooks%2Fazure", true},
		{"/hooks", true},
		{"hooks", true},
		// Still decoding after the bound: fail closed.
		{"/x/%" + strings.Repeat("25", 9) + "41", true},
		{"/x/%" + strings.Repeat("25", 7) + "41", false},
		{"/api/webhooks", false},
		{"/docs/git-hooks", false},
		{"/hooksx/abc", false},
		{"/hook/s", false},
		{"/knowledge/42", false},
		{"/%41pi/x", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := logging.HasHooksWord(tt.p); got != tt.want {
			t.Errorf("HasHooksWord(%q) = %v, want %v", tt.p, got, tt.want)
		}
	}
}

// TestRedactTokenRuns checks the access log's mask of ADR 0013 §8: every run
// of 43 or more base64url characters (a webhook token's length), anywhere in
// the path after repeated percent-decoding, is written as "[redacted]", so a
// token sent to a near miss of a hook path never reaches the log.
func TestRedactTokenRuns(t *testing.T) {
	t.Parallel()

	escFirst := fmt.Sprintf("%%%02X", hookTok[0]) + hookTok[1:]
	tests := []struct {
		name, p, want string
	}{
		{"near miss hooks dot", "/hooks./azure/" + hookTok, "/hooks./azure/[redacted]"},
		{"near miss hook", "/hook/azure/" + hookTok, "/hook/azure/[redacted]"},
		{"near miss webhooks", "/webhooks/azure/" + hookTok, "/webhooks/azure/[redacted]"},
		{"api webhooks", "/api/webhooks/azure/" + hookTok, "/api/webhooks/azure/[redacted]"},
		{"dot after the token", "/hook/azure/" + hookTok + ".", "/hook/azure/[redacted]."},
		{"quoted token", "/hook/azure/\"" + hookTok + "\"", "/hook/azure/\"[redacted]\""},
		// A run of 43 or more is masked at the stage it appears, before
		// decoding further, so the escape before it keeps its '%'.
		{"escaped quotes", "/hook/azure/%22" + hookTok + "%22", "/hook/azure/%[redacted]\""},
		{"slash missing", "/hook/azure" + hookTok, "/hook/[redacted]"},
		{"token inside a segment", "/x/a.b~" + hookTok + "~c.d", "/x/a.b~[redacted]~c.d"},
		{"44 characters", "/hook/azure/" + hookTok + "x", "/hook/azure/[redacted]"},
		{"long run", "/" + strings.Repeat("a", 500) + "/x", "/[redacted]/x"},
		{"first segment", "/" + hookTok + "/x", "/[redacted]/x"},
		{"no slash", hookTok, "[redacted]"},
		{"two tokens", "/" + hookTok + "." + strings.ToUpper(hookTok), "/[redacted].[redacted]"},
		{"dash and underscore", "/x/" + strings.Repeat("-_", 21) + "a", "/x/[redacted]"},
		// Runs of 42 or fewer stay, as do runs broken by other bytes.
		{"42 characters", "/hook/azure/" + hookTok[:42], "/hook/azure/" + hookTok[:42]},
		{"42 then a dot", "/hook/azure/" + hookTok[:42] + ".x", "/hook/azure/" + hookTok[:42] + ".x"},
		{"broken by a dot", "/x/" + hookTok[:21] + "." + hookTok[21:], "/x/" + hookTok[:21] + "." + hookTok[21:]},
		{"broken by a plus", "/x/" + hookTok[:21] + "+" + hookTok[21:], "/x/" + hookTok[:21] + "+" + hookTok[21:]},
		{"broken by a tilde", "/x/" + hookTok[:21] + "~" + hookTok[21:], "/x/" + hookTok[:21] + "~" + hookTok[21:]},
		{"api webhooks alone", "/api/webhooks", "/api/webhooks"},
		{"git hooks", "/docs/git-hooks", "/docs/git-hooks"},
		{"short escapes kept raw", "/a%41/b%2Fc", "/a%41/b%2Fc"},
		{"empty", "", ""},
		{"root", "/", "/"},
		// A run that is 43 or more only after decoding is masked; a path
		// with a mask is written decoded.
		{"escaped first character", "/hook/azure/" + escFirst, "/hook/azure/%[redacted]"},
		{"escape escaped twice", "/hook/azure/" + strings.Replace(escFirst, "%", "%2525", 1), "/hook/azure/%[redacted]"},
		{"escape joins two halves", "/x/" + hookTok[:21] + "%41" + hookTok[22:], "/x/[redacted]"},
		{"escaped slashes", "/hook%2Fazure%2F" + hookTok, "/hook/azure%[redacted]"},
		{"escaped slashes twice", "/x/hook%252Fazure%252F" + hookTok + "%2520y", "/x/hook/azure%[redacted] y"},
		{"escape breaks the run", "/x/" + hookTok[:21] + "%2E" + hookTok[21:], "/x/" + hookTok[:21] + "%2E" + hookTok[21:]},
		{"43 only before decoding", "/hook/azure/" + escFirst[:44], "/hook/azure/%[redacted]"},
		{"42 at every stage", "/hook/azure/" + escFirst[:43], "/hook/azure/" + escFirst[:43]},
		// A stray '%' before a token that starts with hex digits decodes as
		// an escape and eats one or two of its characters; the run is caught
		// before that decoding.
		{"percent before a hex token", "/hook/azure/%" + hexTok, "/hook/azure/%[redacted]"},
		{"percent 2 before a hex token", "/hook/azure/%2" + hexTok, "/hook/azure/%[redacted]"},
		{"percent 25 before a hex token", "/webhooks/azure/%25" + hexTok, "/webhooks/azure/%[redacted]"},
		{"percent 2525 before a hex token", "/hook/azure/%2525" + hexTok, "/hook/azure/%[redacted]"},
		{"percent before a hex token mid-path", "/hook/azure/%" + hexTok + "/x%41", "/hook/azure/%[redacted]/xA"},
		{"invalid escape", "/x/%zz" + hookTok[3:], "/x/%zz" + hookTok[3:]},
		// '%' is a run character only in the request target as received
		// (RedactTargetTokenRuns), never in a decoded path.
		{"percent is not a run character", "/x/%" + hookTok[:42], "/x/%" + hookTok[:42]},
		// Decoding stops at the redactor's bound; a path still decoding past
		// it is replaced whole, failing closed.
		{"at the bound", "/x/%" + strings.Repeat("25", 7) + "41", "/x/%" + strings.Repeat("25", 7) + "41"},
		{"past the bound", "/x/%" + strings.Repeat("25", 9) + "41/y", "[redacted]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := logging.RedactTokenRuns(tt.p); got != tt.want {
				t.Errorf("RedactTokenRuns(%q) = %q, want %q", tt.p, got, tt.want)
			}
		})
	}
}

// TestRedactTokenRunsLinear checks that the mask stays linear on large
// adversarial paths (ADR 0013 §8).
func TestRedactTokenRunsLinear(t *testing.T) {
	t.Parallel()

	const mib = 1 << 20
	tests := []struct {
		name string
		in   string
	}{
		{"many short runs", strings.Repeat("/a", mib/2) + "/" + hookTok},
		{"many 42 runs", strings.Repeat("/"+hookTok[:42], mib/43) + "/" + hookTok},
		{"many token runs", strings.Repeat("."+hookTok, mib/44)},
		{"one long run", "/" + strings.Repeat("a", mib) + hookTok},
		{"percent run", "/" + strings.Repeat("%", mib) + "/" + hookTok},
		{"escapes at the decode bound", "/" + strings.Repeat(encoded(7), mib/len(encoded(7))) + "/" + hookTok},
		{"many escapes", strings.Repeat("%41", mib/3) + "/" + hookTok},
		{"many escaped hex tokens", strings.Repeat("/%2525"+hexTok, mib/49) + "/" + hookTok},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			start := time.Now()
			out := logging.RedactTokenRuns(tt.in)
			if d := time.Since(start); d > time.Second {
				t.Errorf("masking a %d-byte path took %v, want under 1s", len(tt.in), d)
			}
			if strings.Contains(out, hookTok) || !strings.HasSuffix(out, "[redacted]") {
				t.Errorf("the token is not masked at the end of the path (%d bytes)", len(out))
			}
		})
	}
}

// TestHasTargetTokenRun checks the stage-0 test of ADR 0013 §8: a run of 43
// or more base64url characters or '%' in the request target as it is, with
// no decoding.
func TestHasTargetTokenRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		p    string
		want bool
	}{
		{"/hook/azure/%" + hexTok, true},
		{"/hook/azure/" + hookTok + ".", true},
		{"/x/" + hookTok + "x", true},
		{"/x/" + hookTok[:42], false},
		{"/x/" + hookTok[:21] + "." + hookTok[21:], false},
		{"/x/%5A" + hookTok[1:40], false},
		{"/x/%5A" + hookTok[1:41], true},
		// '%' counts: a stray one, or the escapes of a token's characters,
		// cannot shorten the run below 43.
		{"/x/" + hookTok[:41] + "%", false},
		{"/x/" + hookTok[:42] + "%", true},
		{"/x/%" + hexTok[:2] + escByte(hexTok[2]) + hexTok[3:], true},
		{"/x/" + hexTok[:20] + "%" + hexTok[20:], true},
		{"/x/" + strings.Repeat("%", 43), true},
		{"/x/" + strings.Repeat("%", 42), false},
		{"/a%20b/c%2Fd", false},
		{"/api/webhooks", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := logging.HasTargetTokenRun(tt.p); got != tt.want {
			t.Errorf("HasTargetTokenRun(%q) = %v, want %v", tt.p, got, tt.want)
		}
	}
}

// escByte returns the percent-escape of c, such as "%31" for '1'.
func escByte(c byte) string {
	return fmt.Sprintf("%%%02X", c)
}

// TestRedactTargetTokenRuns checks the mask of ADR 0013 §8 on the request
// target as received: at stage 0, '%' counts as a run character, so a stray
// '%' that net/http would decode together with a token's own hex digits
// cannot shorten the run below 43; the later, decoded stages count base64url
// characters only. A run with its escapes is replaced whole, so neither a '%'
// nor a token character is left on either side of the mask.
func TestRedactTargetTokenRuns(t *testing.T) {
	t.Parallel()

	// slug is a 15-character Vietnamese name; percent-encoded it is one run
	// of 54 characters (an accepted cost of the rule).
	const slug = "\u0111\u01b0\u1eddng-ph\u1ed1-c\u1ed5-h\u00e0"
	tests := []struct {
		name, p, want string
	}{
		// A stray '%' eats the token's first two hex digits, and an escaped
		// token character after them splits the raw base64url run: 2 and 42
		// before decoding, 41 after.
		{"stray percent, escaped token character", "/x/%" + hexTok[:2] + escByte(hexTok[2]) + hexTok[3:], "/x/[redacted]"},
		// "%2a" eats one hex digit: 3 and 42 before decoding, 42 after.
		{"stray percent 2, escaped token character", "/x/%2" + hexTok[:2] + escByte(hexTok[2]) + hexTok[3:], "/x/[redacted]"},
		// A stray '%' inside the token eats two of its hex digits: 20 and 23
		// before decoding, 20 and 21 after.
		{"stray percent inside the token", "/x/" + hexTok[:20] + "%" + hexTok[20:], "/x/[redacted]"},
		// "34" decodes to '4', which joins the run and gives back the eaten
		// digits: 6, 2 and 36 before decoding, 42 after.
		{"stray percent, decoded byte joins the run", "/x/" + hexTok[:6] + "%" + hexTok[6:8] + escByte(hexTok[8]) + hexTok[9:], "/x/[redacted]"},
		{"stray percent, decoded byte joins the run unescaped", "/x/" + hexTok[:6] + "%" + hexTok[6:], "/x/[redacted]"},
		{"percent before a hex token", "/hook/azure/%" + hexTok, "/hook/azure/[redacted]"},
		{"percent 2 before a hex token", "/hook/azure/%2" + hexTok, "/hook/azure/[redacted]"},
		// The escapes next to a token are part of its run and go with it.
		{"escaped quotes", "/hook/azure/%22" + hookTok + "%22", "/hook/azure/[redacted]"},
		{"escape after the token", "/x/" + hookTok + "%2Fy/z", "/x/[redacted]/z"},
		{"other bytes around the run", "/x/a.b~%" + hexTok + "~c.d", "/x/a.b~[redacted]~c.d"},
		{"escapes after the run decode", "/x/%" + hexTok + "/y%2541", "/x/[redacted]/yA"},
		{"a lone percent makes 43", "/x/" + hookTok[:42] + "%", "/x/[redacted]"},
		{"percents only", "/x/" + strings.Repeat("%", 43) + "/y", "/x/[redacted]/y"},
		// The accepted cost: a long percent-encoded name is masked.
		{"percent-encoded Vietnamese slug", "/docs/" + url.PathEscape(slug), "/docs/[redacted]"},
		// Shorter runs, and ordinary paths, are returned as they are.
		{"42 characters", "/x/" + hookTok[:42], "/x/" + hookTok[:42]},
		{"41 characters and a percent", "/x/" + hookTok[:41] + "%", "/x/" + hookTok[:41] + "%"},
		{"42 then a dot", "/x/" + hookTok[:42] + ".x", "/x/" + hookTok[:42] + ".x"},
		{"short encoded name", "/docs/" + url.PathEscape("ph\u1edf"), "/docs/" + url.PathEscape("ph\u1edf")},
		{"root", "/", "/"},
		{"projects", "/projects", "/projects"},
		{"api webhooks", "/api/webhooks/azure", "/api/webhooks/azure"},
		{"short escapes", "/a%20b/c%2Fd", "/a%20b/c%2Fd"},
		{"encoded e acute", "/caf%C3%A9", "/caf%C3%A9"},
		{"dots and slashes", "/x/../y//z/", "/x/../y//z/"},
		{"empty", "", ""},
		// A path still decoding past the bound is replaced whole.
		{"past the bound", "/x/%" + strings.Repeat("25", 9) + "41/y", "[redacted]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := logging.RedactTargetTokenRuns(tt.p)
			if got != tt.want {
				t.Errorf("RedactTargetTokenRuns(%q) = %q, want %q", tt.p, got, tt.want)
			}
			if !strings.Contains(tt.want, "[redacted]") {
				return
			}
			for _, tok := range []string{hookTok, hexTok} {
				for i := 0; i+12 <= len(tok); i++ {
					if strings.Contains(got, tok[i:i+12]) {
						t.Errorf("RedactTargetTokenRuns(%q) = %q keeps %q", tt.p, got, tok[i:i+12])
						break
					}
				}
			}
		})
	}
}

// TestRedactTargetTokenRunsLinear checks that the stage-0 mask, with '%' as a
// run character, stays linear on large adversarial targets (ADR 0013 §8).
func TestRedactTargetTokenRunsLinear(t *testing.T) {
	t.Parallel()

	const mib = 1 << 20
	tests := []struct {
		name string
		in   string
	}{
		{"percent run", "/" + strings.Repeat("%", mib) + "/" + hookTok},
		{"percents and slashes", strings.Repeat("%/", mib/2) + "/" + hookTok},
		{"many 42 runs with a percent", strings.Repeat("/%"+hookTok[:41], mib/43) + "/" + hookTok},
		{"many escaped escapes", strings.Repeat("/%252541", mib/8) + "/" + hookTok},
		{"many stray percents in tokens", strings.Repeat("/"+hexTok[:20]+"%"+hexTok[20:], mib/45) + "/" + hookTok},
		{"many escapes", strings.Repeat("%41", mib/3) + "/" + hookTok},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			start := time.Now()
			has := logging.HasTargetTokenRun(tt.in)
			out := logging.RedactTargetTokenRuns(tt.in)
			if d := time.Since(start); d > time.Second {
				t.Errorf("masking a %d-byte target took %v, want under 1s", len(tt.in), d)
			}
			if !has || strings.Contains(out, hookTok) || !strings.HasSuffix(out, "[redacted]") {
				t.Errorf("the token is not masked at the end of the target (%d bytes, run %v)", len(out), has)
			}
		})
	}
}
