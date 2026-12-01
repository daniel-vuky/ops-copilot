package httpapi

import (
	"bytes"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// xssName is a client name that would run script if it were not escaped.
const xssName = `<img src=x onerror=alert(1)>`

var (
	tagRE   = regexp.MustCompile(`<[^>]*>`)
	spaceRE = regexp.MustCompile(`\s+`)
)

// pageText is the visible text of a rendered page: tags removed, entities
// decoded and runs of white space folded to one space.
func pageText(body string) string {
	t := html.UnescapeString(tagRE.ReplaceAllString(body, ""))
	return strings.TrimSpace(spaceRE.ReplaceAllString(t, " "))
}

// renderRec renders p with status into a recorder, logging to t.
func renderRec(t *testing.T, status int, p page) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	render(rec, slog.New(slog.NewTextHandler(t.Output(), nil)), status, p)
	return rec
}

// checkPageHeaders asserts the headers every page carries (ADR 0011 §2).
func checkPageHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/html; charset=utf-8", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func testConsentView() consentView {
	return consentView{
		ClientName:   "Claude Code",
		RedirectHost: "localhost:53172",
		Loopback:     true,
		Email:        "person@example.com",
		RequestID:    "req-id-123",
		ConsentToken: "consent-token-abc",
		SignOutToken: "signout-token-def",
	}
}

func TestRenderConsent(t *testing.T) {
	rec := renderRec(t, http.StatusOK, testConsentView())
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	checkPageHeaders(t, rec)
	body := rec.Body.String()
	text := pageText(body)

	for _, want := range []string{
		"Allow an app to read Ops Copilot documents?",
		"Signed in as person@example.com.",
		"Not you? Sign out",
		"The app calls itself",
		"Name supplied by the app · not verified",
		"Claude Code",
		"It will return you to localhost:53172 (this computer)",
		"Only allow if you started this from that app just now.",
		"It will be able to",
		"Search and read the shared document library (uploaded by everyone on the team)",
		"It will not be able to",
		"Read code, New Relic data, investigations or settings",
		"Upload, change or delete anything",
		"Access lasts up to 30 days. You can revoke it any time in Settings.",
		"Deny sends you back to the app with nothing shared.",
		"Deny Allow",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("consent page text lacks %q\ntext: %s", want, text)
		}
	}

	// The two forms (ADR 0011 §7), cut out of the page in order: Sign out
	// first, then Allow/Deny. The template spells the paths and field names
	// that the handlers read through the constants.
	forms := regexp.MustCompile(`(?s)<form .*?</form>`).FindAllString(body, -1)
	if len(forms) != 2 {
		t.Fatalf("page has %d forms, want 2", len(forms))
	}
	hidden := func(name, value string) string {
		return `<input type="hidden" name="` + name + `" value="` + value + `">`
	}
	signOut, consent := forms[0], forms[1]
	for _, want := range []string{
		`<form method="post" action="` + signOutFormPath + `"`,
		hidden(formRequest, "req-id-123"),
		hidden(formToken, "signout-token-def"),
	} {
		if !strings.Contains(signOut, want) {
			t.Errorf("sign-out form lacks %q\nform: %s", want, signOut)
		}
	}
	for _, want := range []string{
		`<form method="post" action="` + consentFormPath + `"`,
		hidden(formRequest, "req-id-123"),
		hidden(formToken, "consent-token-abc"),
		`<button class="btn" type="submit" name="` + formDecision + `" value="` + decisionDeny + `">Deny</button>`,
		`<button class="btn btn-primary" type="submit" name="` + formDecision + `" value="` + decisionAllow + `">Allow</button>`,
	} {
		if !strings.Contains(consent, want) {
			t.Errorf("consent form lacks %q\nform: %s", want, consent)
		}
	}
	if strings.Contains(signOut, "consent-token-abc") || strings.Contains(consent, "signout-token-def") {
		t.Errorf("a form carries the other form's token")
	}
}

