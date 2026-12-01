package secretfilter_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// TestJSONKeepsShape checks the rewrite of ADR 0012 §10: key order and
// number text are kept (an id above 2^53 round-trips exactly), nothing is
// HTML-escaped, and the output is compact.
func TestJSONKeepsShape(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"key order and blanks", " { \"b\" : 1 ,\n \"a\" : { } , \"c\" : [ ] } ", `{"b":1,"a":{},"c":[]}`},
		{"number text", `[1, 2.50, -0, 1e400, 1E-7, 12345678901234567890123]`,
			`[1,2.50,-0,1e400,1E-7,12345678901234567890123]`},
		{"an id above 2^53", `{"id":9007199254740993}`, `{"id":9007199254740993}`},
		{"literals", `{"d":null,"e":true,"f":false}`, `{"d":null,"e":true,"f":false}`},
		{"no html escaping", `{"g":"<a href=\"x\">&amp;</a>"}`, `{"g":"<a href=\"x\">&amp;</a>"}`},
		{"escapes", `{"h":"tab\tnl\nq\"bs\\ctl\u0001\/"}`, `{"h":"tab\tnl\nq\"bs\\ctl\u0001/"}`},
		{"unicode", `{"\u00e9":"\u00e9 😀 \u2028"}`, "{\"é\":\"é 😀  \"}"},
		{"invalid utf-8 becomes U+FFFD", "[\"a\xffb\"]", "[\"a�b\"]"},
		{"nested arrays", `[[],[[1]],[{},{"a":[null]}]]`, `[[],[[1]],[{},{"a":[null]}]]`},
		{"top-level string", ` "abc" `, `"abc"`},
		{"top-level number", "\n42\n", `42`},
		{"top-level literal", `null`, `null`},
		{"duplicate keys are kept", `{"a":1,"a":2}`, `{"a":1,"a":2}`},
		{"nesting at 10,000 levels", strings.Repeat(`{"a":`, 9999) + `[]` + strings.Repeat("}", 9999),
			strings.Repeat(`{"a":`, 9999) + `[]` + strings.Repeat("}", 9999)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertJSON(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
}

// TestJSONSecretKeys checks that the value of a secret-named key (ADR 0012
// §11, ADR 0013 §2) is replaced whole when it is a string, an object or an
// array, and kept when it is a number, a boolean or null.
func TestJSONSecretKeys(t *testing.T) {
	t.Parallel()
	const s = `"[REDACTED:secret]"`
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"string", `{"password":"hunter2"}`, `{"password":` + s + `}`},
		{"empty string", `{"password":""}`, `{"password":` + s + `}`},
		{"object", `{"apiKey":{"a":[1,{"b":"c"}]},"next":"ok"}`, `{"apiKey":` + s + `,"next":"ok"}`},
		{"array", `{"token":[1,"two",{"x":[]}],"next":1}`, `{"token":` + s + `,"next":1}`},
		{"empty object and array", `{"secret":{},"auth":[]}`, `{"secret":` + s + `,"auth":` + s + `}`},
		{"number", `{"secretCount":3}`, `{"secretCount":3}`},
		{"boolean", `{"session":true}`, `{"session":true}`},
		{"null", `{"auth":null}`, `{"auth":null}`},
		{"tokenId", `{"tokenId":"tk-1"}`, `{"tokenId":` + s + `}`},
		{"incidentKey", `{"incidentKey":"INC-1"}`, `{"incidentKey":` + s + `}`},
		{"author is not secret", `{"author":"bob","authored":"x"}`, `{"author":"bob","authored":"x"}`},
		{"single-word names", `{"DBPASSWORD":"x","x-licensekey":"y","monkey":"z","apikey_id":"w"}`,
			`{"DBPASSWORD":` + s + `,"x-licensekey":` + s + `,"monkey":"z","apikey_id":"w"}`},
		{"cookie header", `{"Set-Cookie":"a=b; sid=x"}`, `{"Set-Cookie":` + s + `}`},
		{"nested key", `{"outer":{"inner":[{"db_password":"x"}],"n":1}}`,
			`{"outer":{"inner":[{"db_password":` + s + `}],"n":1}}`},
		{"in arrays of objects", `[{"pwd":{"x":1}},{"pwd":[]},2]`, `[{"pwd":` + s + `},{"pwd":` + s + `},2]`},
		{"a secret inside a secret", `{"credentials":{"password":"x","user":"u"},"user":"u"}`,
			`{"credentials":` + s + `,"user":"u"}`},
		{"secret names are not keys of values", `{"name":"password"}`, `{"name":"password"}`},
		{"escaped key", `{"\u0070assword":"x"}`, `{"password":` + s + `}`},
		{"a marker again", `{"password":` + s + `}`, `{"password":` + s + `}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertJSON(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
}

// TestJSONNumbers covers ADR 0013 §6: a number under a key whose last
// segment is a password, secret, token, key, pin or otp word, or a name of
// the lists of ADR 0013 §2 (but cookies, tokens, sessionid, jsessionid and
// phpsessid), is replaced; other numbers, booleans and null stay.
func TestJSONNumbers(t *testing.T) {
	t.Parallel()
	const s = `"[REDACTED:secret]"`
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"password", `{"password":12345678}`, `{"password":` + s + `}`},
		{"pin", `{"pin":4821,"n":1}`, `{"pin":` + s + `,"n":1}`},
		{"single-word name", `{"dbpassword":123456,"clientsecret":12345}`, `{"dbpassword":` + s + `,"clientsecret":` + s + `}`},
		{"short name", `{"DB_PASS":-1.5e3}`, `{"DB_PASS":` + s + `}`},
		{"otp in an array of objects", `[{"otp":0},{"otp":1}]`, `[{"otp":` + s + `},{"otp":` + s + `}]`},
		{"key", `{"primary_key":1001,"sortKey":5}`, `{"primary_key":` + s + `,"sortKey":` + s + `}`},
		{"keys after a credential word", `{"api_keys":7}`, `{"api_keys":` + s + `}`},
		{"a key with a blank", `{"user pin":1234}`, `{"user pin":` + s + `}`},
		{"a key with a digit bracket", `{"api_key[0]":1}`, `{"api_key[0]":` + s + `}`},
		{"a number in a secret array", `{"pin":[1,2]}`, `{"pin":` + s + `}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertJSON(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
	for _, in := range []string{
		`{"token_ttl":3600,"max_tokens":4096,"session_id":42}`,
		`{"sessionid":1,"jsessionid":2,"phpsessid":3,"cookies":4,"tokens":5}`,
		`{"auth":5,"credentials":6,"session":7,"secretCount":8,"pin_length":6}`,
		`{"pin":true,"password":null,"otp":false}`,
	} {
		assertJSON(t, in, in, secretfilter.Options{})
	}
}

// TestJSONKeyNames covers the JSON side of ADR 0013 §2: in an object key,
// any byte that is not an ASCII letter or digit splits segments. A key an
// earlier stage masked is not secret-named by its marker's kind.
func TestJSONKeyNames(t *testing.T) {
	t.Parallel()
	const s = `"[REDACTED:secret]"`
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"a blank", `{"DB Password":"x","Api Key":"y"}`, `{"DB Password":` + s + `,"Api Key":` + s + `}`},
		{"a slash", `{"user/password":"x"}`, `{"user/password":` + s + `}`},
		{"brackets", `{"[password]":"x","user[password][0]":{"a":1}}`, `{"[password]":` + s + `,"user[password][0]":` + s + `}`},
		{"keys after a credential word", `{"ssh keys":["a"],"allKeys":["b"]}`, `{"ssh keys":` + s + `,"allKeys":["b"]}`},
		{"a last word that is not a secret word", `{"Api Key (old)":"x","API key #2":"y"}`, `{"Api Key (old)":"x","API key #2":"y"}`},
		{"a masked token as the key", `{"` + ghClassic + `":"v"}`, `{"` + redacted("github_token") + `":"v"}`},
		{"a marker as the key", `{"` + redacted("github_token") + `":"v","` + redacted("basic_auth") + `":1}`,
			`{"` + redacted("github_token") + `":"v","` + redacted("basic_auth") + `":1}`},
		{"an entropy run after a pin path", `{"pin/` + hex32 + `":1}`, `{"pin/` + redacted("high_entropy") + `":1}`},
		// A run of letters and digits glued to a marker is part of its
		// segment, so a key a match ended inside is read the same way
		// on a second pass.
		{"a webhook glued after a secret word", `{"passwordhttps://hooks.slack.com/services/T0/B0/XX":"v"}`,
			`{"password` + redacted("slack_webhook") + `":"v"}`},
		{"a webhook host glued after a secret word", `{"tokenhooks.slack.com/services/a":"v"}`,
			`{"token` + redacted("slack_webhook") + `":"v"}`},
		{"a secret word glued after a marker", `{"` + redacted("x") + `password":"v","a ` + redacted("x") + ` password":"w"}`,
			`{"` + redacted("x") + `password":"v","a ` + redacted("x") + ` password":` + s + `}`},
		// A marker may stand for a closing bracket (a value that took it),
		// so the brackets open before it count as closed after it.
		{"a marker that took a closing bracket", `{"[token=abc] pin 12":5,"[x [REDACTED:y] pin 12":6}`,
			`{"[token=` + redacted("secret") + ` pin 12":5,"[x ` + redacted("y") + ` pin 12":6}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertJSON(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
}

// TestJSONKeys checks that object keys are filtered with every stage of
// Text and the call's Options (ADR 0013 §6), and that a key is never
// replaced for being secret-named itself. Every masked key stays a JSON
// string: the output is valid JSON and decodes to as many keys (see
// assertJSON and assertKeys).
func TestJSONKeys(t *testing.T) {
	t.Parallel()
	s, cs := redacted("secret"), redacted("connection_string")
	tests := []struct {
		name string
		in   string
		want string
		o    secretfilter.Options
	}{
		{name: "a token as a key", in: `{"` + ghClassic + `":1}`, want: `{"` + redacted("github_token") + `":1}`},
		{name: "a random key", in: `{"` + b64URLSample + `":"v"}`, want: `{"` + redacted("high_entropy") + `":"v"}`},
		{name: "a bearer key", in: `{"Authorization: Bearer abc":1}`, want: `{"Authorization: Bearer ` + redacted("bearer") + `":1}`},
		{name: "a connection URL", in: `{"postgres://u:` + `pw@db/x":1}`, want: `{"postgres://u:` + cs + `@db/x":1}`},
		{name: "a key-value connection string", in: `{"Server=db;Password=p":1}`, want: `{"Server=db;Password=` + cs + `":1}`},
		{name: "a key=value secret", in: `{"password=hunter2":1}`, want: `{"password=` + s + `":1}`},
		{name: "a secret-named key stays", in: `{"password":"x"}`, want: `{"password":` + `"` + s + `"}`},
		{name: "a secret-named key over a masked number stays", in: `{"token":1}`, want: `{"token":"` + s + `"}`},
		{name: "the value of a masked key is filtered", in: `{"` + ghClassic + `":"password=x"}`,
			want: `{"` + redacted("github_token") + `":"password=` + s + `"}`},
		{name: "a 40-hex key in tool output stays", in: `{"` + sha1Empty + `":1}`,
			want: `{"` + sha1Empty + `":1}`, o: secretfilter.Options{ToolOutput: true}},
		{name: "a 40-hex key elsewhere is masked", in: `{"` + sha1Empty + `":1}`,
			want: `{"` + redacted("high_entropy") + `":1}`},
		{name: "no identifier exemption for keys", in: `{"guid":{"` + b64URLSample + `":1}}`,
			want: `{"guid":{"` + redacted("high_entropy") + `":1}}`,
			o:    secretfilter.Options{ToolOutput: true, Identifiers: []string{"guid"}}},

		// Masked keys that hold quotes, backslashes and control characters
		// stay valid JSON strings.
		{name: "quotes and a backslash", in: `{"password=\"a\\b\"":1}`, want: `{"password=\"` + s + `\"":1}`},
		{name: "a cookie line", in: `{"Cookie: a=b; sid=x\r\nHost: h":1}`, want: `{"Cookie: ` + s + `\r\nHost: h":1}`},
		{name: "a tab after a value", in: `{"token: a\tb":1}`, want: `{"token: ` + s + `\tb":1}`},
		{name: "two masked keys", in: `{"password=a":1,"password=b":2}`, want: `{"password=` + s + `":1,"password=` + s + `":2}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertJSON(t, tt.in, tt.want, tt.o)
			assertKeys(t, tt.in, tt.o)
		})
	}
}

