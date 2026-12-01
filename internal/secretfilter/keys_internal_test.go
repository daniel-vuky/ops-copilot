package secretfilter

import (
	"slices"
	"testing"
)

// TestSecretName pins the key-name rule of ADR 0012 §11, which the JSON
// filter shares.
func TestSecretName(t *testing.T) {
	t.Parallel()
	secret := []string{
		"password", "PASSWORD", "db_password", "DbPassword", "passwd", "pwd",
		"secret", "client_secret", "clientSecret", "token", "accessToken",
		"access-token", "tokenId", "credential", "GOOGLE_APPLICATION_CREDENTIALS",
		"Authorization", "Proxy-Authorization", "auth", "auth_header", "OAuth",
		"Cookie", "Set-Cookie", "session", "sessionId", "apiKey", "x-api-key",
		"APIKey", "XApiKey", "subscription-key", "AccountKey", "signing_key",
		"incidentKey", "key", "PRIMARY_KEY", "my.secret.value", "v2Token",
		// The single-word names of ADR 0013 §2.
		"cookies", "Cookies", "apitoken", "AUTHTOKEN", "accesstoken", "refreshtoken",
		"idtoken", "bearertoken", "csrftoken", "sessiontoken", "sessionid",
		"JSESSIONID", "PHPSESSID", "clientsecret", "appsecret", "webhooksecret",
		"DBPASSWORD", "adminpassword", "x_dbpassword_file",
		"apikey", "x-licensekey", "accesskey", "secretkey", "privatekey",
		"accountkey", "subscriptionkey", "licensekey", "signingkey",
		"encryptionkey", "MASTERKEY", "app.apikey",
		// ADR 0013 §2 as amended: plural and short names, and keys after
		// a credential word.
		"secrets", "DB_SECRETS", "passwords", "passphrase", "GPG_PASSPHRASE",
		"tokens", "max_tokens", "pass", "DB_PASS", "pin", "user_pin", "otp",
		"mfaOtp", "apikeys", "x-apikeys", "api_keys", "apiKeys", "ssh_keys",
		"SIGNING_KEYS", "accessKeys", "secret-keys", "privateKeys",
		"encryption.keys", "license_keys", "subscriptionKeys", "account_keys",
		"master_keys",
	}
	for _, k := range secret {
		if !secretName(k) {
			t.Errorf("secretName(%q) = false, want true", k)
		}
	}
	plain := []string{
		"", "_", "author", "authors", "authored", "authored_at", "Authored-By",
		"authorName", "oauth", "oauth_state", "keyId", "key_name",
		"keyboard", "monkey", "passwordless", "tokenizer", "secretary",
		"sessions", "SharedAccessKeyName",
		// ADR 0013 §2: fixed lists, and the key words count last only.
		"hotkey", "apikey_id", "licensekey.path", "mytoken", "clientsecrets",
		"sessid", "phpsessid2",
		// The new names count only where ADR 0013 §2 puts them.
		"bypass", "spin", "pins", "pinned", "passport", "pass_through",
		"otp_length", "keys", "allKeys", "stringKeys", "sort_keys", "keyset",
		"api_keys_count", "mysecrets", "tokens2",
	}
	for _, k := range plain {
		if secretName(k) {
			t.Errorf("secretName(%q) = true, want false", k)
		}
	}
}

