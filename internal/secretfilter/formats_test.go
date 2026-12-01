package secretfilter_test

import (
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// The fixtures below are synthetic, documentation-style values. Each token
// prefix is split across two literals so that secret scanners reading this
// source do not take a fixture for a real credential.
const (
	pemBegin  = "-----BEGIN " + "RSA PRIVATE KEY-----"
	pemEnd    = "-----END " + "RSA PRIVATE KEY-----"
	sshBegin  = "-----BEGIN " + "OPENSSH PRIVATE KEY-----"
	pkcs8     = "-----BEGIN " + "PRIVATE KEY-----"
	pkcs8End  = "-----END " + "PRIVATE KEY-----"
	pgpBegin  = "-----BEGIN " + "PGP PRIVATE KEY BLOCK-----"
	pgpEnd    = "-----END " + "PGP PRIVATE KEY BLOCK-----"
	jwtSample = "ey" + "JhbGciOiJub25lIn0.eyJzdWIiOiJleGFtcGxlIn0.ZXhhbXBsZQ"
	awsKey    = "AK" + "IAIOSFODNN7EXAMPLE"
	awsTemp   = "AS" + "IAIOSFODNN7EXAMPLE"
	ghClassic = "gh" + "p_EXAMPLE0123456789abcdefEXAMPLE012345"
	ghServer  = "gh" + "s_EXAMPLE0123456789abcdefEXAMPLE012345"
	ghOAuth   = "gh" + "o_EXAMPLE0123456789abcdefEXAMPLE012345"
	ghUser    = "gh" + "u_EXAMPLE0123456789abcdefEXAMPLE012345"
	ghRefresh = "gh" + "r_EXAMPLE0123456789abcdefEXAMPLE012345"
	ghFine    = "github" + "_pat_11EXAMPLE0000000000_EXAMPLEexampleEXAMPLEexample0123456789"
	glPAT     = "gl" + "pat-EXAMPLE0123456789abc"
	glDeploy  = "gl" + "dt-EXAMPLE0123456789abc"
	glRunner  = "gl" + "rt-EXAMPLE0123456789abc"
	glTrigger = "gl" + "ptt-EXAMPLE0123456789abc"
	glJob     = "gl" + "cbt-EXAMPLE0123456789abc"
	glRegistr = "GR13" + "48941EXAMPLE0123456789abc"
	azSecret  = "abc8" + "Q~EXAMPLEexample0123456789EXAMPLE_ab"
	slackBot  = "xo" + "xb-000000000000-000000000000-EXAMPLEexample"
	slackUser = "xo" + "xp-000000000000-000000000000-EXAMPLEexample"
	slackApp  = "xa" + "pp-1-A00000000-0000000000-EXAMPLE"
	slackXoxa = "xo" + "xa-000000000000-EXAMPLEexample"
	slackXoxr = "xo" + "xr-000000000000-EXAMPLEexample"
	slackXoxs = "xo" + "xs-000000000000-EXAMPLEexample"
	slackHook = "https://hooks.sl" + "ack.com/services/T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX"
	nrUser    = "NR" + "AK-EXAMPLE00000000000000000000"
	nrInsert  = "NR" + "II-EXAMPLE000000000000000000000000"
	nrIngest  = "0123456789abcdef0123456789abcdef0123" + "NR" + "AL"
	basicCred = "dXNlcjpwYXNz" //nolint:gosec // G101: synthetic fixture, base64 of "user:pass"
)

var (
	googleKey   = "AI" + "zaSyEXAMPLE" + strings.Repeat("0", 26)
	googleToken = "ya" + "29.a0EXAMPLE_token-value"
)

func redacted(kind string) string { return "[REDACTED:" + kind + "]" }

func TestTextKnownFormats(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		// private_key
		{"pem block", "key:\n" + pemBegin + "\nRVhBTVBMRQ==\n" + pemEnd + "\nafter",
			"key:\n" + redacted("private_key") + "\nafter"},
		{"pkcs8 block", pkcs8 + "\nRVhBTVBMRQ==\n" + pkcs8End,
			redacted("private_key")},
		{"pgp block", pgpBegin + "\nRVhBTVBMRQ==\n" + pgpEnd + " tail",
			redacted("private_key") + " tail"},
		{"truncated pem runs to the end", "before\n" + sshBegin + "\nRVhBTVBMRQ==\nRVhB",
			"before\n" + redacted("private_key")},
		{"two pem blocks", pkcs8 + "\nQQ==\n" + pkcs8End + " mid " + pemBegin + "\nQg==\n" + pemEnd,
			redacted("private_key") + " mid " + redacted("private_key")},
		{"escaped newlines in a json string", `"` + pkcs8 + `\nQQ==\n` + pkcs8End + `\n"`,
			`"` + redacted("private_key") + `\n"`},

		// bearer
		{"bearer token", "Authorization: Bearer abc.def-ghi_123~+/==",
			"Authorization: Bearer " + redacted("bearer")},
		{"bearer ends at a comma", "Bearer abcdef0123,next",
			"Bearer " + redacted("bearer") + ",next"},
		{"bearer jwt is bearer", "Authorization: Bearer " + jwtSample,
			"Authorization: Bearer " + redacted("bearer")},
		{"bearer lower case", "authorization: bearer abcdef0123456789",
			"authorization: bearer " + redacted("bearer")},
		{"bearer upper case", "BEARER abcdef0123456789", "BEARER " + redacted("bearer")},
		{"bearer after %20", "?auth=Bearer%20xyz0123%2B%2F%3D&n=1",
			"?auth=Bearer%20" + redacted("bearer") + "&n=1"},
		{"bearer after +", "?auth=Bearer+xyz0123&n=1", "?auth=Bearer+" + redacted("bearer") + "&n=1"},
		{"bearer after a blank and %20", "Bearer %20xyz0123", "Bearer %20" + redacted("bearer")},
		// Auth-params after the scheme (RFC 7235): an interior '=' run does
		// not end the token, and a quoted string after '=' is not taken
		// (ADR 0013 §7), so a padded token never swallows a closing quote.
		{"bearer interior equals", "got Bearer abc=def123 from h", "got Bearer " + redacted("bearer") + " from h"},
		{"bearer quoted auth-param is not taken", `Authorization: Bearer token="abc123", x`,
			"Authorization: Bearer " + redacted("bearer") + `"abc123", x`},
		{"bearer single quoted auth-param is not taken", "Bearer token='abc 123' x",
			"Bearer " + redacted("bearer") + "'abc 123' x"},
		{"bearer escaped quoted auth-param is not taken", `{\"h\":\"Bearer token=\"abc123\"\"}`,
			`{\"h\":\"Bearer ` + redacted("bearer") + `\"abc123\"\"}`},
		{"bearer auth-param before a key separator", `Bearer abc=token: "x" y`,
			"Bearer " + redacted("bearer") + `token: "` + redacted("secret") + `" y`},
		{"bearer token before a colon", "Bearer abc123: invalid", "Bearer " + redacted("bearer") + ": invalid"},
		{"bearer quoted auth-param before a colon", `Bearer t="password": "x"`,
			"Bearer " + redacted("bearer") + `"password": "` + redacted("secret") + `"`},
		{"bearer before a quoted auth-param across lines", "Bearer realm=\"a\nb\" x",
			"Bearer " + redacted("bearer") + "\"a\nb\" x"},
		{"bearer after an unclosed auth-param", "Bearer a=\"b\nBearer c=\"d\"",
			"Bearer " + redacted("bearer") + "\"b\nBearer " + redacted("bearer") + "\"d\""},
		// A padded token at the end of a quoted string keeps the closing
		// quote and the text after it.
		{"padded bearer in a logfmt value", `hdr="Bearer dGVzdA==" token="xyz123"`,
			`hdr="Bearer ` + redacted("bearer") + `" token="` + redacted("secret") + `"`},
		{"padded bearer in a single quoted value", `h='Bearer abc=' secret='hunter2'`,
			`h='Bearer ` + redacted("bearer") + `' secret='` + redacted("secret") + `'`},
		{"padded bearer in a json array", `["Bearer abc==","Bearer def123"]`,
			`["Bearer ` + redacted("bearer") + `","Bearer ` + redacted("bearer") + `"]`},
		{"padded bearer in a json object", `{"hdr":"Bearer abc==","note":"visible","password":"hunter2"}`,
			`{"hdr":"Bearer ` + redacted("bearer") + `","note":"visible","password":"` + redacted("secret") + `"}`},
		// A scheme in the part cut before a key separator is read, as a
		// second pass reads it after the first token's marker.
		{"bearer in the cut part", "Bearer abc=Bearer %3A",
			"Bearer " + redacted("bearer") + "Bearer " + redacted("bearer")},
		{"bearer after an empty quoted string", `Bearer a=""Bearer a='`,
			"Bearer " + redacted("bearer") + `""Bearer ` + redacted("bearer") + "'"},

		// basic_auth
		{"a scheme as the value of another", "Basic Basic " + basicCred, "Basic Basic " + redacted("basic_auth")},
		{"basic credentials", "Authorization: Basic " + basicCred,
			"Authorization: Basic " + redacted("basic_auth")},
		{"basic lower case", "authorization: basic " + basicCred + "; next",
			"authorization: basic " + redacted("basic_auth") + "; next"},
		{"basic truncated", "Basic " + basicCred + "d", "Basic " + redacted("basic_auth")},
		{"basic padded colon in the last group", "Basic dXNlcjo=", "Basic " + redacted("basic_auth")},

		// jwt
		{"jwt", "token " + jwtSample + " end", "token " + redacted("jwt") + " end"},
		{"jwt without signature", "t=" + "ey" + "JhbGciOiJub25lIn0.eyJzdWIiOiJ4In0.",
			"t=" + redacted("jwt")},
		{"jwt in a sentence", "see " + jwtSample + ".", "see " + redacted("jwt") + "."},

		// aws_access_key
		{"aws key", "AWS_ACCESS_KEY_ID=" + awsKey, "AWS_ACCESS_KEY_ID=" + redacted("aws_access_key")},
		{"aws temporary key", "id " + awsTemp + " x", "id " + redacted("aws_access_key") + " x"},
		{"aws after underscore", "ID_" + awsKey, "ID_" + redacted("aws_access_key")},
		{"aws takes the rest of the run", awsKey + "abc9 x", redacted("aws_access_key") + " x"},

		// github_token
		{"github classic", "token " + ghClassic, "token " + redacted("github_token")},
		{"github server", ghServer, redacted("github_token")},
		{"github oauth", ghOAuth, redacted("github_token")},
		{"github user to server", ghUser, redacted("github_token")},
		{"github refresh", ghRefresh, redacted("github_token")},
		{"github fine grained", "pat=" + ghFine + "&x=1", "pat=" + redacted("github_token") + "&x=1"},

		// gitlab_token
		{"gitlab pat", glPAT, redacted("gitlab_token")},
		{"gitlab deploy", glDeploy, redacted("gitlab_token")},
		{"gitlab runner", glRunner, redacted("gitlab_token")},
		{"gitlab trigger", glTrigger, redacted("gitlab_token")},
		{"gitlab job", glJob, redacted("gitlab_token")},
		{"gitlab registration", "reg " + glRegistr, "reg " + redacted("gitlab_token")},
		{"gitlab routable", glPAT + ".01.abcdefg end", redacted("gitlab_token") + " end"},

		// azure_key
		{"azure account key",
			"DefaultEndpointsProtocol=https;AccountName=example;AccountKey=RVhBTVBMRUtFWQ+/==;EndpointSuffix=example.net",
			"DefaultEndpointsProtocol=https;AccountName=example;AccountKey=" + redacted("azure_key") + ";EndpointSuffix=example.net"},
		{"azure shared access key",
			"Endpoint=sb://example/;SharedAccessKeyName=root;SharedAccessKey=RVhBTVBMRQ==",
			"Endpoint=sb://example/;SharedAccessKeyName=root;SharedAccessKey=" + redacted("azure_key")},
		{"azure key in another key name", "PrimaryAccountKey=RVhBTVBMRQ== x",
			"PrimaryAccountKey=" + redacted("azure_key") + " x"},
		{"azure sas sig encoded", "?sig%3DRVhBTVBMRQ%3D%3D&se=1", "?sig%3D" + redacted("azure_key") + "&se=1"},
		{"azure account key encoded", "AccountKey%3DRVhB x", "AccountKey%3D" + redacted("azure_key") + " x"},
		{"azure sas sig", "https://example.invalid/c/b?sv=2022-11-02&sig=RVhBTVBMRQ%3D&se=2030",
			"https://example.invalid/c/b?sv=2022-11-02&sig=" + redacted("azure_key") + "&se=2030"},
		{"azure quoted value", `accountkey="RVhB TVBM"; x`,
			`accountkey="` + redacted("azure_key") + `"; x`},
		{"azure escaped quoted value", `AccountKey=\"RVhBTVBM\" x`,
			`AccountKey=\"` + redacted("azure_key") + `\" x`},
		// A quoted value runs to its closing quote across lines; this stage
		// takes its first line, and for a secret-named key the secret-key
		// rule takes the later lines. A sig value stops at the line end
		// (ADR 0013 §7).
		{"azure unclosed quote runs to the end", "AccountKey='RVhB TVBM\nnext",
			"AccountKey='" + redacted("azure_key") + redacted("secret")},
		{"azure quoted value runs across lines", "AccountKey=\"RVhB\r\nTVBM\"; x",
			"AccountKey=\"" + redacted("azure_key") + redacted("secret") + "\"; x"},
		{"azure sas sig stops at the end of the line", "sig=\"RVhB\r\nTVBM\"; x",
			"sig=\"" + redacted("azure_key") + "\r\nTVBM\"; x"},
		{"azure sas sig after an unclosed quote", "sig=\"a\nsig=\"RVhB\"; x",
			"sig=\"" + redacted("azure_key") + "\nsig=\"" + redacted("azure_key") + "\"; x"},
		{"a secret after an unclosed sig quote", "sig=\"a\npassword=\"hunter2\"",
			"sig=\"" + redacted("azure_key") + "\npassword=\"" + redacted("secret") + "\""},
		{"azure sas sig on a later line of an unclosed quote", "sig=\"a\nsig=b\" c",
			"sig=\"" + redacted("azure_key") + "\nsig=" + redacted("azure_key") + "\" c"},
		{"azure escaped quoted value ends at the end of the line", "AccountKey=\\\"RVhB\nTVBM",
			"AccountKey=\\\"" + redacted("azure_key") + "\nTVBM"},
		{"azure value after an unclosed quote", "AccountKey=\"a\nAccountKey=\"RVhB\"; x",
			"AccountKey=\"" + redacted("azure_key") + redacted("secret") + "\"" + redacted("azure_key") + "\"; x"},
		{"a secret after an unclosed azure quote", "AccountKey=\"a\npassword=\"hunter2\"",
			"AccountKey=\"" + redacted("azure_key") + redacted("secret") + "\"" + redacted("secret") + "\""},
		{"azure value inside a quoted value on a later line", "AccountKey=\"a\nAccountKey=b\" c",
			"AccountKey=\"" + redacted("azure_key") + redacted("secret") + redacted("azure_key") + "\" c"},
		{"azure sas sig holding a jwt", "?sig=" + jwtSample + "&se=1", "?sig=" + redacted("jwt") + "&se=1"},
		{"azure value across a jwt", "AccountKey=abc." + jwtSample + "%2Fx; y",
			"AccountKey=" + redacted("azure_key") + redacted("jwt") + redacted("azure_key") + "; y"},
		{"azure value of a bracket and a jwt", "sig={" + jwtSample + "}&x=1", "sig={" + redacted("jwt") + "}&x=1"},
		{"azure value around a jwt", `sig="a ` + jwtSample + ` b"`,
			`sig="` + redacted("azure_key") + redacted("jwt") + redacted("azure_key") + `"`},

		// azure_client_secret
		{"azure client secret", "secret " + azSecret + " end", "secret " + redacted("azure_client_secret") + " end"},

		// google_api_key, google_token
		{"google api key", "key=" + googleKey, "key=" + redacted("google_api_key")},
		{"google api key takes the rest of the run", googleKey + "_more-x y", redacted("google_api_key") + " y"},
		{"google token", "t " + googleToken, "t " + redacted("google_token")},

		// slack_token, slack_webhook
		{"slack bot token", slackBot, redacted("slack_token")},
		{"slack user token", "x " + slackUser, "x " + redacted("slack_token")},
		{"slack app token", slackApp, redacted("slack_token")},
		{"slack xoxa token", slackXoxa, redacted("slack_token")},
		{"slack xoxr token", slackXoxr, redacted("slack_token")},
		{"slack xoxs token", slackXoxs, redacted("slack_token")},
		{"slack webhook", "post to " + slackHook + " now", "post to " + redacted("slack_webhook") + " now"},
		{"slack webhook upper case host", "HTTPS://HOOKS.SL" + "ACK.COM/services/T0/B0/XYZ",
			redacted("slack_webhook")},

		// newrelic_key
		{"new relic user key", "NEW_RELIC_API_KEY=" + nrUser, "NEW_RELIC_API_KEY=" + redacted("newrelic_key")},
		{"new relic insert key", nrInsert, redacted("newrelic_key")},
		{"new relic ingest key", "license " + nrIngest, "license " + redacted("newrelic_key")},
		{"new relic ingest key takes the rest of its run", nrIngest + awsKey + " " + nrIngest + "Bearer x",
			redacted("newrelic_key") + " " + redacted("newrelic_key") + " x"},

		// Tokens after escaped or encoded separators.
		{"after an escaped newline", `msg: "line1\n` + awsKey + `"`,
			`msg: "line1\n` + redacted("aws_access_key") + `"`},
		{"after an escaped tab", `a\t` + awsKey, `a\t` + redacted("aws_access_key")},
		{"after an escaped carriage return", `a\r` + glPAT, `a\r` + redacted("gitlab_token")},
		{"after a unicode escape", `a\u0022` + glPAT, `a\u0022` + redacted("gitlab_token")},
		{"after %3D", "url?x=token%3D" + glPAT, "url?x=token%3D" + redacted("gitlab_token")},
		{"between %22", "%22" + glPAT + "%22", "%22" + redacted("gitlab_token") + "%22"},
		{"after %20", "a%20" + awsKey, "a%20" + redacted("aws_access_key")},
		{"after a tab", "a\t" + awsKey, "a\t" + redacted("aws_access_key")},

		// Several on one line, separated by one character.
		{"adjacent tokens", awsKey + " " + awsKey + "," + ghClassic,
			redacted("aws_access_key") + " " + redacted("aws_access_key") + "," + redacted("github_token")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := secretfilter.Text(tt.in, secretfilter.Options{})
			if err != nil {
				t.Fatalf("Text: %v", err)
			}
			if got != tt.want {
				t.Errorf("Text(%q)\n got %q\nwant %q", tt.in, got, tt.want)
			}
			// Filtering is idempotent: replaced text is not matched again.
			again, err := secretfilter.Text(got, secretfilter.Options{})
			if err != nil {
				t.Fatalf("Text (again): %v", err)
			}
			if again != got {
				t.Errorf("second pass changed %q to %q", got, again)
			}
		})
	}
}

