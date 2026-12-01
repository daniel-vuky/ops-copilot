package secretfilter

import (
	"encoding/base64"
	"regexp"
	"strings"
)

// The known formats of ADR 0012 §11. Each pattern is compiled once, at
// package initialisation; Go's RE2 runs in time linear in the input.
//
// A pattern either has capture groups, and the first group that took part
// in a match is replaced, or has none, and the whole match is replaced.

// leftEdge is the left edge of a token: the start of the piece, a byte that
// is not an ASCII letter or digit, or an escaped or encoded separator: a
// percent-escape (%3D, %20, %22), an escape \n, \r or \t, or a \uXXXX escape,
// as found in URLs and in JSON text quoted inside text. It is consumed by the
// match but is not part of the replaced group, so "ID_AKIA…", "=ghp_…",
// "%3Dglpat-…" and "\nAKIA…" match and "XAKIA…" does not.
const leftEdge = `(?:^|[^A-Za-z0-9]|%[0-9A-Fa-f]{2}|\\[nrt]|\\u[0-9A-Fa-f]{4})`

// valueRE is a value in free text (ADR 0012 §11), each form in a group of
// its own, so the quotes are kept:
//   - A value opened by a bare quote ends at its closing quote, across
//     lines, or at the end of the text; one opened by an escaped quote (\"
//     or \', JSON text quoted inside text) ends at the end of the line at the
//     latest (ADR 0013 §5). An escaped quote counts as a closing quote in
//     both, so \" inside a quoted value ends it there; what follows is left
//     to the later stages. The secret-key rule reads its values with
//     valueReader.value (keys.go), which takes \" as the closing quote only
//     when the opening quote was escaped.
//   - An unquoted value, the last group, ends at whitespace, ',', ';', '&'
//     or a quote.
const valueRE = `(?:"([^"]*?)(?:\\?"|\z)` +
	`|\\"([^"\r\n]*?)(?:\\?"|[\r\n]|\z)` +
	`|'([^']*?)(?:\\?'|\z)` +
	`|\\'([^'\r\n]*?)(?:\\?'|[\r\n]|\z)` +
	`|([^\s,;&"']+))`

// bearerTokenRE is the token after "Bearer ": token68 plus '%', so a
// percent-encoded token is taken whole, and, as auth-params (RFC 7235)
// would continue it, a run of '=' followed by more of it, so Bearer
// abc=def is taken whole. A final run of '=' (padding) ends the token. The
// token never takes a quoted string after '=' (ADR 0013 §7): a padded
// token at the end of a quoted string would swallow its closing quote and
// the text after it (hdr="Bearer dGVzdA==" token="x").
const bearerTokenRE = `[A-Za-z0-9._~+/%-]+(?:=+[A-Za-z0-9._~+/%-]+)*=*` //nolint:gosec // G101: a pattern, not a credential

// bearerRE matches "Bearer ", the scheme in any case (RFC 7235), separated
// from its token (bearerTokenRE) by spaces, tabs, "%20" or "+" (query
// strings).
var bearerRE = regexp.MustCompile(`(?i)` + leftEdge + `bearer(?:[ \t]|%20|\+)+(` + bearerTokenRE + `)`)

// azureKeyRE matches an Azure key name and its value (findAzureKeys).
var azureKeyRE = regexp.MustCompile(`(?i)(?:AccountKey|SharedAccessKey|sig)(?:=|%3D)` + valueRE)