func TestRenderConsentHost(t *testing.T) {
	tests := []struct {
		name     string
		host     string
		loopback bool
		want     string
		wantNot  string
	}{
		{"loopback", "127.0.0.1:8080", true, "It will return you to 127.0.0.1:8080 (this computer)", ""},
		{"remote", "claude.ai", false, "It will return you to claude.ai Only allow", "(this computer)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := testConsentView()
			v.RedirectHost, v.Loopback = tt.host, tt.loopback
			text := pageText(renderRec(t, http.StatusOK, v).Body.String())
			if !strings.Contains(text, tt.want) {
				t.Errorf("text lacks %q\ntext: %s", tt.want, text)
			}
			if tt.wantNot != "" && strings.Contains(text, tt.wantNot) {
				t.Errorf("text has %q", tt.wantNot)
			}
		})
	}
}

func TestRenderConsentEscapesClientText(t *testing.T) {
	v := testConsentView()
	v.ClientName = xssName
	v.RedirectHost = `"><script>x</script>`
	v.Email = `<b>me</b>@example.com`
	v.RequestID = `"><svg onload=x>`
	body := renderRec(t, http.StatusOK, v).Body.String()

	for _, bad := range []string{"<img", "<script", "<b>", "<svg onload"} {
		if strings.Contains(body, bad) {
			t.Errorf("body has unescaped %q", bad)
		}
	}
	if !strings.Contains(body, "&lt;img src=x onerror=alert(1)&gt;") {
		t.Errorf("body lacks the escaped client name")
	}
	if !strings.Contains(pageText(body), xssName) {
		t.Errorf("client name is not shown as text")
	}
}

func TestRenderConsentWithoutName(t *testing.T) {
	v := testConsentView()
	v.ClientName = ""
	text := pageText(renderRec(t, http.StatusOK, v).Body.String())
	if !strings.Contains(text, "The app gave no name") {
		t.Errorf("text lacks the no-name line\ntext: %s", text)
	}
}

func TestRenderProblem(t *testing.T) {
	const signIn = "/oauth/consent/signin?request=abc"
	tests := []struct {
		name       string
		view       problemView
		status     int
		wantTitle  string
		wantText   []string
		wantAction string // the href of the page's one button
	}{
		{
			name:       "sign in",
			view:       problemView{Kind: problemSignIn, SignInURL: signIn},
			status:     http.StatusOK,
			wantTitle:  "Sign in · Ops Copilot",
			wantText:   []string{"Sign in to continue", "Sign in with Google"},
			wantAction: signIn,
		},
		{
			name:       "refused",
			view:       problemView{Kind: problemRefused, Email: "who@example.com", SignInURL: signIn},
			status:     http.StatusForbidden,
			wantTitle:  "Not allowed · Ops Copilot",
			wantText:   []string{"who@example.com is not allowed to use Ops Copilot", "Try again"},
			wantAction: signIn,
		},
		{
			name:       "refused without email",
			view:       problemView{Kind: problemRefused, SignInURL: signIn},
			status:     http.StatusForbidden,
			wantTitle:  "Not allowed · Ops Copilot",
			wantText:   []string{"This account is not allowed to use Ops Copilot", "Try again"},
			wantAction: signIn,
		},
		{
			name:       "failed",
			view:       problemView{Kind: problemFailed, SignInURL: signIn},
			status:     http.StatusOK,
			wantTitle:  "Sign-in did not complete · Ops Copilot",
			wantText:   []string{"Sign-in did not complete", "Try again"},
			wantAction: signIn,
		},
		{
			name:       "unknown app",
			view:       problemView{Kind: problemUnknownApp},
			status:     http.StatusBadRequest,
			wantTitle:  "Unknown app · Ops Copilot",
			wantText:   []string{"Unknown app", "This app is not registered", "Go to Ops Copilot"},
			wantAction: "/",
		},
		{
			name:       "can't be completed",
			view:       problemView{Kind: problemCantComplete},
			status:     http.StatusBadRequest,
			wantTitle:  "Request refused · Ops Copilot",
			wantText:   []string{"This request can't be completed", "Nothing was shared.", "Go to Ops Copilot"},
			wantAction: "/",
		},
		{
			name:       "zero kind falls back to can't be completed",
			view:       problemView{},
			status:     http.StatusBadRequest,
			wantTitle:  "Request refused · Ops Copilot",
			wantText:   []string{"This request can't be completed"},
			wantAction: "/",
		},
		{
			name:       "expired",
			view:       problemView{Kind: problemExpired},
			status:     http.StatusBadRequest,
			wantTitle:  "Request expired · Ops Copilot",
			wantText:   []string{"This request has expired", "kept for 10 minutes", "Go to Ops Copilot"},
			wantAction: "/",
		},
		{
			name:       "too many requests",
			view:       problemView{Kind: problemTooMany},
			status:     http.StatusTooManyRequests,
			wantTitle:  "Too many requests · Ops Copilot",
			wantText:   []string{"Too many requests, try again in a minute", "Go to Ops Copilot"},
			wantAction: "/",
		},
	}
	hrefRE := regexp.MustCompile(`<a class="btn[^"]*" href="([^"]*)"`)
	titleRE := regexp.MustCompile(`<title>(.*?)</title>`)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := renderRec(t, tt.status, tt.view)
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d", rec.Code, tt.status)
			}
			checkPageHeaders(t, rec)
			body := rec.Body.String()
			titles := titleRE.FindAllStringSubmatch(body, -1)
			if len(titles) != 1 {
				t.Fatalf("page has %d titles, want 1", len(titles))
			}
			if got := html.UnescapeString(titles[0][1]); got != tt.wantTitle {
				t.Errorf("title = %q, want %q", got, tt.wantTitle)
			}
			text := pageText(body)
			for _, want := range tt.wantText {
				if !strings.Contains(text, want) {
					t.Errorf("text lacks %q\ntext: %s", want, text)
				}
			}
			links := hrefRE.FindAllStringSubmatch(body, -1)
			if len(links) != 1 {
				t.Fatalf("page has %d button links, want 1", len(links))
			}
			if got := html.UnescapeString(links[0][1]); got != tt.wantAction {
				t.Errorf("button href = %q, want %q", got, tt.wantAction)
			}
			if strings.Contains(body, "<form") {
				t.Errorf("problem page has a form")
			}
		})
	}
}