// TestWholeKeyName pins the name rule for a key read whole: a JSON object
// key, and a quoted or bracketed key in free text (ADR 0013 §2 and §5).
// Any byte that is not an ASCII letter or digit splits segments, empty and
// all-digit brackets (plain or percent-encoded) are dropped, and a marker
// is one segment that names nothing, so a key an earlier stage masked
// ([REDACTED:github_token]) is not secret-named by the marker's kind.
func TestWholeKeyName(t *testing.T) {
	t.Parallel()
	secret := []string{
		"password", "DB Password", "Api Key", "client secret", "user/password",
		"[password]", "user[password]", "password[]", "passwords[0]",
		"user[password][0]", "form[plainPassword][first]", "api_key[0]",
		"$cfg['password']", `os.environ["DB_PASS"]`, "user%5Bpassword%5D",
		"api_key%5B0%5D", "api_key%5b%5d", "auth:read", "x:pin", "password hint",
		"user%5Fpassword", "ssh keys", "x-api-key", "apiKey", "DBPASSWORD",
		"[REDACTED:jwt] password", "a(token)", "%5Bpassword", "[REDACTED:secret",
		"password [REDACTED:x]", "password-[REDACTED:x]-token", "a [REDACTED:x] password",
	}
	for _, k := range secret {
		if !wholeKeyName(k).secret {
			t.Errorf("wholeKeyName(%q) is not secret-named, want it to be", k)
		}
	}
	plain := []string{
		"", "Api Key (old)", "API key #2", "items[0]", "keyboard layout",
		"all keys", "author name", "monkey", "apikey_id",
		"[REDACTED:github_token]", "[REDACTED:basic_auth]", "[REDACTED:aws_access_key]",
		"x[REDACTED:secret]", "pin/[REDACTED:high_entropy]", "key[name]", "50%",
		// A run of letters and digits glued to a marker is part of it.
		"password[REDACTED:x]", "token[REDACTED:slack_webhook]", "[REDACTED:x]password",
		"userPassword[REDACTED:x]", "[REDACTED:x]token[REDACTED:y]", "pin[REDACTED:x]9",
	}
	for _, k := range plain {
		if wholeKeyName(k).secret {
			t.Errorf("wholeKeyName(%q) is secret-named, want not", k)
		}
	}
	if c := wholeKeyName("Set Cookie"); !c.secret || !c.cookie {
		t.Errorf("wholeKeyName(Set Cookie) = %+v, want a secret cookie header", c)
	}
}

// TestNumberName pins which keys mask a number in JSON (ADR 0013 §6): the
// last segment is a password, secret, token, key, pin or otp word, a name of
// the last-segment lists of ADR 0013 §2, or a single-word name of its first
// list other than cookies, tokens, sessionid, jsessionid and phpsessid.
func TestNumberName(t *testing.T) {
	t.Parallel()
	number := []string{
		"password", "passwd", "pwd", "pass", "passphrase", "secret", "token",
		"key", "pin", "otp", "DB_PASS", "dbpassword", "clientsecret", "apikey",
		"api_keys", "primary_key", "sortKey", "user pin", "passwords", "secrets",
		"apitoken", "adminpassword", "webhooksecret", "masterkey", "user[pin]",
		"api_key[0]",
	}
	for _, k := range number {
		if c := wholeKeyName(k); !c.secret || !c.number {
			t.Errorf("wholeKeyName(%q) = %+v, want a secret name over numbers", k, c)
		}
	}
	keep := []string{
		"token_ttl", "max_tokens", "session_id", "sessionid", "jsessionid",
		"phpsessid", "cookies", "cookie", "tokens", "auth", "credentials",
		"authorization", "session", "allKeys", "id", "secretCount", "pin_length",
	}
	for _, k := range keep {
		if wholeKeyName(k).number {
			t.Errorf("wholeKeyName(%q) masks numbers, want not", k)
		}
	}
}

// TestKeyNameCookie pins which keys name a cookie header (ADR 0013 §3):
// the last segment is cookie or cookies.
func TestKeyNameCookie(t *testing.T) {
	t.Parallel()
	cookie := []string{"Cookie", "Set-Cookie", "set_cookie", "setCookie", "request.headers.cookie", "cookies", "COOKIE"}
	for _, k := range cookie {
		if c := keyName(k); !c.secret || !c.cookie {
			t.Errorf("keyName(%q) = %+v; want a secret cookie header", k, c)
		}
	}
	for _, k := range []string{"CookieName", "cookie_id", "session", "monkey", ""} {
		if keyName(k).cookie {
			t.Errorf("keyName(%q) names a cookie header, want not", k)
		}
	}
}

func TestRedactedValue(t *testing.T) {
	t.Parallel()
	m := "[REDACTED:connection_string]"
	tests := map[string]bool{
		"":                                    false,
		m:                                     true,
		m + m:                                 true,
		"[REDACTED:secret][REDACTED:bearer]":  true,
		"[REDACTED:secret] [REDACTED:bearer]": false,
		"[REDACTED:]":                         false,
		"[REDACTED:secret":                    false,
		"[REDACTED:Secret]":                   false,
		"[REDACTED:a_b][REDACTED:]":           false,
		"{" + m + "}":                         true,
		"{" + m:                               true,
		"[" + m + "]":                         true,
		"[" + m:                               true,
		m + "}]}":                             true,
		"{" + m + m + "]":                     true,
		"{{" + m:                              false,
		m + "}x":                              false,
		m + " ":                               false,
		"{":                                   false,
		"x" + m:                               false,
		"{x" + m + "}":                        false,
		"(" + m + ")":                         false,
	}
	for in, want := range tests {
		if got := redactedValue(in); got != want {
			t.Errorf("redactedValue(%q) = %v, want %v", in, got, want)
		}
	}
}