var (
	// privateKeyStage takes a PEM or PGP private key from its BEGIN line to
	// its END line, or to the end of the piece when the key is truncated.
	privateKeyStage = regexStage("private_key", []string{"PRIVATE KEY"}, false,
		`-----BEGIN[A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----(?s:.*?)`+
			`(?:-----END[A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|\z)`, nil)

	// bearerStage takes the token after "Bearer " (see findBearerTokens).
	bearerStage = stage{kind: "bearer", literals: []string{"bearer"}, fold: true, find: findBearerTokens}

	// basicAuthStage takes the credentials after "Basic " (any case) when
	// they decode, as base64, to text holding a ':' (user:password), so the
	// word "basic" in prose is left alone.
	basicAuthStage = regexStage("basic_auth", []string{"basic"}, true,
		`(?i)`+leftEdge+`basic[ \t]+([A-Za-z0-9+/]+={0,2})`, isBasicCredentials)

	// jwtStage takes three or more base64url parts, the first starting "eyJ"
	// (a JSON object). The signature may be empty (alg "none").
	jwtStage = regexStage("jwt", []string{"eyJ"}, false,
		leftEdge+`(eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*(?:\.[A-Za-z0-9_-]+){0,2})`, nil)

	// awsAccessKeyStage takes AWS access key ids: AKIA (long-term) or ASIA
	// (temporary) and 16 upper-case letters or digits, with the rest of the
	// run of letters and digits after them.
	awsAccessKeyStage = regexStage("aws_access_key", []string{"AKIA", "ASIA"}, false,
		leftEdge+`((?:AKIA|ASIA)[A-Z0-9]{16}[A-Za-z0-9]*)`, nil)

	// githubTokenStage takes GitHub tokens: ghp_, gho_, ghu_, ghs_, ghr_ and
	// fine-grained github_pat_ tokens.
	githubTokenStage = regexStage("github_token",
		[]string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}, false,
		leftEdge+`(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`, nil)

	// gitlabTokenStage takes GitLab tokens: personal, deploy, runner,
	// pipeline trigger and CI/CD job tokens (with their routable ".01.…"
	// suffix, when present), and runner registration tokens.
	gitlabTokenStage = regexStage("gitlab_token",
		[]string{"glpat-", "gldt-", "glrt-", "glptt-", "glcbt-", "GR1348941"}, false,
		leftEdge+`((?:glpat|gldt|glrt|glptt|glcbt)-[A-Za-z0-9_-]{20,}(?:\.[A-Za-z0-9_-]+)*`+
			`|GR1348941[A-Za-z0-9_-]{20,})`, nil)

	// azureKeyStage takes the value of AccountKey= and SharedAccessKey= in
	// connection strings, and of sig= in SAS URLs (see findAzureKeys).
	azureKeyStage = stage{
		kind:     "azure_key",
		literals: []string{"accountkey=", "sharedaccesskey=", "sig=", "accountkey%3d", "sharedaccesskey%3d", "sig%3d"},
		fold:     true,
		find:     findAzureKeys,
		markers:  true,
	}

	// azureClientSecretStage takes Microsoft Entra client secrets: three
	// characters, a digit, "Q~", then 31 or more.
	azureClientSecretStage = regexStage("azure_client_secret", []string{"Q~"}, false,
		leftEdge+`([A-Za-z0-9_~.-]{3}[0-9]Q~[A-Za-z0-9_~.-]{31,})`, nil)

	// googleAPIKeyStage takes Google API keys: AIza and 35 characters, with
	// the rest of the run after them.
	googleAPIKeyStage = regexStage("google_api_key", []string{"AIza"}, false,
		leftEdge+`(AIza[0-9A-Za-z_-]{35,})`, nil)

	// googleTokenStage takes Google OAuth access tokens (ya29.).
	googleTokenStage = regexStage("google_token", []string{"ya29."}, false,
		leftEdge+`(ya29\.[0-9A-Za-z_-]+)`, nil)

	// slackTokenStage takes Slack tokens: xoxa-, xoxb-, xoxp-, xoxr-, xoxs-
	// and app-level xapp- tokens.
	slackTokenStage = regexStage("slack_token", []string{"xox", "xapp-"}, false,
		leftEdge+`((?:xox[abprs]|xapp)-[0-9A-Za-z-]{10,})`, nil)

	// slackWebhookStage takes a whole Slack incoming webhook URL, scheme
	// and host in any case.
	slackWebhookStage = regexStage("slack_webhook", []string{"hooks.slack.com/services/"}, true,
		`(?i)(?:https?://)?hooks\.slack\.com/services/[A-Za-z0-9_/+-]+`, nil)

	// newRelicKeyStage takes New Relic keys: user keys (NRAK-), insert keys
	// (NRII-) and 40-character ingest license keys ending in NRAL, with the
	// rest of the run of letters and digits after them, as for AWS keys: a
	// match that ended inside a run would leave the text glued after it a
	// left edge (the marker's ']') that a second pass reads.
	newRelicKeyStage = regexStage("newrelic_key", []string{"NRAK-", "NRII-", "NRAL"}, false,
		leftEdge+`(NRAK-[A-Za-z0-9]{20,}|NRII-[A-Za-z0-9_-]{20,}|[A-Za-z0-9]{36}NRAL[A-Za-z0-9]*)`, nil)
)