// assertKeys checks that the output of JSON decodes to an object with as
// many keys as the input's top-level object, so every masked key is still a
// whole JSON string.
func assertKeys(t *testing.T, in string, o secretfilter.Options) {
	t.Helper()
	got, err := secretfilter.JSON([]byte(in), o)
	if err != nil {
		t.Fatalf("JSON(%q): %v", in, err)
	}
	if before, after := countKeys(t, []byte(in)), countKeys(t, got); after != before {
		t.Errorf("JSON(%q) = %q has %d top-level keys, want %d", in, got, after, before)
	}
}

// countKeys returns the number of keys of the top-level object of doc,
// duplicates included.
func countKeys(t *testing.T, doc []byte) int {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(doc)))
	if _, err := dec.Token(); err != nil {
		t.Fatalf("Token: %v", err)
	}
	keys := 0
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if _, ok := k.(string); !ok {
			t.Fatalf("key %v is not a string", k)
		}
		keys++
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("Decode: %v", err)
		}
	}
	return keys
}

// TestJSONStringsAsText checks that every other string is filtered as free
// text, with the same stages and options as Text (ADR 0012 §10). Decoded
// strings hold no JSON escapes, so Text sees "password=\"p;w\"" as
// password="p;w".
func TestJSONStringsAsText(t *testing.T) {
	t.Parallel()
	values := []string{
		"login failed for password=hunter2 from 10.0.0.1",
		"Authorization: Bearer abc.def-ghi",
		"Cookie: a=b; sid=x\r\nHost: h",
		`password="p;w" next`,
		"key " + awsKey + " end",
		"see https://u:pw@db.example/x",
		"Server=db;User Id=u;Password=p w;",
		jwtSample,
		sha1Empty,
		sha256Empty,
		b64URLSample,
		pemBegin + "\nRVhBTVBMRQ==\n" + pemEnd,
		"plain text with <html> & \"quotes\"",
	}
	for _, o := range []secretfilter.Options{{}, {ToolOutput: true}} {
		for _, v := range values {
			text, err := secretfilter.Text(v, o)
			if err != nil {
				t.Fatalf("Text(%q): %v", v, err)
			}
			in, want := mustMarshal(t, map[string]string{"msg": v}), mustMarshal(t, map[string]string{"msg": text})
			assertJSON(t, in, want, o)
		}
	}
	assertJSON(t, `{"log":"password=\"p;w\" next"}`,
		`{"log":"password=\"`+redacted("secret")+`\" next"}`, secretfilter.Options{})
	assertJSON(t, `{"h":"Cookie: a=b; sid=x\r\nHost: h"}`,
		`{"h":"Cookie: `+redacted("secret")+`\r\nHost: h"}`, secretfilter.Options{})
}