// TestBracketEnds checks the one stack pass of ADR 0013 §5 over a line.
func TestBracketEnds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		s    string
		at   int // a bracket of s
		want int
	}{
		{"matched", "{ a } b", 0, 5},
		{"nested", "[ {a} [b] ] c", 0, 11},
		{"inner", "[ {a} [b] ] c", 2, 5},
		{"unmatched runs to the line end", "{ a\nb }", 0, 3},
		{"other kind ignored", "{ ] }", 0, 5},
		{"string", `{ "}" }`, 0, 7},
		{"single quoted string with an escape", `{ '\'}' }`, 0, 9},
		{"escaped string", `{\"}\"}`, 0, 7},
		{"escaped string ended by a bare quote", `{\"a" } "}`, 0, 10},
		{"quotes outside brackets do not count", `" { } "`, 2, 5},
		{"a backslash at the line end", "{ \\", 0, 3},
	}
	for _, tt := range tests {
		r := newValueReader(tt.s)
		if got := r.bracketEnd(tt.at); got != tt.want {
			t.Errorf("%s: bracketEnd(%q, %d) = %d, want %d", tt.name, tt.s, tt.at, got, tt.want)
		}
	}
	// One pass serves every bracket of the line; a bracket on the next line,
	// or before the pass, starts a new one.
	// A bracket the pass saw inside a string runs to the end of the line.
	seq := []struct {
		s     string
		at    []int
		wants []int
	}{
		{"{ [ } ]\n[ x ]", []int{0, 2, 8, 0}, []int{7, 7, 13, 7}},
		{`{ "{ }" } x`, []int{0, 3}, []int{9, 11}},
	}
	for _, q := range seq {
		r := newValueReader(q.s)
		for i, at := range q.at {
			if got := r.bracketEnd(at); got != q.wants[i] {
				t.Errorf("bracketEnd(%q, %d) = %d, want %d", q.s, at, got, q.wants[i])
			}
		}
	}
}

func TestIsStdBase64(t *testing.T) {
	t.Parallel()
	tests := map[string]bool{
		"abc/def+0":   true,
		"abc/def==":   true,
		"abc/def===":  false,
		"==":          false,
		"abc/de-f":    false,
		"abc/de_f":    false,
		"abc/de~f":    false,
		"/leading/ok": true,
	}
	for in, want := range tests {
		if got := isStdBase64(in); got != want {
			t.Errorf("isStdBase64(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestMarkerLen(t *testing.T) {
	t.Parallel()
	tests := map[string]int{
		"[REDACTED:secret]":        17,
		"[REDACTED:high_entropy]":  23,
		"[REDACTED:secret]x":       17,
		"[REDACTED:a][REDACTED:b]": 12,
		"[REDACTED:]":              0,
		"[REDACTED:Secret]":        0,
		"[REDACTED:x1]":            0,
		"[REDACTED:secret":         0,
		"x[REDACTED:secret]":       0,
		"":                         0,
	}
	for in, want := range tests {
		if got := markerLen(in); got != want {
			t.Errorf("markerLen(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestMergeSpans(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		a, b []span
		want []span
	}{
		{"both empty", nil, nil, nil},
		{"a only", []span{{1, 2}}, nil, []span{{1, 2}}},
		{"b only", nil, []span{{1, 2}}, []span{{1, 2}}},
		{"interleaved", []span{{0, 1}, {4, 5}}, []span{{2, 3}, {6, 7}},
			[]span{{0, 1}, {2, 3}, {4, 5}, {6, 7}}},
		{"b inside a", []span{{0, 10}}, []span{{2, 3}}, []span{{0, 10}}},
		{"overlapping", []span{{0, 5}}, []span{{3, 8}}, []span{{0, 8}}},
		{"touching stays apart", []span{{0, 2}}, []span{{2, 4}}, []span{{0, 2}, {2, 4}}},
		{"same start", []span{{1, 3}}, []span{{1, 5}}, []span{{1, 5}}},
	}
	for _, tt := range tests {
		if got := mergeSpans(tt.a, tt.b); !slices.Equal(got, tt.want) {
			t.Errorf("%s: mergeSpans = %v, want %v", tt.name, got, tt.want)
		}
	}
}