// regexStage returns a stage of kind whose find runs expr, keeping only the
// matches that accept, when set, admits. literals is the prefilter (lower
// case when fold is set). It panics on a bad expr, at initialisation.
func regexStage(kind string, literals []string, fold bool, expr string, accept func(string) bool) stage {
	re := regexp.MustCompile(expr)
	return stage{
		kind:     kind,
		literals: literals,
		fold:     fold,
		find: func(s string, _ Options) []span {
			return findSpans(re, accept, s)
		},
	}
}

// findSpans returns, for each match of re in s, the span of its first
// participating capture group, or of the whole match when re has none
// (matchSpan). The patterns of regexStage never match an empty group (an
// empty span fails closed, see stage.apply).
//
// When accept is set, values it refuses are skipped, and the search then
// resumes one byte before the refused value rather than after the match,
// so a match may start inside that value: in Basic Basic <credentials>,
// the first scheme's refused value is the second scheme, which a second
// pass reads once the credentials are a marker. accept is set only for a
// pattern whose value follows blanks ('[ \t]+', as basicAuthStage's): the
// byte before the value is then a blank, which the pattern's left edge
// reads as the start of the text would be read, so the search of s[pos:]
// finds what a search of s would; after an accepted value, the byte at pos
// cannot start the scheme, as the value took every letter and digit. The
// value starts after the start of its match, so the search moves on, and a
// value holds no blank, so it is read again at most once.
func findSpans(re *regexp.Regexp, accept func(string) bool, s string) []span {
	var out []span
	if accept == nil {
		for _, loc := range re.FindAllStringSubmatchIndex(s, -1) {
			start, end := matchSpan(loc)
			out = append(out, span{start, end})
		}
		return out
	}
	for pos := 0; pos < len(s); {
		loc := re.FindStringSubmatchIndex(s[pos:])
		if loc == nil {
			break
		}
		start, end := matchSpan(loc)
		start, end = pos+start, pos+end
		if accept(s[start:end]) {
			out = append(out, span{start, end})
			pos = end
		} else {
			pos = start - 1
		}
	}
	return out
}

// findBearerTokens returns the bearer tokens bearerRE finds in s, with two
// cuts:
//   - A token whose last part follows a run of '=' (Bearer abc=token) and
//     is followed by a key separator (':' or "%3A", blanks skipped) ends
//     after that run: the part is a key, as in Bearer abc=token: "x", and
//     its value is left to the secret-key rule.
//   - A token made only of "%20" and "+" is the separator, not a token:
//     Bearer %20 gives none, and Bearer %20[REDACTED:bearer] stays as it is
//     on a second pass.
//
// The search resumes one byte before the end of the token it kept, not
// after the whole match: that byte is the left edge a second pass reads in
// the token's marker (its ']'), so a scheme in the cut part (Bearer
// abc=Bearer %3A) is read now, as that pass would read it. The bytes read
// again are the cut part only, which holds no '=', so a token found in it
// is never cut again and the search stays linear.
func findBearerTokens(s string, _ Options) []span {
	var out []span
	for pos := 0; pos < len(s); {
		loc := bearerRE.FindStringSubmatchIndex(s[pos:])
		if loc == nil {
			break
		}
		start, end := pos+loc[2], pos+loc[3]
		if cut := lastPart(s[start:end]); cut > 0 && keyFollows(s, end) {
			end = start + cut
		}
		if notOnlySeparators(s[start:end]) {
			out = append(out, span{start, end})
		}
		// end-1 >= start > pos+loc[0], so the search moves on.
		pos = end - 1
	}
	return out
}