// The sign-in kinds fail closed without a button target: they show the
// "can't be completed" page rather than a button to nowhere.
func TestRenderProblemWithoutSignInURL(t *testing.T) {
	for _, k := range []problemKind{problemSignIn, problemRefused, problemFailed} {
		body := renderRec(t, http.StatusOK, problemView{Kind: k, Email: "a@example.com"}).Body.String()
		text := pageText(body)
		if !strings.Contains(text, "This request can't be completed") {
			t.Errorf("kind %d: text lacks the can't-be-completed heading\ntext: %s", k, text)
		}
		for _, bad := range []string{"Sign in to continue", "is not allowed", "Sign-in did not complete", "Try again", "Sign in with Google"} {
			if strings.Contains(text, bad) {
				t.Errorf("kind %d: text has %q", k, bad)
			}
		}
		if !strings.Contains(body, `href="/"`) {
			t.Errorf("kind %d: page lacks the home button", k)
		}
	}
}

func TestRenderProblemEscapesEmail(t *testing.T) {
	v := problemView{Kind: problemRefused, Email: xssName, SignInURL: "/oauth/consent/signin?request=a"}
	body := renderRec(t, http.StatusForbidden, v).Body.String()
	if strings.Contains(body, "<img") {
		t.Errorf("body has an unescaped <img")
	}
	if !strings.Contains(pageText(body), xssName+" is not allowed to use Ops Copilot") {
		t.Errorf("email is not shown as text")
	}
}

func TestRenderProblemRefusesScriptURL(t *testing.T) {
	v := problemView{Kind: problemFailed, SignInURL: "javascript:alert(1)"}
	body := renderRec(t, http.StatusOK, v).Body.String()
	if strings.Contains(body, "javascript:") {
		t.Errorf("body keeps a javascript: URL")
	}
}

// allPages is one page of each kind, the consent page included.
func allPages() []page {
	pages := []page{testConsentView()}
	for k := problemKind(0); k <= problemTooMany; k++ {
		pages = append(pages, problemView{Kind: k, Email: "a@example.com", SignInURL: "/oauth/consent/signin?request=a"})
	}
	return pages
}

