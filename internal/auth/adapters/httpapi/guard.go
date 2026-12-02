package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

const (
	// csrfHeader carries the SPA's CSRF token (ADR 0007 §5).
	csrfHeader = "X-CSRF-Token"
	// cacheNoStore is the Cache-Control of every /api and /oauth/google/*
	// response (ADR 0007 §2 and §6).
	cacheNoStore = "no-store"
	// apiFallback is the inner mux pattern that answers JSON 404 and 405.
	apiFallback = "/api/"
)

// probeMethods are the methods the /api fallback tries when it builds the
// Allow header of a JSON 405.
var probeMethods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost,
	http.MethodPut, http.MethodPatch, http.MethodDelete,
}

// SessionValue returns the session cookie value of r, or "" when r has none.
// It is the session input of a form token (auth.FormToken and
// auth.CheckFormToken, ADR 0007 §5, ADR 0011 §7). It proves no sign-in on
// its own: SessionPrincipal checks the session.
func SessionValue(r *http.Request) string {
	return cookieValue(r, sessionCookieName)
}

// SessionPrincipal returns the person the session cookie of r signs in, for
// pages outside /api (such as the consent page of UC-05). It returns false
// and a nil error when r has no session cookie, or one that is malformed,
// unknown, expired or whose email the allowlist no longer admits; any other
// error is the store's.
func SessionPrincipal(r *http.Request, svc *auth.Service) (auth.Principal, bool, error) {
	session := SessionValue(r)
	if session == "" {
		return auth.Principal{}, false, nil
	}
	p, err := svc.Authenticate(r.Context(), session)
	switch {
	case errors.Is(err, auth.ErrSessionNotFound), errors.Is(err, auth.ErrNotAllowed):
		return auth.Principal{}, false, nil
	case err != nil:
		return auth.Principal{}, false, err
	}
	return p, true, nil
}

// RequireAdmin lets only admins through to next: a member gets 403
// forbidden, and a request with no Principal (a route mounted outside the
// guard) gets 500 internal.
func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := auth.PrincipalFrom(r.Context())
		switch {
		case !ok:
			httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", "internal error")
		case p.Role != auth.RoleAdmin:
			httpserver.WriteJSONError(w, http.StatusForbidden, "forbidden", "admins only")
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// guard is the single guard in front of all of /api (ADR 0007 §6). It
// checks, in order, the session, the allowlist and, for any method other
// than GET, HEAD and OPTIONS, the CSRF token, then serves next with the
// Principal in the request context.
func (h *Handlers) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", cacheNoStore)

		p, ok, err := SessionPrincipal(r, h.svc)
		if err != nil {
			// A store fault answers 500 and keeps the cookie, so it never
			// signs anyone out.
			h.requestLogger(r.Context()).LogAttrs(r.Context(), faultLevel(r.Context()), "session check failed",
				slog.String("error", err.Error()))
			httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		if !ok {
			// Clear only a cookie the request presented: a clearing
			// Set-Cookie on a cookie-less request could race, and erase, a
			// fresh session cookie set by a concurrent callback.
			if _, err := r.Cookie(sessionCookieName); err == nil {
				clearCookie(w, sessionCookieName)
			}
			httpserver.WriteJSONError(w, http.StatusUnauthorized, "unauthenticated", "sign in required")
			return
		}
		if !safeMethod(r.Method) && !auth.CheckCSRF(cookieValue(r, sessionCookieName), r.Header.Get(csrfHeader)) {
			httpserver.WriteJSONError(w, http.StatusForbidden, "csrf", "missing or wrong CSRF token")
			return
		}

		inner := r.WithContext(auth.WithPrincipal(r.Context(), p))
		// The access log reads the Pattern of the outer request; the mux
		// sets it on inner. Copy it back even when next panics.
		defer func() { r.Pattern = inner.Pattern }()
		next.ServeHTTP(w, inner)
	})
}

// safeMethod reports whether method never changes state (ADR 0007 §5).
func safeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

// meBody is the JSON of GET /api/me. PublicURL is PUBLIC_URL, from which
// the Knowledge page builds the claude mcp add command (ADR 0014 decision
// 11).
type meBody struct {
	Email     string `json:"email"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	CSRFToken string `json:"csrfToken"`
	PublicURL string `json:"publicUrl"`
}

// me answers GET /api/me with the signed-in person, their CSRF token and
// PUBLIC_URL.
func (h *Handlers) me(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	writeJSON(w, http.StatusOK, meBody{
		Email:     p.Email,
		Name:      p.Name,
		Role:      p.Role.String(),
		CSRFToken: auth.CSRFToken(SessionValue(r)),
		PublicURL: h.publicURL,
	})
}

// signOut answers POST /api/auth/signout: it deletes the session, clears
// the session cookie and any login cookie the request presented (so a stale
// sign-in outcome is not shown afterwards), and answers 204. A store fault
// answers 500 and keeps the cookies, so the person can try again.
func (h *Handlers) signOut(w http.ResponseWriter, r *http.Request) {
	if err := h.SignOutBrowser(w, r); err != nil {
		h.requestLogger(r.Context()).LogAttrs(r.Context(), faultLevel(r.Context()), "sign-out failed",
			slog.String("error", err.Error()))
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// SignOutBrowser signs the browser of r out, for POST /api/auth/signout and
// for the consent page's form sign-out (ADR 0007 §5, ADR 0011 §7). It
// deletes the session row of the session cookie, then clears that cookie
// and any login cookie r presented, so a stale sign-in outcome is not shown
// afterwards. It writes only those Set-Cookie headers; the caller checks
// the form or CSRF token first, and writes the answer. A store error is
// returned and no cookie is touched, so the person can try again.
func (h *Handlers) SignOutBrowser(w http.ResponseWriter, r *http.Request) error {
	if err := h.svc.SignOut(r.Context(), SessionValue(r)); err != nil {
		return err
	}
	clearCookie(w, sessionCookieName)
	// Only a presented login cookie is cleared, as in the guard: a clearing
	// Set-Cookie could otherwise erase a sign-in just started in another tab.
	if _, err := r.Cookie(loginCookieName); err == nil {
		clearCookie(w, loginCookieName)
	}
	return nil
}

// faultLevel is the level of a store fault met while serving a request with
// ctx: error, or debug once ctx has ended, since a client that went away is
// not a store problem.
func faultLevel(ctx context.Context) slog.Level {
	if ctx.Err() != nil {
		return slog.LevelDebug
	}
	return slog.LevelError
}

// fallback answers every /api path no route serves with the method used:
// JSON 405 with Allow when the path has a route for another method, else
// JSON 404.
func (h *Handlers) fallback(w http.ResponseWriter, r *http.Request) {
	var allow []string
	for _, m := range probeMethods {
		// A shallow copy is enough: Handler only reads the request.
		probe := *r
		probe.Method = m
		if _, pattern := h.mux.Handler(&probe); pattern != "" && pattern != apiFallback {
			allow = append(allow, m)
		}
	}
	if len(allow) > 0 {
		w.Header().Set("Allow", strings.Join(allow, ", "))
		httpserver.WriteJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", "not found")
}

// writeJSON writes v as JSON with status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