// lastPart returns where the last part of the bearer token tok starts, after
// its last interior run of '=', or 0 when it has none: tok holds no '=',
// or ends with one (padding).
func lastPart(tok string) int {
	if tok[len(tok)-1] == '=' {
		return 0
	}
	return strings.LastIndexByte(tok, '=') + 1
}

// keyFollows reports whether a key separator, ':' or "%3A" (any case),
// comes at s[j], blanks skipped.
func keyFollows(s string, j int) bool {
	j = skipBlanks(s, j)
	return j < len(s) && (s[j] == ':' || len(s)-j >= 3 && strings.EqualFold(s[j:j+3], "%3A"))
}

// findAzureKeys returns the values of AccountKey= and SharedAccessKey= in
// connection strings, and of sig= in SAS URLs, any case, with "=" or its
// escape "%3D" (azureKeyRE). The key may end a longer name
// (PrimaryAccountKey=). The stage reads the text with the markers of
// earlier stages in it (see stage.markers), as a second pass reads it:
//   - A value that is a marker, or a run of them, with at most one opening
//     bracket before it and only closing brackets after it, gives no value
//     (see redactedValue), so sig=<jwt> stays sig=[REDACTED:jwt].
//   - A value that runs across a marker is replaced on both sides of it.
//   - A quoted value runs to its closing quote across lines (ADR 0012 §11),
//     but this stage takes it only to its first line end, and the search
//     goes on from there: if the quote was never closed, the quote taken
//     as the closing one may open a value on a later line, which is then
//     read too, by this stage or by the secret-key rule. Taking the whole
//     value would hide a key on a later line from the secret-key rule.
//     When the key is secret-named, that rule, which runs later, takes the
//     rest of the value to its closing quote, as for Password (see
//     connValueAt): AccountKey, SharedAccessKey and PrimaryAccountKey (last
//     segment key) and accountkey (a single-word name of ADR 0013 §2) are.
//     sharedaccesskey, SHAREDACCESSKEY, storageaccountkey and sig are not
//     (one segment, on no list), so their value is covered to its first
//     line end only (ADR 0013 §7); a SAS signature is URL-encoded base64
//     and never spans lines.
func findAzureKeys(s string, _ Options) []span {
	var out []span
	for pos := 0; pos < len(s); {
		loc := azureKeyRE.FindStringSubmatchIndex(s[pos:])
		if loc == nil {
			break
		}
		start, end := matchSpan(loc)
		start, end = pos+start, pos+end
		next := resumeAt(s, start, end, pos+loc[1])
		end = min(end, next) // the first line of a quoted value
		if start < end && !redactedValue(s[start:end]) {
			out = append(out, span{start, end})
		}
		pos = next
	}
	return out
}

// matchSpan returns the span of the first participating capture group of a
// match, or of the whole match when it has none.
func matchSpan(loc []int) (start, end int) {
	for g := 2; g+1 < len(loc); g += 2 {
		if loc[g] >= 0 {
			return loc[g], loc[g+1]
		}
	}
	return loc[0], loc[1]
}

// isBasicCredentials reports whether v, as standard base64 with or without
// padding, decodes to bytes holding a ':', as user:password does. A
// truncated value is judged by its longest decodable prefix: a final lone
// character, which carries no whole byte, is dropped.
func isBasicCredentials(v string) bool {
	v = strings.TrimRight(v, "=")
	if len(v)%4 == 1 {
		v = v[:len(v)-1]
	}
	b, err := base64.RawStdEncoding.DecodeString(v)
	return err == nil && strings.IndexByte(string(b), ':') >= 0
}

// notOnlySeparators reports whether the bearer token v holds more than the
// separators "%20" and "+", which the token pattern can take when nothing
// else follows them.
func notOnlySeparators(v string) bool {
	for v != "" {
		switch {
		case strings.HasPrefix(v, "%20"):
			v = v[3:]
		case v[0] == '+':
			v = v[1:]
		default:
			return true
		}
	}
	return false
}
