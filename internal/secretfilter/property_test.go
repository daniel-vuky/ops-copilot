package secretfilter_test

import (
	"encoding/json"
	"math/rand"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// propertyTokens is the alphabet of TestTextProperties: keys, separators,
// quotes, line ends, schemes, padding, markers, URL and Azure parts and
// brackets, the pieces the stages read as context. Escaped forms are built
// from a backslash and the escaped byte, so no tool rewrites them.
var propertyTokens = []string{
	// Keys, and keys that open a quoted secret value.
	"password", "token", "key", "pin", "otp", "api_keys", "secrets", "Cookie",
	"Authorization", "user", "Pwd", "x", "a", "b1", "-", "_", ".", "$cfg",
	`password="`, "token='",
	// Separators.
	"=", ":", "=>", "%3D", "%3A", " ", " ", "\t", ",", ";", "&", "?", "#",
	// Quotes and escapes.
	`"`, `"`, "'", `\` + `"`, `\` + "'", `\`, `\` + `\`, "%22", `\` + "u0022",
	// Line ends, real and escaped.
	"\n", "\n", "\r\n", `\` + "n",
	// Schemes and padding.
	"Bearer ", "bearer", "Basic ", "Token ", "Digest ", "%20", "+", "abc=", "==",
	// Markers, real and look-alike.
	"[REDACTED:secret]", "[REDACTED:high_entropy]", "[REDACTED:jwt]",
	"[REDACTED:connection_string]", "[REDACTED:x]",
	// URLs, Azure keys and brackets.
	"://", "x://u:", "@", "/", "sig=", "AccountKey=", "[", "]", "{", "}",
	"%5B", "%5D", "[0]", "[]",
	// Long runs and known formats, and the parts of formats that can end
	// inside a run of letters and digits.
	hex32, awsDocSample, sha1Empty, jwtSample, "NR" + "AL", "hooks.sl" + "ack.com/services/",
}

// propertyForms are the planted values: each holds plantedValue where a
// rule must replace it, and is planted on a line of its own.
var propertyForms = []string{
	"password=%s", "password: %s", `"password":"%s"`, "pin => '%s'",
	"user[password]=%s", `\"token\":\"%s\"`, "Authorization: Bearer %s",
	"pg://u:%s@h/db", "Server=h;Pwd=%s;",
	// Values that cross a quote of their own line, which may close a quote
	// the random text opened (ADR 0013 §5).
	`Cookie: a="b"; sid=%s`, `token: {"a": "%s"}`, `secret: ["%s"]`, `token: 'x"%s'`,
	"cookie: it's; sid=%s",
	// Bracketed keys holding a separator, nested brackets and "=>" after ';'.
	"user[db:password]=%s", "$cfg['db:password'] = '%s'", "x[a[password]]=%s",
	"x=1; password => '%s'",
}

// plantedValue is the synthetic secret TestTextProperties plants.
const plantedValue = "Plant3dValue"

// TestTextProperties runs Text and JSON on seeded random sequences of
// propertyTokens. It checks that a second pass changes nothing but for the
// two classes doc.go names, and that no planted secret survives: the known
// format of the fuzz targets between blanks, and a value under a secret key
// planted on a line of its own after the random text.
func TestTextProperties(t *testing.T) {
	t.Parallel()
	const n = 60000
	start := time.Now()
	r := rand.New(rand.NewSource(20261201)) //nolint:gosec // G404: a fixed seed, not a secret
	var b strings.Builder
	for i := range n {
		b.Reset()
		for k := 1 + r.Intn(10); k > 0; k-- {
			b.WriteString(propertyTokens[r.Intn(len(propertyTokens))])
		}
		in := b.String()
		o := secretfilter.Options{ToolOutput: i%2 == 0}

		got := checkTextSecondPass(t, in, o)
		if strings.Contains(got, plantedTail) {
			continue // the alphabet holds the known format
		}
		if out := mustTextOpts(t, in+" "+planted+" "+in, o); strings.Contains(out, plantedTail) {
			t.Fatalf("the planted known format survived in %q", out)
		}
		form := propertyForms[r.Intn(len(propertyForms))]
		line := in + "\n" + strings.Replace(form, "%s", plantedValue, 1) + "\n"
		if out := mustTextOpts(t, line, o); strings.Contains(out, plantedValue) {
			t.Fatalf("the planted value survived: %q gave %q", line, out)
		}

		if i%8 == 0 {
			doc, err := json.Marshal(map[string]any{in: in, "a": []any{in, 1}})
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			checkJSONSecondPass(t, doc, o)
		}
	}
	t.Logf("%d inputs in %v", n, time.Since(start).Round(time.Millisecond))
}

// TestTextSecondPassFound keeps inputs whose second pass once changed the
// output: quoted and bracketed keys whose text a first pass replaced or
// joined with a marker (ADR 0013 §5), and a basic_auth scheme whose refused
// value was the next scheme.
func TestTextSecondPassFound(t *testing.T) {
	t.Parallel()
	bs, q := `\`, `"`
	for _, in := range []string{
		"=>" + hex32 + "_Pwd" + shMarker + sha1Empty + "://Digest ",
		"AccountKey='password'token==$cfg" + bs + "'=." + bs + q + bs + "'",
		"'://Token ://" + bs + "':passwordBasic -ssh_keys",
		"\r\nAccountKey=Basic Basic  AuthorizationToken " + jwtSample + "x://u:Token /",
		"@%3Apasswords" + q + "DB Password" + q + "token:passwordabc=]" + bs + q + "=>" + bs + "n",
		q + "DB Password" + q + "%20keyAuthorization=>@" + bs + q + "==.Token ]",
		"keys/reset/" + q + shMarker + ":password:password" + awsDocSample + bs + q + ":password\ntoken/x/",
		// A cookie value inside a quoted value once ran past its closing
		// quote.
		q + "password" + q + ":" + q + "set-cookie==" + q + "\n",
		"password=" + shMarker + "Token" + q + "password" + q + ":" + q + "otp=" + bs + "'" + q + "\n",
	} {
		for _, o := range []secretfilter.Options{{}, {ToolOutput: true}} {
			got := mustTextOpts(t, in, o)
			if again := mustTextOpts(t, got, o); again != got {
				t.Errorf("second pass on Text(%q) changed %q to %q", in, got, again)
			}
		}
	}
}

// checkTextSecondPass returns Text(in, o) and fails the test when a second
// pass changes it, unless the change is one of the two classes doc.go
// names: the URL class (see urlCutByLaterStage), after which a third pass
// must change nothing, or the connection-string class (see
// connValueRetaken), after which each pass must be another step of that
// class, at most one per line end, until a pass changes nothing.
func checkTextSecondPass(t *testing.T, in string, o secretfilter.Options) string {
	t.Helper()
	got := mustTextOpts(t, in, o)
	checkLaterPasses(t, "Text", in, got, func(s string) string { return mustTextOpts(t, s, o) }, connValueRetaken)
	return got
}

// checkJSONSecondPass is checkTextSecondPass for JSON. A step of the
// connection-string class changes JSON strings only, each as in Text (see
// connStringsRetaken).
func checkJSONSecondPass(t *testing.T, doc []byte, o secretfilter.Options) {
	t.Helper()
	pass := func(in string) string {
		out, err := secretfilter.JSON([]byte(in), o)
		if err != nil {
			t.Fatalf("JSON(%q): %v", in, err)
		}
		return string(out)
	}
	checkLaterPasses(t, "JSON", string(doc), pass(string(doc)), pass, connStringsRetaken)
}

// checkLaterPasses fails the test when a pass over got, the output of
// what on in, changes it outside the two classes doc.go names. connStep
// reports whether a pass is a step of the connection-string class.
func checkLaterPasses(t *testing.T, what, in, got string, pass func(string) string, connStep func(first, second string) bool) {
	t.Helper()
	again := pass(got)
	switch {
	case again == got:
		return
	case urlCutByLaterStage(got, again):
		if third := pass(again); third != again {
			t.Fatalf("third pass on %s(%q) changed %q to %q", what, in, again, third)
		}
		return
	case !connStep(got, again):
		t.Fatalf("second pass on %s(%q) changed %q to %q", what, in, got, again)
	}
	for steps := strings.Count(got, "\n") + strings.Count(got, "\r") + strings.Count(got, `\n`) + strings.Count(got, `\r`); ; steps-- {
		next := pass(again)
		switch {
		case next == again:
			return
		case steps == 0 || !connStep(again, next):
			t.Fatalf("pass after %q on %s(%q) changed it to %q", again, what, in, next)
		}
		again = next
	}
}

// connStringsRetaken reports whether a pass that turned the JSON document
// first into second is a step of the connection-string class: the two
// hold the same tokens but for strings, each changed as connValueRetaken
// says.
func connStringsRetaken(first, second string) bool {
	a, b := jsonTokens(first), jsonTokens(second)
	if len(a) != len(b) || first == second {
		return false
	}
	for i := range a {
		if a[i] == b[i] {
			continue
		}
		sa, okA := a[i].(string)
		sb, okB := b[i].(string)
		if !okA || !okB || !connValueRetaken(sa, sb) {
			return false
		}
	}
	return true
}

// jsonTokens returns the tokens of the JSON document doc, numbers as
// json.Number.
func jsonTokens(doc string) []json.Token {
	d := json.NewDecoder(strings.NewReader(doc))
	d.UseNumber()
	var out []json.Token
	for {
		tok, err := d.Token()
		if err != nil {
			return out
		}
		out = append(out, tok)
	}
}

// mustTextOpts returns Text(in, o), failing the test on an error.
func mustTextOpts(t *testing.T, in string, o secretfilter.Options) string {
	t.Helper()
	out, err := secretfilter.Text(in, o)
	if err != nil {
		t.Fatalf("Text(%q): %v", in, err)
	}
	return out
}

// The markers urlCutByLaterStage reads.
const (
	csMarker = "[REDACTED:connection_string]"
	shMarker = "[REDACTED:secret]"
	heMarker = "[REDACTED:high_entropy]"
)

// urlTextEnds are the bytes that end a URL password (connURLRE).
const urlTextEnds = " \t\r\n/?#\"'"

// urlCutByLaterStage reports whether a second pass that turned first into
// second is the URL class doc.go names: second is first with pieces of
// text replaced by connection_string markers, each piece what a URL
// password holds (no whitespace, '/', '?', '#' or quote, and no marker),
// in the authority of a scheme://user:password@ that holds a secret or
// high_entropy marker. The two are matched side by side, trying each
// length of piece for each new marker.
func urlCutByLaterStage(first, second string) bool {
	type pos struct{ i, j int }
	failed := map[pos]bool{}
	var match func(i, j int) bool
	match = func(i, j int) bool {
		if i == len(first) && j == len(second) {
			return true
		}
		if failed[pos{i, j}] {
			return false
		}
		ok := i < len(first) && j < len(second) && first[i] == second[j] && match(i+1, j+1)
		if !ok && strings.HasPrefix(second[j:], csMarker) && inURLBesideLaterMarker(second, j, j+len(csMarker)) {
			for k := i; !ok && k < len(first) && !strings.ContainsRune(urlTextEnds, rune(first[k])) &&
				!strings.HasPrefix(first[k:], "[REDACTED:"); k++ {
				ok = match(k+1, j+len(csMarker))
			}
		}
		if !ok {
			failed[pos{i, j}] = true
		}
		return ok
	}
	return first != second && match(0, 0)
}

// inURLBesideLaterMarker reports whether s[a:b] lies in the authority of a
// scheme://user:password@ (the "//" possibly written "\/\/"), before its
// last '@', and that authority holds a secret or high_entropy marker.
func inURLBesideLaterMarker(s string, a, b int) bool {
	from := -1
	if i := strings.LastIndex(s[:a], "://"); i >= 0 {
		from = i + len("://")
	}
	if i := strings.LastIndex(s[:a], `:\/\/`); i >= 0 {
		from = max(from, i+len(`:\/\/`))
	}
	if from < 0 || strings.ContainsAny(s[from:a], urlTextEnds) {
		return false
	}
	to := b + strings.IndexAny(s[b:]+" ", urlTextEnds)
	auth := s[from:to]
	return strings.LastIndexByte(auth, '@')+from >= b &&
		(strings.Contains(auth, shMarker) || strings.Contains(auth, heMarker))
}

// connValueRetaken reports whether a pass that turned first into second is
// a step of the connection-string class doc.go names: second is first with
// pieces replaced, each piece the value of a quoted Password= or Pwd= key
// (see connQuoteBefore) as the connection_string stage reads it on its
// line (to a quote that is not doubled, a line end or the end of the
// text), holding a marker beside other text or starting with a doubled
// quote, and replaced by one connection_string marker. When that value
// ended at a line end, the text from the line end to the next quote of its
// kind that a backslash does not escape (or the end of the text) may be
// replaced by one secret marker as well: the secret-key rule reads it as
// the rest of the value. The two are matched side by side, as
// urlCutByLaterStage matches them.
func connValueRetaken(first, second string) bool {
	type pos struct{ i, j int }
	failed := map[pos]bool{}
	var match func(i, j int) bool
	match = func(i, j int) bool {
		if i == len(first) && j == len(second) {
			return true
		}
		if failed[pos{i, j}] {
			return false
		}
		ok := i < len(first) && j < len(second) && first[i] == second[j] && match(i+1, j+1)
		if q := connQuoteBefore(first, i); !ok && q != 0 && strings.HasPrefix(second[j:], csMarker) {
			k, after := connQuotedEnd(first, i, q), j+len(csMarker)
			if v := first[i:k]; markerRE.MatchString(v) && !markerRunRE.MatchString(v) || strings.HasPrefix(v, string([]byte{q, q})) {
				ok = match(k, after)
				if !ok && k < len(first) && isLineEndByte(first[k]) && strings.HasPrefix(second[after:], shMarker) {
					ok = match(escapedQuoteEnd(first, k, q), after+len(shMarker))
				}
			}
		}
		if !ok {
			failed[pos{i, j}] = true
		}
		return ok
	}
	return first != second && match(0, 0)
}

// connQuoteBefore returns the quote, " or ', that ends s[:i] and opens the
// value of a Password= or Pwd= key, blanks allowed around the '=', as the
// connection_string stage reads it, and 0 otherwise. The key is read as
// that stage reads it: blanks and one closing quote skipped, then a run of
// letters, digits, '_', '.' and '-', less an escape glued before it (\n,
// \r, \t, \uXXXX or %XX) and its leading bytes that are not letters or
// digits.
func connQuoteBefore(s string, i int) byte {
	if i == 0 || s[i-1] != '"' && s[i-1] != '\'' {
		return 0
	}
	k := strings.TrimRight(s[:i-1], " \t")
	if !strings.HasSuffix(k, "=") {
		return 0
	}
	k = strings.TrimRight(k[:len(k)-1], " \t")
	for _, q := range []string{`\"`, `\'`, `"`, "'", "%22", "%27", `\` + "u0022", `\` + "u0027"} {
		if strings.HasSuffix(k, q) {
			k = strings.TrimRight(k[:len(k)-len(q)], " \t")
			break
		}
	}
	start := len(k)
	for start > 0 && (isAlnumByte(k[start-1]) || strings.IndexByte("_.-", k[start-1]) >= 0) {
		start--
	}
	key := k[start:]
	switch {
	case start == 0:
	case k[start-1] == '\\' && len(key) >= 5 && key[0] == 'u' && isHexText(key[1:5]):
		key = key[5:]
	case k[start-1] == '\\' && key != "" && strings.IndexByte("nrt", key[0]) >= 0:
		key = key[1:]
	case k[start-1] == '%' && len(key) >= 2 && isHexText(key[:2]):
		key = key[2:]
	}
	if key = strings.TrimLeft(key, "_.-"); strings.EqualFold(key, "password") || strings.EqualFold(key, "pwd") {
		return s[i-1]
	}
	return 0
}

// connQuotedEnd returns where a connection-string value quoted with q, read
// from s[i], ends on its line: at a q that is not doubled, a line end or
// the end of s (a doubled q stands for the quote).
func connQuotedEnd(s string, i int, q byte) int {
	for ; i < len(s) && !isLineEndByte(s[i]); i++ {
		if s[i] != q {
			continue
		}
		if i+1 == len(s) || s[i+1] != q {
			return i
		}
		i++
	}
	return i
}

// escapedQuoteEnd returns the index of the first q in s from s[i] that a
// backslash does not escape, or len(s).
func escapedQuoteEnd(s string, i int, q byte) int {
	for ; i < len(s) && s[i] != q; i++ {
		if s[i] == '\\' {
			i++
		}
	}
	return min(i, len(s))
}

// markerRE matches a [REDACTED:<kind>] marker, and markerRunRE text made
// only of markers, which the connection_string stage does not take
// (ADR 0013 §5).
var (
	markerRE    = regexp.MustCompile(`\[REDACTED:[a-z_]+\]`)
	markerRunRE = regexp.MustCompile(`^(?:\[REDACTED:[a-z_]+\])+$`)
)

func isLineEndByte(c byte) bool { return c == '\n' || c == '\r' }

func isAlnumByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

func isHexText(s string) bool {
	return strings.Trim(s, "0123456789abcdefABCDEF") == ""
}
