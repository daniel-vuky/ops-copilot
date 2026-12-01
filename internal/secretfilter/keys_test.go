package secretfilter_test

import (
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// uEsc is the JSON \u escape of a double quote, built so that no tool
// rewrites it into the quote itself.
const uEsc = `\u` + "0022"

func TestTextSecretKeys(t *testing.T) {
	t.Parallel()
	s := redacted("secret")
	tests := []struct {
		name string
		in   string
		want string
	}{
		// The three forms of ADR 0012 §11.
		{"key=value", "password=hunter2", "password=" + s},
		{"key: value", "x-api-key: abc123 next", "x-api-key: " + s + " next"},
		{"json pair", `{"client_secret": "s3cr3t value", "id": 1}`, `{"client_secret": "` + s + `", "id": 1}`},
		{"single quoted pair", `{'token': 'abc'}`, `{'token': '` + s + `'}`},
		{"blanks around the separator", "DB_PASSWORD = hunter2 next", "DB_PASSWORD = " + s + " next"},
		{"command-line flag", "--password=hunter2", "--password=" + s},

		// Secret-named keys (ADR 0012 §11).
		{"AccountKey with a colon", "AccountKey: c2VjcmV0", "AccountKey: " + s},
		{"subscription-key in a query", "?subscription-key=abc123&x=1", "?subscription-key=" + s + "&x=1"},
		{"apiKey", "apiKey: k-123, user: bob", "apiKey: " + s + ", user: bob"},
		{"signing_key", "signing_key=abc", "signing_key=" + s},
		{"tokenId", "tokenId=42", "tokenId=" + s},
		{"incidentKey", "incidentKey: INC-1", "incidentKey: " + s},
		{"PRIMARY_KEY", "PRIMARY_KEY=abc", "PRIMARY_KEY=" + s},

		// Authorization and cookies.
		{"basic credentials stay basic_auth", "Authorization: Basic " + basicCred,
			"Authorization: Basic " + redacted("basic_auth")},
		{"basic value that is not credentials", "Authorization: Basic abcdef",
			"Authorization: Basic " + s},
		{"token scheme", "Authorization: Token abc123", "Authorization: Token " + s},
		{"no scheme", "authorization: opaque-value", "authorization: " + s},
		{"quoted bearer stays bearer", `"Authorization": "Bearer abc.def"`,
			`"Authorization": "Bearer ` + redacted("bearer") + `"`},
		{"quoted token scheme", `"Authorization": "Token abc123"`, `"Authorization": "Token ` + s + `"`},
		{"cookie", "Cookie: session=abc123; theme=dark", "Cookie: " + s},
		{"session cookie after another", "Cookie: theme=dark; session=abc123", "Cookie: " + s},
		{"set-cookie", "Set-Cookie: id=abc; Path=/", "Set-Cookie: " + s},

		// Where a value ends (ADR 0012 §11).
		{"unquoted ends at a comma", "token=abc,next", "token=" + s + ",next"},
		{"unquoted ends at an ampersand", "token=abc&x=1", "token=" + s + "&x=1"},
		{"unquoted ends at a quote", `"log":"token=abc"`, `"log":"token=` + s + `"`},
		{"unquoted ends at the end of the line", "token=abc\nnext", "token=" + s + "\nnext"},
		{"quoted keeps its spaces", `password="a b; c"`, `password="` + s + `"`},
		{"escaped quote inside a quoted value", `password: "a\"b" next`, `password: "` + s + `" next`},
		{"escaped json pair", `{\"password\":\"hunter2\",\"user\":\"bob\"}`,
			`{\"password\":\"` + s + `\",\"user\":\"bob\"}`},
		{"escaped quote inside an escaped value", `{\"password\":\"a\\\"b\",\"user\":\"bob\"}`,
			`{\"password\":\"` + s + `\",\"user\":\"bob\"}`},
		{"escaped backslash before the closing escaped quote", `{\"token\":\"ab\\\\\",\"n\":1}`,
			`{\"token\":\"` + s + `\",\"n\":1}`},
		{"bare quote ends an escaped value", `"{\"token\":\"abc"`, `"{\"token\":\"` + s + `"`},
		{"unclosed quote runs to the end", "secret=\"abc def\nnext=1", "secret=\"" + s},
		{"quoted value runs across lines", "secret: \"abc\ndef\" x", "secret: \"" + s + "\" x"},
		{"single quoted value runs across lines", "secret: 'abc\r\ndef' x", "secret: '" + s + "' x"},
		{"a value after an unclosed quote", "\"password\":\"a\npassword=\"hunter2\"\nx",
			"\"password\":\"" + s + "\"" + s + "\"\nx"},
		// The walk goes on inside a quoted value, so a value whose opening
		// quote was taken as the closing one is read too.
		{"a quote that closes one value and opens the next", `token="password="hunter2" next`,
			`token="` + s + `"` + s + `" next`},
		{"the same after a name of ADR 0013 §2", `pin='token='hunter2'x`, `pin='` + s + `'` + s + `'x`},
		{"a key on a later line of a quoted value", "secret: \"a\ntoken=b c\" d",
			"secret: \"" + s + "\" d"},
		{"quoted cookie runs across lines", "Cookie: \"a=b;\nsid=x\" y", "Cookie: \"" + s + "\" y"},
		{"unclosed quote runs to the end", "secret='abc def", "secret='" + s},
		{"unclosed escaped quote ends at the end of the line", "{\\\"token\\\":\\\"abc\\\nnext",
			"{\\\"token\\\":\\\"" + s + "\\\nnext"},
		{"text that only looks like a marker", "password=[REDACTED:Secret]", "password=" + s},

		// Keys found inside other text.
		{"after an escaped newline", `"log":"line\npassword=hunter2"`, `"log":"line\npassword=` + s + `"`},
		{"in a url query", "url=https://example.invalid/cb?token=abc123&x=1",
			"url=https://example.invalid/cb?token=" + s + "&x=1"},
		{"percent-encoded pair", "q=%22password%22%3A%22hunter2%22", "q=%22password%22%3A" + s},
		{"unicode-escaped quotes", uEsc + "password" + uEsc + ": " + uEsc + "x" + uEsc,
			uEsc + "password" + uEsc + ": " + s},
		{"a key inside a secret value is part of it", "password=a=token:b c", "password=" + s + " c"},
		{"other keys are not skipped", "user=bob secret=abc", "user=bob secret=" + s},

		// A secret key nested in the unquoted value of another.
		{"nested password", "credentials: {password: hunter2}", "credentials: " + s},
		{"nested token", "session: {token: abc123}", "session: " + s},
		{"nested quoted token", `auth: {token: "x"}`, `auth: ` + s},
		{"nested key after a blank", "cfg: x {password: hunter2}", "cfg: x {password: " + s},

		// '+' follows a scheme only in a URL query.
		{"plus outside a query is part of the value", "password=token+s3cr3tPart", "password=" + s},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertText(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
}

// TestTextNestedValuePastAClosingQuote covers ADR 0013 §5: a value nested in
// a quoted value that runs past that value's closing quote. When the
// enclosing value spans a line end, the nested value is itself quoted, or
// the closing quote is not followed by a blank, a line end, the end of the
// input or one of , ; & ) ] }, the replaced span runs on from its end to
// the next closing quote of the enclosing kind (or the end of the input),
// where a second pass ends the value. Otherwise (the enclosing value opens
// and closes on one line, the nested value is unquoted: a plain, cookie or
// bracket value, and its closing quote is followed by such a byte) the
// span is cut at the enclosing closing quote.
func TestTextNestedValuePastAClosingQuote(t *testing.T) {
	t.Parallel()
	s := redacted("secret")
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"a cookie on a later line", "password: \"abc\nCookie: a=\"b\"; sid=S3CRET", "password: \"" + s},
		{"a bracket value on a later line", "secret: \"\ntoken: {\"a\": \"S3CRET\"}", "secret: \"" + s},
		{"an array on a later line", "secret: \"abc\nsecret: [\"S3CRET\"]", "secret: \"" + s},
		{"an apostrophe in a cookie", "token='abc\ncookie: it's; sid=S3CRET", "token='" + s},
		{"scheme credentials in the other quote", "password: \"abc\nAuthorization: Token 'a\"S3CRET'", "password: \"" + s},
		{"a quoted value in the other quote", "password: \"abc\ntoken: 'x\"S3CRET'\n", "password: \"" + s},
		{"on one line", `password="a token="b secret='c" S3CRET' e`, `password="` + s + `"` + s},
		{"the nested value keeps its quote", `pin="password='a" b'`, `pin="` + s},
		{"after a connection string password", "Server=x;Password=\"abc\nCookie: a=\"b\"; sid=S3CRET",
			"Server=x;Password=\"" + redacted("connection_string") + s},
		{"after an azure key", "AccountKey=\"abc\nCookie: a=\"b\"; sid=S3CRET", "AccountKey=\"" + redacted("azure_key") + s},
		// The span stops at the next closing quote of the enclosing kind.
		{"up to the next quote", "password: \"abc\nCookie: a=\"b\"; sid=S3CRET\nx=\"y\" z",
			"password: \"" + s + "\"y\" z"},
		{"up to the next escaped quote", `{\"password\":\"a token='b\" S3CRET' c\"} d`,
			`{\"password\":\"` + s + `\"} d`},
		{"an escaped quote does not close a bare one", `password: "a token='b" S3CRET' c\" d" e`,
			`password: "` + s + `" e`},
		// On one line, an unquoted nested value runs on past a closing quote
		// that is not followed by a blank, a line end, the end of the text
		// or one of , ; & ) ] }: such a quote may open a string of the
		// nested value.
		{"a cookie value that quotes its value", `key="Cookie: a="b"; sid=S3CRET`, `key="` + s},
		{"a bracket value that holds a string", `pin="secret: ["S3CRET"]" x=1`, `pin="` + s + `" x=1`},
		{"an apostrophe in a word", "token='abc cookie: it's; sid=S3CRET", "token='" + s},
		{"an escaped value closed by a bare quote", `auth"=>\'] cookie: it's; sid=S3CRET`, `auth"=>\'` + s},
		// Otherwise, on one line, an unquoted nested value is cut at the
		// closing quote.
		{"a cookie value on one line", "auth_error=\"missing cookie: sid\" user=bob status=401\nnext line\nthird line",
			"auth_error=\"" + s + "\" user=bob status=401\nnext line\nthird line"},
		{"a bracket value on one line", "session=\"x key: [1, 2\" a=1\nline2", "session=\"" + s + "\" a=1\nline2"},
		{"a cookie value at the end of the text", `auth_error="missing cookie: sid"`, `auth_error="` + s + `"`},
		{"a cookie value in apostrophes", "token_note='set-cookie: a=b' ok=1\nline 2", "token_note='" + s + "' ok=1\nline 2"},
		{"a plain value before an escaped quote", `{\"password\":\"a token=b\"}`, `{\"password\":\"` + s + `\"}`},
		{"a cookie value before an escaped quote", `{\"Cookie\":\"theme=dark; session=abc123\",\"n\":1}`,
			`{\"Cookie\":\"` + s + `\",\"n\":1}`},
		{"a bracket value before an escaped quote", `{\"token\":\"a secret=[1, 2\"} b`, `{\"token\":\"` + s + `\"} b`},
		// A nested value that ends at the backslash of an escaped closing
		// quote is cut there, whatever follows the quote.
		{"an escaped line end after an escaped quote", "{\\\"password\\\":\\\"a token=b\\\"\\n}",
			"{\\\"password\\\":\\\"" + s + "\\\"\\n}"},
		{"a doubled quote after an escaped quote", `auth: \"user=a&password=b\"" tail`, `auth: \"` + s + `\"" tail`},
		{"a colon after an escaped quote", `{\"password\":\"a token=b\":x}`, `{\"password\":\"` + s + `\":x}`},
		{"a line end after an escaped quote", "{\\\"password\\\":\\\"a token=b\\\"\r\n}",
			"{\\\"password\\\":\\\"" + s + "\\\"\r\n}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertText(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
}

func TestTextSecretKeysLeaveOtherKeys(t *testing.T) {
	t.Parallel()
	tests := []string{
		"author: alice",
		"authors=bob,carol",
		"authored_at=2024-05-01",
		"Authored-By: alice",
		"monkey=banana",
		"keyboard: us",
		"key_name=orders",
		"keyId=k-1",
		"passwordless=true",
		"SharedAccessKeyName=RootManageSharedAccessKey",
		"the token expired",
		"password: ",
		`password=""`,
		"password=" + redacted("secret"),
		`"token": "` + redacted("jwt") + `"`,
	}
	for _, in := range tests {
		assertText(t, in, in, secretfilter.Options{})
	}
}

// TestTextSingleWordNames covers the single-word names of ADR 0013 §2, in
// free text.
func TestTextSingleWordNames(t *testing.T) {
	t.Parallel()
	s := redacted("secret")
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"DBPASSWORD", "DBPASSWORD=hunter2 next", "DBPASSWORD=" + s + " next"},
		{"x-licensekey", "x-licensekey: abc123", "x-licensekey: " + s},
		{"JSESSIONID", "JSESSIONID=abc123def", "JSESSIONID=" + s},
		{"PHPSESSID alone", "PHPSESSID=abc123def", "PHPSESSID=" + s},
		{"apikey in a query", "?apikey=abc123&x=1", "?apikey=" + s + "&x=1"},
		{"csrftoken", "csrftoken: abc", "csrftoken: " + s},
		{"clientsecret segment", "app.clientsecret=abc", "app.clientsecret=" + s},
		{"cookies is a cookie header", "cookies: a=b; c=d", "cookies: " + s},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertText(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
	for _, in := range []string{"monkey=banana", "hotkey=ctrl", "apikey_id=42", "sessid_count=3"} {
		assertText(t, in, in, secretfilter.Options{})
	}
}

// TestTextNewNames covers the names ADR 0013 §2 adds, in free text: plural
// and short names, and keys after a credential word.
func TestTextNewNames(t *testing.T) {
	t.Parallel()
	s := redacted("secret")
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"secrets", "secrets: abc next", "secrets: " + s + " next"},
		{"passwords", "passwords=abc", "passwords=" + s},
		{"passphrase", `GPG_PASSPHRASE="a b"`, `GPG_PASSPHRASE="` + s + `"`},
		{"tokens", "tokens=abc", "tokens=" + s},
		{"every value of a secret-named key", "max_tokens: 4096", "max_tokens: " + s},
		{"DB_PASS", "DB_PASS=hunter2 next", "DB_PASS=" + s + " next"},
		{"pin", "pin: 4821", "pin: " + s},
		{"otp", "otp=123456&x=1", "otp=" + s + "&x=1"},
		{"apikeys", "x-apikeys: k1", "x-apikeys: " + s},
		{"api_keys", "api_keys=k1,k2", "api_keys=" + s + ",k2"},
		{"ssh_keys", "ssh_keys: abc", "ssh_keys: " + s},
		{"signingKeys", `signingKeys="k"`, `signingKeys="` + s + `"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertText(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
	for _, in := range []string{
		"allKeys: a", "stringKeys=b", "bypass=1", "spin=2", "ping: 5", "otp_length=6",
		"pins=3", "keys: a", "passport=x",
	} {
		assertText(t, in, in, secretfilter.Options{})
	}
}

// TestTextKeyForms covers the key forms of ADR 0013 §5: '=>' separates a
// key from its value; a quoted key, a key with brackets (plain or
// percent-encoded) and a :name key are read whole and split as a JSON key
// is, empty and all-digit brackets dropped.
func TestTextKeyForms(t *testing.T) {
	t.Parallel()
	s := redacted("secret")
	tests := []struct {
		name string
		in   string
		want string
	}{
		// The examples of ADR 0013 §5.
		{"php pair", `'password' => 'x'`, `'password' => '` + s + `'`},
		{"ruby symbol", `:password=>"x"`, `:password=>"` + s + `"`},
		{"ruby symbol with blanks", `{:password => "x", :user => "u"}`, `{:password => "` + s + `", :user => "u"}`},
		{"bracket key", "[password] => x", "[password] => " + s},
		{"query bracket key", "user[password]=x&y=1", "user[password]=" + s + "&y=1"},
		{"empty brackets", "password[]=x", "password[]=" + s},
		{"php array", `$cfg['password'] = 'x';`, `$cfg['password'] = '` + s + `';`},
		{"environ", `os.environ["DB_PASS"] = "x"`, `os.environ["DB_PASS"] = "` + s + `"`},
		{"digit bracket", "passwords[0]=x", "passwords[0]=" + s},
		{"two brackets", "user[password][0]=x", "user[password][0]=" + s},
		{"form field", "form[plainPassword][first]=x", "form[plainPassword][first]=" + s},
		{"key with a digit bracket", "api_key[0]=x", "api_key[0]=" + s},
		{"percent-encoded brackets", "user%5Bpassword%5D=x&y=1", "user%5Bpassword%5D=" + s + "&y=1"},
		{"percent-encoded digit bracket", "?api_key%5B0%5D=x", "?api_key%5B0%5D=" + s},
		{"quoted key with a blank", `'DB Password' => 'x'`, `'DB Password' => '` + s + `'`},
		{"escaped quoted key", `{\"password hint\":\"x\"}`, `{\"password hint\":\"` + s + `\"}`},
		{"escaped single quoted key", `\'password hint\': \'x\'`, `\'password hint\': \'` + s + `\'`},
		{"json key with a blank", `{"password hint":"x","n":1}`, `{"password hint":"` + s + `","n":1}`},
		{"quoted key whose last word is keys", `'api keys': 'x'`, `'api keys': '` + s + `'`},
		{"quoted key with a slash", `"user/password": "x"`, `"user/password": "` + s + `"`},
		{"escaped quoted key with a bare quote", `\"password "x" hint\": \"v\"`, `\"password "x" hint\": \"` + s + `\"`},
		{"a bracket after one that does not read", "x][password]=v", "x][password]=" + s},

		// "=>" after a ';' is a separator, not "=" and a value '>'.
		{"arrow after a semicolon", "x=1; password => 'S3CRET'", "x=1; password => '" + s + "'"},
		{"arrow pwd after a semicolon", "user => 'u'; pwd => 'S3CRET'", "user => 'u'; pwd => '" + s + "'"},
		{"arrow in a connection string", "Server=h; Password => S3CRET", "Server=h; Password => " + s},

		// A bracketed key whose text holds a separator: the plain key form
		// reads the last run inside the brackets.
		{"separator in brackets", "user[db:password]=x", "user[db:password]=" + s},
		{"separator in a bracket alone", "[db:password] => x", "[db:password] => " + s},
		{"separator in a quoted bracket key", "$cfg['db:password'] = 'x'", "$cfg['db:password'] = '" + s + "'"},
		{"separator in a double quoted bracket key", `cfg["db:password"] = "x"`, `cfg["db:password"] = "` + s + `"`},
		{"separator in an escaped quoted bracket key", `os.environ[\"db:password\"]=v`, `os.environ[\"db:password\"]=` + s},
		{"blanks in a quoted bracket key", "$cfg[ 'db:password' ] = 'x'", "$cfg[ 'db:password' ] = '" + s + "'"},
		{"brackets in a quoted key", "'x[db:password]' => v", "'x[db:password]' => " + s},
		{"percent-encoded separator in brackets", "user%5Bdb%3Apassword%5D=x", "user%5Bdb%3Apassword%5D=" + s},
		{"nested brackets", "x[a[password]]=S3CRET", "x[a[password]]=" + s},
		{"nested brackets and a digit bracket", "x[a[password][0]]=S3CRET", "x[a[password][0]]=" + s},
		{"a digit bracket after a blank", "password [0] = x", "password [0] = " + s},
		{"a closing bracket alone", "password]=x", "password]=" + s},
		{"after a closing bracket", "a]password]=x", "a]password]=" + s},
		{"after an escaped closing bracket", "%5Dpassword]=x", "%5Dpassword]=" + s},
		{"a bracket opened on the line before", "a[\npassword]=x", "a[\npassword]=" + s},
		{"a separator in a quoted key reads its last run", "'auth:read' => x", "'auth:" + s + "' => x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertText(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
	for _, in := range []string{
		"items[0]=x", `'Api Key (old)': 'x'`, "x => y", "[INFO] => ok", `"API key #2": "x"`,
		`'[REDACTED:github_token]': 'v'`, "a]=b", `"unclosed: "x"`, "key[name]=x",
		// A quoted key ends on its line.
		"hint\npassword hint\": x", `password hint": x`,
		// A marker's ']' is no bracket.
		"[REDACTED:secret]=x9", "password[REDACTED:secret]=x", "x[0][REDACTED:secret]=y",
	} {
		assertText(t, in, in, secretfilter.Options{})
	}
}

// TestTextCookieHeaders covers ADR 0013 §3: an unquoted cookie value runs
// to '\r', '\n', a backslash or the end of the input.
func TestTextCookieHeaders(t *testing.T) {
	t.Parallel()
	s := redacted("secret")
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"nothing after Cookie: survives", "Cookie: theme=dark; JSESSIONID=abc123def", "Cookie: " + s},
		{"one-line json log", `{"msg":"Cookie: a=b; sid=x\r\nHost: h","status":200}`,
			`{"msg":"Cookie: ` + s + `\r\nHost: h","status":200}`},
		{"set_cookie with commas and blanks", "set_cookie=a=b, c=d e", "set_cookie=" + s},
		{"setCookie ends at a newline", "setCookie: a=b; c=d\nnext=1", "setCookie: " + s + "\nnext=1"},
		{"dotted key ends at a carriage return", "request.headers.cookie: a=b; c=d\r\nx: 1",
			"request.headers.cookie: " + s + "\r\nx: 1"},
		{"ends at an escaped quote", `{\"Cookie\": a=b; c=d\", \"n\": 1}`,
			`{\"Cookie\": ` + s + `\", \"n\": 1}`},
		{"quoted", `"Cookie": "a=b; sid=x", "n": 1`, `"Cookie": "` + s + `", "n": 1`},
		{"escaped quoted", `{\"cookie\":\"a=b; sid=x\",\"n\":1}`, `{\"cookie\":\"` + s + `\",\"n\":1}`},
		{"runs across a replaced token", "Cookie: a=b; auth=" + jwtSample + "; sid=x",
			"Cookie: " + s + redacted("jwt") + s},
		{"only a replaced token", "Cookie: " + jwtSample, "Cookie: " + redacted("jwt")},
		{"a value that is a scheme keeps it", "Cookie: Token abc; sid=x", "Cookie: Token " + s},
		{"only the last segment counts", "CookieName=sid; x", "CookieName=" + s + "; x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertText(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
	for _, in := range []string{"Cookie: ", `Cookie: \n`} {
		assertText(t, in, in, secretfilter.Options{})
	}
}

// TestTextEscapedBlanks checks that the escaped blanks of JSON text (\t,
// \u0009, \u0020) after a key separator are skipped like real blanks, so
// the value starts after them.
func TestTextEscapedBlanks(t *testing.T) {
	t.Parallel()
	s := redacted("secret")
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"cookie after an escaped tab", `{"headers":"Cookie:\tsid=abc123"}`, `{"headers":"Cookie:\t` + s},
		{"cookie after a unicode tab", `Cookie:\u0009sid=abc123`, `Cookie:\u0009` + s},
		{"cookie after a unicode space", `{"msg":"Cookie:\u0020sid=abc123"}`, `{"msg":"Cookie:\u0020` + s},
		{"cookie after a blank and an escaped tab", `Cookie: \tsid=abc123`, `Cookie: \t` + s},
		{"cookie line in json text", `{"h":"Cookie: \tsid=abc123\r\nHost: h"}`,
			`{"h":"Cookie: \t` + s + `\r\nHost: h"}`},
		{"password after an escaped tab", `"log":"password:\thunter2"`, `"log":"password:\t` + s + `"`},
		{"escaped quoted value after a unicode space", `password:\u0020\"hunter 2\"`,
			`password:\u0020\"` + s + `\"`},
		{"other escapes are the value", `password=\u0041bc`, `password=` + s},
		{"an escaped backslash before t is the value", `password:\\thunter2`, `password:` + s},
		{"a truncated unicode escape is the value", `password:\u002 1`, `password:` + s + ` 1`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertText(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
	for _, in := range []string{`password:\t`, `password:\t\u0020 `, `password: \`} {
		assertText(t, in, in, secretfilter.Options{})
	}
}

// TestTextAuthSchemes covers ADR 0013 §4.
func TestTextAuthSchemes(t *testing.T) {
	t.Parallel()
	s := redacted("secret")
	tests := []struct {
		name string
		in   string
		want string
	}{
		// A scheme with no credentials is itself the value.
		{"password=Basic", "password=Basic", "password=" + s},
		{"secret: token", "secret: token", "secret: " + s},
		{"pwd=Negotiate", "pwd=Negotiate", "pwd=" + s},
		{"scheme before a comma", "pwd=Negotiate, next", "pwd=" + s + ", next"},
		{"scheme at the end", "Authorization: Basic", "Authorization: " + s},
		{"scheme and blanks at the end", "Authorization: Bearer ", "Authorization: " + s + " "},
		{"scheme at the end of the line", "Authorization: Token \nnext", "Authorization: " + s + " \nnext"},
		{"quoted scheme alone", `"Authorization": "Token"`, `"Authorization": "` + s + `"`},
		{"scheme before an empty quoted value", `Authorization: Token ""`, `Authorization: ` + s + ` ""`},

		// After an unquoted scheme: the next value after blanks, quoted or not.
		{"double quoted credentials", `Authorization: Basic "abc"`, `Authorization: Basic "` + s + `"`},
		{"single quoted credentials", `Authorization: Token 'a b' x`, `Authorization: Token '` + s + `' x`},
		{"quoted credentials run across lines", "Authorization: Token \"a\nb\" x",
			"Authorization: Token \"" + s + "\" x"},
		{"escaped quoted credentials", `{\"h\":\"Authorization: Token \"abc\"}`,
			`{\"h\":\"Authorization: Token \"` + s + `\"}`},
		{"unquoted credentials", "pwd=Negotiate next", "pwd=Negotiate " + s},
		{"bracketed credentials", "Authorization: Token { a b } c", "Authorization: Token " + s + " c"},

		// Inside a quoted value: the rest of that value.
		{"quoted digest", `"Authorization": "Digest username=\"bob\", response=\"x\""`,
			`"Authorization": "Digest ` + s + `"`},

		// A scheme followed only by a marker stays.
		{"bearer after a quoted scheme", `"Authorization": "Bearer abc.def"`,
			`"Authorization": "Bearer ` + redacted("bearer") + `"`},
		{"bearer in a query", "?auth=Bearer+abc&x=1", "?auth=Bearer+" + redacted("bearer") + "&x=1"},

		// '+' follows a scheme only when the key follows '?' or '&'.
		{"plus in a query", "?auth=Token+abc&x=1", "?auth=Token+" + s + "&x=1"},
		{"plus after &", "&token=token+abc", "&token=token+" + s},
		{"plus outside a query", "password:Bearer+abc", "password:" + s + redacted("bearer")},
		{"plus in a connection string", "x;password=Bearer+abc;",
			"x;password=" + redacted("connection_string") + redacted("bearer") + ";"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertText(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
}

// TestTextBracketValues covers ADR 0013 §5: an unquoted value that starts
// with '{' or '[' (other than a marker) runs to the bracket that matches the
// first one on the same line, or to the end of the line.
func TestTextBracketValues(t *testing.T) {
	t.Parallel()
	s := redacted("secret")
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"braces with blanks", "password: { hunter2 } next", "password: " + s + " next"},
		{"json object", `password: {"value":"hunter2"}, id: 1`, "password: " + s + ", id: 1"},
		{"json array", `secret: ["a b"]`, "secret: " + s},
		{"closing brace in a string", `password: { "a}": x }`, "password: " + s},
		{"closing brace in an escaped string", `password: {\"a}\": x}`, "password: " + s},
		{"escaped string with a brace value", `password: {\"a\": \"}\"} rest`, "password: " + s + " rest"},
		{"single quoted string", `password: { 'a]' : [x, "}"] } next`, "password: " + s + " next"},
		{"nested secret key", "credentials: { user: bob, password: x }", "credentials: " + s},
		{"json pair", `{"password": {"a": 1}, "id": 2}`, `{"password": ` + s + `, "id": 2}`},
		{"no match runs to the end of the line", "password: { a, b\nnext=1", "password: " + s + "\nnext=1"},
		{"a closing bracket of the other kind does not count", "token: [ a } b ] c", "token: " + s + " c"},
		{"unclosed string runs to the end of the line", `password: { "a } b` + "\nx", "password: " + s + "\nx"},
		{"a bracket inside an earlier value's string", `token: { "a": "password: { x } y" } z`, "token: " + s},
		{"two lines", "password: { a }\nsecret: [ b ] c", "password: " + s + "\nsecret: " + s + " c"},
		{"spans a replaced token", "credentials: { token: " + jwtSample + ", user: bob }",
			"credentials: " + s + redacted("jwt") + s},
		{"brace followed by text", "password: {a b}", "password: " + s},
		{"array of an object", `password: [{"value":"hunter2"}], x`, "password: " + s + ", x"},
		{"double braces", "password: {{ hunter2 }} tail", "password: " + s + " tail"},
		{"secret key in an array of objects", `credentials: [{"user":"bob","password":"x"}]`, "credentials: " + s},
		{"array of an unquoted object", "password: [{a: 1}] tail", "password: " + s + " tail"},
		{"array with blanks", "password: [a, b] tail", "password: " + s + " tail"},
		{"inner closer of the other kind", "password: [{a: 1] tail", "password: " + s},
		{"string with the first closer", `password: [{ "a]": 1 }] tail`, "password: " + s + " tail"},
		{"escaped string with the first closer", `password: [{\"a]\": 1}] tail`, "password: " + s + " tail"},
		{"unclosed runs to the end of the line", "password: [{a: 1}\nnext=1", "password: " + s + "\nnext=1"},
		{"text after the matching bracket", "password: [a]b c", "password: " + s + " c"},
		{"bracketed scheme credentials", "Authorization: Token [a b] c", "Authorization: Token " + s + " c"},
		{"then on to the end of an unquoted value", "password=[k2]9xZ&n=1", "password=" + s + "&n=1"},
		{"a value that starts with a marker is unquoted", "password=" + redacted("jwt") + "{a b}",
			"password=" + s + " b}"},
		{"a cookie value follows the cookie rule", `Cookie: {a b} c; d=e\r\nx: 1`, `Cookie: ` + s + `\r\nx: 1`},
		{"a cookie value that starts with a bracket", "Cookie: [a] b; c=d", "Cookie: " + s},
		{"odbc braces are not bracket values", "Server=db;Pwd={a]b};",
			"Server=db;Pwd={" + redacted("connection_string") + "};"},
		{"marker then text in braces", "password={" + redacted("secret") + " hunter2} x", "password=" + s + " x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertText(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
}

// TestTextAlreadyRedacted covers ADR 0013 §5: a marker, or a run of adjacent
// markers, gives no value, so a second pass over any output changes nothing.
func TestTextAlreadyRedacted(t *testing.T) {
	t.Parallel()
	same := []string{
		"password: " + redacted("secret") + redacted("bearer"),
		"token=" + redacted("secret") + redacted("bearer") + " x",
		`"token": "` + redacted("jwt") + redacted("secret") + `"`,
		"Server=db;Pwd={" + redacted("connection_string") + "};",
		"Server=db;Pwd={" + redacted("connection_string") + "\nx",
		"Server=db;Password=" + redacted("secret") + redacted("bearer") + ";",
		"password: [" + redacted("jwt") + "]",
		"password: {" + redacted("jwt") + "} next",
		"password: [" + redacted("jwt") + redacted("secret") + "]]",
		"password: {" + redacted("jwt") + "]",
		"postgres://u:" + redacted("aws_access_key") + "@db/x",
		"Cookie: " + redacted("secret") + redacted("jwt") + redacted("secret"),
		"Authorization: Bearer " + redacted("bearer") + redacted("secret"),
	}
	for _, in := range same {
		assertText(t, in, in, secretfilter.Options{})
	}
	s := redacted("secret")
	tests := []struct{ in, want string }{
		// A nested value ends with the cookie value around it.
		{`Cookie: a=b; token=xyz\r\nHost: h`, `Cookie: ` + s + `\r\nHost: h`},
		// A span that a second pass would read on from runs on.
		{`Cookie: Token=\b c`, "Cookie: " + s},
		{`password=cookie=a b\c d`, "password=" + s + " d"},
		{"password: { a }x y", "password: " + s + " y"},
		// Closing brackets after a bracket value stay.
		{"cfg: {password: { a b }}", "cfg: {password: " + s + "}"},
		{"cfg: [{password: [ a ]}], x", "cfg: [{password: " + s + "}], x"},
		{"password=" + redacted("secret") + "x", "password=" + s},
		{"password: [[" + redacted("jwt") + "]] next", "password: " + s + " next"},
		{"password={{" + redacted("jwt") + "}}", "password=" + s},
		{"password=" + redacted("jwt") + "}x", "password=" + s},
		{"password=[" + redacted("jwt") + "]x", "password=" + s},
		{"password={" + redacted("secret") + "x", "password=" + s},
		{"password=[" + redacted("secret") + "x]", "password=" + s},
		{"token=\"a " + ghClassic + " b\"", "token=\"" + s + redacted("github_token") + s + "\""},
		{"Server=db;Password=\"a " + ghClassic + " b\";",
			"Server=db;Password=\"" + redacted("connection_string") + redacted("github_token") +
				redacted("connection_string") + "\";"},
		{"postgres://u:p." + jwtSample + "@db/x",
			"postgres://u:" + redacted("connection_string") + redacted("jwt") + "@db/x"},
	}
	for _, tt := range tests {
		assertText(t, tt.in, tt.want, secretfilter.Options{})
	}
}

// assertText checks that Text(in, o) is want, and that a second pass leaves
// it unchanged.
func assertText(t *testing.T, in, want string, o secretfilter.Options) {
	t.Helper()
	got, err := secretfilter.Text(in, o)
	if err != nil {
		t.Fatalf("Text(%q): %v", in, err)
	}
	if got != want {
		t.Errorf("Text(%q)\n got %q\nwant %q", in, got, want)
		return
	}
	again, err := secretfilter.Text(got, o)
	if err != nil {
		t.Fatalf("Text (again): %v", err)
	}
	if again != got {
		t.Errorf("second pass changed %q to %q", got, again)
	}
}
