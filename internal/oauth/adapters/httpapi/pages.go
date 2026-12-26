// Package httpapi is the HTTP adapter of the embedded OAuth server (ADR 0002
// §8–11, ADR 0011): its JSON endpoints, the server-rendered consent and error
// pages, and the consent page's embedded stylesheet.
package httpapi

import (
	"bytes"
	"embed"
	"html/template"
	"io"
	"log/slog"
	"net/http"
)

// Paths and form fields the consent pages use (ADR 0011 §2, §7). The
// templates spell the same paths and names; pages_test.go holds them equal.
const (
	// consentCSSPath is the consent page's only stylesheet (ADR 0011 §2, §8).
	consentCSSPath = "/oauth/assets/consent.css"
	// consentFormPath is where Allow and Deny post (ADR 0011 §7).
	consentFormPath = "/oauth/consent"
	// signOutFormPath is where the consent page's Sign out posts (ADR 0011 §7).
	signOutFormPath = "/oauth/signout"

	// formRequest, formToken and formDecision are the consent and sign-out
	// form fields: the request id, the form token and Allow or Deny.
	formRequest  = "request"
	formToken    = "token"
	formDecision = "decision"
	// decisionAllow and decisionDeny are the values of formDecision.
	decisionAllow = "allow"
	decisionDeny  = "deny"

	// cacheNoStore is the Cache-Control of every /oauth response (ADR 0011 §2).
	cacheNoStore = "no-store"

	// renderFailedMessage is the one log line of a page that failed to
	// render. It is fixed: no error text or view data (ADR 0011 §17).
	renderFailedMessage = "oauth page render failed"
)

var (
	//go:embed templates/*.html
	templateFS embed.FS

	//go:embed assets/consent.css
	consentCSS []byte

	// consentTmpl and problemTmpl are parsed once. html/template escapes every
	// value by its context, so client-supplied text is always text (ADR 0011
	// §8, ADR 0002 §6).
	consentTmpl = template.Must(template.ParseFS(templateFS, "templates/layout.html", "templates/consent.html"))
	problemTmpl = template.Must(template.ParseFS(templateFS, "templates/layout.html", "templates/problem.html"))
)

// page is a view that render can write: consentView or problemView.
type page interface {
	execute(w io.Writer) error
}

// consentView is the consent page of ADR 0002 §10 and ADR 0011 §7–8.
type consentView struct {
	// ClientName is the name the client registered, shown escaped and marked
	// unverified. Empty shows "The app gave no name".
	ClientName string
	// RedirectHost is the redirect URI's host[:port] in lower case (ADR 0011
	// §8, ADR 0036 §3).
	RedirectHost string
	// Loopback adds "(this computer)" after RedirectHost (ADR 0036 §3).
	Loopback bool
	// Email is the signed-in person's email.
	Email string
	// RequestID is the pending request's id, posted by both forms.
	RequestID string
	// ConsentToken is the Allow/Deny form token (ADR 0011 §7).
	ConsentToken string
	// SignOutToken is the Sign out form token (ADR 0011 §7).
	SignOutToken string
}

func (v consentView) execute(w io.Writer) error {
	return consentTmpl.ExecuteTemplate(w, "layout", v)
}

// problemKind picks the text of an error or sign-in page (ADR 0011 §5–6, §8,
// §16). The zero value is problemCantComplete.
type problemKind int

// The pages other than consent, in the words of ADR 0011 and UC-05 (#20).
const (
	// problemCantComplete: "This request can't be completed" (ADR 0011 §5).
	problemCantComplete problemKind = iota
	// problemSignIn: "Sign in to continue", with a button to SignInURL
	// (ADR 0011 §6).
	problemSignIn
	// problemRefused: "<email> is not allowed to use Ops Copilot", with
	// "Try again" (ADR 0011 §6).
	problemRefused
	// problemFailed: "Sign-in did not complete", with "Try again" (ADR 0011 §6).
	problemFailed
	// problemUnknownApp: "Unknown app" (ADR 0011 §5, §7).
	problemUnknownApp
	// problemExpired: "This request has expired" (ADR 0011 §4).
	problemExpired
	// problemTooMany: "Too many requests, try again in a minute" (ADR 0011 §8).
	problemTooMany
)

// problemView is a page other than consent.
type problemView struct {
	// Kind picks the page.
	Kind problemKind
	// Email is the refused address; problemRefused only.
	Email string
	// SignInURL is the button target of problemSignIn, problemRefused and
	// problemFailed: /oauth/consent/signin?request=<id>, built by the
	// caller with url.Values. Those kinds without it fail closed to the
	// problemCantComplete page. The other kinds ignore it.
	SignInURL string
}