// TestJSONIdentifiers checks the identifier exemption of ADR 0012 §10: only
// with ToolOutput, matched case-sensitively as a suffix of whole segments of
// the dotted key path, arrays adding no segment; the value skips only the
// entropy rule.
func TestJSONIdentifiers(t *testing.T) {
	t.Parallel()
	const b = b64URLSample // high entropy, not hexadecimal
	h := redacted("high_entropy")
	ids := []string{"entity.guid", "traceId", "ids", "token", "guid"}
	tool := secretfilter.Options{ToolOutput: true, Identifiers: ids}
	tests := []struct {
		name string
		o    secretfilter.Options
		in   string
		want string
	}{
		{"array elements add no segment", tool,
			`{"results":[{"entity":{"guid":"` + b + `"}}]}`, `{"results":[{"entity":{"guid":"` + b + `"}}]}`},
		{"not without ToolOutput", secretfilter.Options{Identifiers: ids},
			`{"results":[{"entity":{"guid":"` + b + `"}}]}`, `{"results":[{"entity":{"guid":"` + h + `"}}]}`},
		{"not without Identifiers", secretfilter.Options{ToolOutput: true},
			`{"entity":{"guid":"` + b + `"}}`, `{"entity":{"guid":"` + h + `"}}`},
		{"a literal dotted key", tool, `{"entity.guid":"` + b + `"}`, `{"entity.guid":"` + b + `"}`},
		{"a literal dotted key deeper", tool, `{"x":{"entity.guid":"` + b + `"}}`, `{"x":{"entity.guid":"` + b + `"}}`},
		{"whole segments only", tool, `{"tokenguid":"` + b + `","entity":{"guid2":"` + b + `"}}`,
			`{"tokenguid":"` + h + `","entity":{"guid2":"` + h + `"}}`},
		{"case-sensitive", tool, `{"Entity":{"Guid":"` + b + `"}}`, `{"Entity":{"Guid":"` + h + `"}}`},
		{"a suffix of the path", tool, `{"a":{"b":{"traceId":"` + b + `"}}}`, `{"a":{"b":{"traceId":"` + b + `"}}}`},
		{"not a prefix of the path", tool, `{"traceId":{"x":"` + b + `"}}`, `{"traceId":{"x":"` + h + `"}}`},
		{"the path ends with the value", tool, `{"entity":{"guid":"` + b + `","name":"` + b + `"},"next":"` + b + `"}`,
			`{"entity":{"guid":"` + b + `","name":"` + h + `"},"next":"` + h + `"}`},
		{"arrays of identifiers", tool, `{"ids":["` + b + `","` + b + `"]}`, `{"ids":["` + b + `","` + b + `"]}`},
		{"known formats still apply", tool, `{"traceId":"` + awsKey + `"}`, `{"traceId":"` + redacted("aws_access_key") + `"}`},
		{"key=value still applies", tool, `{"traceId":"password=hunter2"}`, `{"traceId":"password=` + redacted("secret") + `"}`},
		{"connection strings still apply", tool, `{"traceId":"https://u:pw@h/"}`,
			`{"traceId":"https://u:` + redacted("connection_string") + `@h/"}`},
		{"secret-named keys still apply", tool, `{"token":"` + b + `"}`, `{"token":"[REDACTED:secret]"}`},
		{"keys are not exempt", tool, `{"guid":{"` + b + `":1}}`, `{"guid":{"` + h + `":1}}`},
		{"an empty identifier exempts nothing", secretfilter.Options{ToolOutput: true, Identifiers: []string{""}},
			`{"a":"` + b + `","":"` + b + `"}`, `{"a":"` + h + `","":"` + h + `"}`},
		{"a top-level string has no path", tool, `"` + b + `"`, `"` + h + `"`},
		// The path reads the key as filtered, as a second pass reads it: a
		// key whose identifier segment a first pass masked is no
		// identifier on either pass.
		{"a key masked before its identifier segment", secretfilter.Options{ToolOutput: true, Identifiers: []string{"a"}},
			`{"` + hex32 + `@ya29.a":"` + b + `"}`, `{"` + h + `@` + redacted("google_token") + `":"` + h + `"}`},
		{"a key masked before a whole identifier", tool, `{"` + hex32 + `.guid":"` + b + `"}`,
			`{"` + h + `.guid":"` + b + `"}`},
		{"commit SHAs in tool output", secretfilter.Options{ToolOutput: true},
			`{"sha":"` + sha1Empty + `","sum":"` + sha256Empty + `"}`, `{"sha":"` + sha1Empty + `","sum":"` + h + `"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertJSON(t, tt.in, tt.want, tt.o)
		})
	}
}

// TestJSONRefuses checks that invalid JSON, trailing data and input over
// MaxInput answer ErrInput with no output (ADR 0012 §10 and §12).
func TestJSONRefuses(t *testing.T) {
	t.Parallel()
	inputs := map[string]string{
		"empty":                "",
		"blanks":               "  \n",
		"unclosed object":      `{"password":"hunter2"`,
		"unclosed string":      `{"password":"hunter2`,
		"trailing comma":       `{"a":1,}`,
		"trailing array comma": `[1,]`,
		"missing comma":        `[1 2]`,
		"missing colon":        `{"a" 1}`,
		"non-string key":       `{1:2}`,
		"leading comma":        `[,1]`,
		"bad escape":           `["\x"]`,
		"bad literal":          `nul`,
		"bad number":           `[01]`,
		"single quotes":        `{'a':1}`,
		"extra close":          `{"a":1}}`,
		"lone close":           `]`,
		"two values":           `{} {}`,
		"two numbers":          `1 2`,
		"trailing garbage":     `{"a":"` + awsKey + `"} x`,
		"control in a string":  "[\"a\nb\"]",
		"unclosed nesting":     strings.Repeat("[", 1000),
		"nesting over 10,000":  strings.Repeat("[", 10001) + strings.Repeat("]", 10001),
		"over MaxInput":        `"` + strings.Repeat("a", secretfilter.MaxInput-1) + `"`,
	}
	for name, in := range inputs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := secretfilter.JSON([]byte(in), secretfilter.Options{})
			if !errors.Is(err, secretfilter.ErrInput) {
				t.Fatalf("JSON error = %v, want ErrInput", err)
			}
			if got != nil {
				t.Errorf("JSON returned %d bytes of output with the error, want none", len(got))
			}
			if strings.Contains(err.Error(), awsKey) {
				t.Errorf("error text %q quotes the input", err)
			}
		})
	}

	// Exactly MaxInput is accepted.
	atLimit := `"` + strings.Repeat("a", secretfilter.MaxInput-2) + `"`
	got, err := secretfilter.JSON([]byte(atLimit), secretfilter.Options{})
	if err != nil {
		t.Fatalf("JSON(4 MiB): %v", err)
	}
	if string(got) != atLimit {
		t.Errorf("JSON(4 MiB) changed the input")
	}
}

// assertJSON checks that JSON turns in into want, that the output is valid
// JSON, and that a second pass changes nothing.
func assertJSON(t *testing.T, in, want string, o secretfilter.Options) {
	t.Helper()
	got, err := secretfilter.JSON([]byte(in), o)
	if err != nil {
		t.Fatalf("JSON(%q): %v", in, err)
	}
	if string(got) != want {
		t.Errorf("JSON(%q)\n got %q\nwant %q", in, got, want)
		return
	}
	if !json.Valid(got) {
		t.Errorf("JSON(%q) = %q is not valid JSON", in, got)
	}
	again, err := secretfilter.JSON(got, o)
	if err != nil {
		t.Fatalf("JSON (again): %v", err)
	}
	if string(again) != string(got) {
		t.Errorf("second pass changed %q to %q", got, again)
	}
}

// mustMarshal encodes v without HTML escaping, as JSON writes it.
func mustMarshal(t *testing.T, v any) string {
	t.Helper()
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}