func TestPagesFollowCSP(t *testing.T) {
	linkRE := regexp.MustCompile(`<link[^>]*>`)
	eventRE := regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	for _, p := range allPages() {
		body := renderRec(t, http.StatusOK, p).Body.String()
		lower := strings.ToLower(body)
		for _, bad := range []string{"style=", "<style", "<script", "<img", "<iframe", "@import", "http://", "https://", "javascript:"} {
			if strings.Contains(lower, bad) {
				t.Errorf("%T page has %q", p, bad)
			}
		}
		if eventRE.MatchString(body) {
			t.Errorf("%T page has an inline event handler", p)
		}
		links := linkRE.FindAllString(body, -1)
		if len(links) != 1 || links[0] != `<link rel="stylesheet" href="`+consentCSSPath+`">` {
			t.Errorf("%T page links %q, want only the consent stylesheet", p, links)
		}
		if !strings.HasPrefix(body, "<!doctype html>") {
			t.Errorf("%T page does not start with a doctype", p)
		}
	}
}

func TestServeConsentCSS(t *testing.T) {
	rec := httptest.NewRecorder()
	serveConsentCSS(rec, httptest.NewRequest(http.MethodGet, consentCSSPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/css; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/css; charset=utf-8", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	body := rec.Body.String()
	if body == "" || body != string(consentCSS) {
		t.Fatalf("body is not the embedded stylesheet (%d bytes)", len(body))
	}
	// Nothing in the stylesheet may load from elsewhere (CSP default-src 'self').
	for _, bad := range []string{"@import", "url(", "http://", "https://", "expression("} {
		if strings.Contains(body, bad) {
			t.Errorf("stylesheet has %q", bad)
		}
	}
}

func TestStylesheetCoversTemplates(t *testing.T) {
	css := string(consentCSS)

	// Every custom property used is defined in the file itself.
	defined := map[string]bool{}
	for _, m := range regexp.MustCompile(`(--[a-z0-9-]+)\s*:`).FindAllStringSubmatch(css, -1) {
		defined[m[1]] = true
	}
	for _, m := range regexp.MustCompile(`var\(\s*(--[a-z0-9-]+)`).FindAllStringSubmatch(css, -1) {
		if !defined[m[1]] {
			t.Errorf("stylesheet uses %s but does not define it", m[1])
		}
	}

	// Every class a template uses has a rule.
	entries, err := templateFS.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	actionRE := regexp.MustCompile(`\{\{[^}]*\}\}`)
	classRE := regexp.MustCompile(`class="([^"]*)"`)
	for _, e := range entries {
		src, err := templateFS.ReadFile("templates/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		plain := actionRE.ReplaceAllString(string(src), " ")
		for _, m := range classRE.FindAllStringSubmatch(plain, -1) {
			for _, c := range strings.Fields(m[1]) {
				if !regexp.MustCompile(`\.` + regexp.QuoteMeta(c) + `[\s,{:.>\[]`).MatchString(css) {
					t.Errorf("%s uses class %q with no rule in consent.css", e.Name(), c)
				}
			}
		}
	}
}

// failingPage is a page whose template fails.
type failingPage struct{}

func (failingPage) execute(io.Writer) error { return errors.New("boom") }

func TestRenderTemplateFailure(t *testing.T) {
	var logs bytes.Buffer
	rec := httptest.NewRecorder()
	render(rec, slog.New(slog.NewTextHandler(&logs, nil)), http.StatusOK, failingPage{})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("body leaks the template error")
	}
	// One fixed line, without the error text or any view data.
	if got := strings.Count(logs.String(), "\n"); got != 1 {
		t.Errorf("render logged %d lines, want 1: %q", got, logs.String())
	}
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), `msg="`+renderFailedMessage+`"`) {
		t.Errorf("log = %q, want an ERROR line %q", logs.String(), renderFailedMessage)
	}
	if strings.Contains(logs.String(), "boom") {
		t.Errorf("log leaks the template error")
	}
}

func TestRenderNilLogger(t *testing.T) {
	rec := httptest.NewRecorder()
	render(rec, nil, http.StatusOK, problemView{Kind: problemExpired})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}