// problemPage is what problem.html renders, resolved from a problemView.
type problemPage struct {
	Title       string // the <title>, before " · Ops Copilot"
	Heading     string
	Body        string
	IconPath    string // the SVG path of the state icon
	IconErr     bool   // a red state icon
	ActionURL   string
	ActionLabel string
	Google      bool // the action is "Sign in with Google"
	Primary     bool // the action is the primary button
}

// SVG paths of the state icons (design/ui/Consent.dc.html).
const (
	iconX     = "M18 6 6 18M6 6l12 12"
	iconClock = "M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zM12 6v6l4 2"
	iconLock  = "M5 11h14v10H5zM8 11V7a4 4 0 0 1 8 0v4"
	iconAlert = "M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zM12 8v4M12 16h.01"
)

// homeURL and homeLabel are the button of the pages that end the flow.
const (
	homeURL   = "/"
	homeLabel = "Go to Ops Copilot"
)

// resolve returns the text and button of v's page. A sign-in kind without
// a SignInURL resolves to the problemCantComplete page, never to a button
// that leads nowhere.
func (v problemView) resolve() problemPage {
	kind := v.Kind
	switch kind {
	case problemSignIn, problemRefused, problemFailed:
		if v.SignInURL == "" {
			kind = problemCantComplete
		}
	}
	switch kind {
	case problemSignIn:
		return problemPage{
			Title:   "Sign in",
			Heading: "Sign in to continue",
			Body: "An app asked to read Ops Copilot documents. Sign in with the Google account " +
				"an admin added to the allowlist, then allow or deny it.",
			IconPath: iconLock, ActionURL: v.SignInURL, ActionLabel: "Sign in with Google", Google: true,
		}
	case problemRefused:
		who := v.Email
		if who == "" {
			who = "This account"
		}
		return problemPage{
			Title:   "Not allowed",
			Heading: who + " is not allowed to use Ops Copilot",
			Body: "Nothing was shared with the app. Ask an admin to add this email, " +
				"or try again with another Google account.",
			IconPath: iconX, IconErr: true, ActionURL: v.SignInURL, ActionLabel: "Try again", Primary: true,
		}
	case problemFailed:
		return problemPage{
			Title:    "Sign-in did not complete",
			Heading:  "Sign-in did not complete",
			Body:     "Nothing was shared with the app. Try again to continue.",
			IconPath: iconAlert, IconErr: true, ActionURL: v.SignInURL, ActionLabel: "Try again", Primary: true,
		}
	case problemUnknownApp:
		return problemPage{
			Title:   "Unknown app",
			Heading: "Unknown app",
			Body: "This app is not registered, or its registration was removed. " +
				"Start the connection again from the app.",
			IconPath: iconX, IconErr: true, ActionURL: homeURL, ActionLabel: homeLabel,
		}
	case problemExpired:
		return problemPage{
			Title:   "Request expired",
			Heading: "This request has expired",
			Body: "A connection request is kept for 10 minutes. " +
				"Start the connection again from the app.",
			IconPath: iconClock, ActionURL: homeURL, ActionLabel: homeLabel,
		}
	case problemTooMany:
		return problemPage{
			Title:   "Too many requests",
			Heading: "Too many requests, try again in a minute",
			Body: "Nothing was shared. Wait a minute, then start the connection " +
				"again from the app.",
			IconPath: iconClock, ActionURL: homeURL, ActionLabel: homeLabel,
		}
	default:
		return problemPage{
			Title:   "Request refused",
			Heading: "This request can't be completed",
			Body: "The app sent a request Ops Copilot cannot accept, such as a return " +
				"address it did not register. Nothing was shared. If you did not start this, ignore it.",
			IconPath: iconX, IconErr: true, ActionURL: homeURL, ActionLabel: homeLabel,
		}
	}
}

func (v problemView) execute(w io.Writer) error {
	return problemTmpl.ExecuteTemplate(w, "layout", v.resolve())
}

// render writes p as an HTML page with status, Content-Type text/html and
// Cache-Control: no-store (ADR 0011 §2, §8). The page is rendered into a
// buffer first, so a template failure answers a bare 500 and never half a
// page; it logs renderFailedMessage to logger (nil means slog.Default())
// without the error, whose text may quote view data (ADR 0011 §17).
func render(w http.ResponseWriter, logger *slog.Logger, status int, p page) {
	var buf bytes.Buffer
	h := w.Header()
	h.Set("Cache-Control", cacheNoStore)
	if err := p.execute(&buf); err != nil {
		if logger == nil {
			logger = slog.Default()
		}
		logger.Error(renderFailedMessage)
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "Internal Server Error\n")
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// serveConsentCSS serves GET /oauth/assets/consent.css, the consent pages'
// embedded stylesheet, as text/css with Cache-Control: no-store (ADR 0011
// §2, §8).
func serveConsentCSS(w http.ResponseWriter, _ *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/css; charset=utf-8")
	h.Set("Cache-Control", cacheNoStore)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(consentCSS)
}