func TestTextLeavesOrdinaryText(t *testing.T) {
	t.Parallel()
	tests := []string{
		"",
		"plain text with no secrets",
		"Basic authentication failed for the job",
		"Bearer",
		"Bearer %20",
		"see Bearer %20+%20, then",
		"see Bearer +, then",
		"X" + awsKey,
		"the AK" + "IA prefix alone",
		"gh" + "p_short",
		"gl" + "pat-short",
		"ey" + "Jhbg.only-two",
		"prod-api-01.westeurope.cloudapp.azure.com",
		"https://example.invalid/path?sv=2022-11-02&se=2030",
		"AccountKey=",
		"sig=\"\"",
		"[REDACTED:jwt] stays as it is",
		"hooks.sl" + "ack.com/services/",
		"résumé ✓ non-ASCII text",
	}
	for _, in := range tests {
		got, err := secretfilter.Text(in, secretfilter.Options{})
		if err != nil {
			t.Fatalf("Text(%q): %v", in, err)
		}
		if got != in {
			t.Errorf("Text(%q) = %q, want it unchanged", in, got)
		}
	}
}

func TestTextReplacedTextNotMatchedAgain(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		// A JWT and an AWS key inside a private key belong to the key.
		{"inside a private key", pkcs8 + "\n" + jwtSample + "\n" + awsKey + "\n" + pkcs8End,
			redacted("private_key")},
		// A GitHub token after Bearer is the bearer token.
		{"token after bearer", "Bearer " + ghClassic, "Bearer " + redacted("bearer")},
		// A truncated key swallows everything after it, later kinds included.
		{"after a truncated key", sshBegin + "\n" + awsKey + " " + slackBot,
			redacted("private_key")},
	}
	for _, tt := range tests {
		got, err := secretfilter.Text(tt.in, secretfilter.Options{})
		if err != nil {
			t.Fatalf("%s: Text: %v", tt.name, err)
		}
		if got != tt.want {
			t.Errorf("%s: Text(%q)\n got %q\nwant %q", tt.name, tt.in, got, tt.want)
		}
	}
}

func TestTextIgnoresOptionsForKnownFormats(t *testing.T) {
	t.Parallel()
	in := "key " + awsKey
	for _, o := range []secretfilter.Options{
		{},
		{ToolOutput: true},
		{ToolOutput: true, Identifiers: []string{"key"}},
	} {
		got, err := secretfilter.Text(in, o)
		if err != nil {
			t.Fatalf("Text(%+v): %v", o, err)
		}
		if want := "key " + redacted("aws_access_key"); got != want {
			t.Errorf("Text(%+v) = %q, want %q", o, got, want)
		}
	}
}
