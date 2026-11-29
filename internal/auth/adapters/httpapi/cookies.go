package httpapi

import (
	"net/http"
	"time"
)

// The cookies of ADR 0007 §3–4. The __Host- prefix makes the browser refuse
// them unless they are Secure, have Path=/ and carry no Domain.
const (
	// sessionCookieName holds the raw session id (43 characters).
	sessionCookieName = "__Host-oc_session"
	// loginCookieName holds the sealed in-progress login or its outcome.
	loginCookieName = "__Host-oc_login"

	// sessionMaxAge matches the 7-day session lifetime.
	sessionMaxAge = 7 * 24 * time.Hour
	// loginMaxAge matches the 10-minute lifetime of a sealed login.
	loginMaxAge = 10 * time.Minute
)

// setCookie sets cookie name to value for maxAge, with the attributes every
// cookie of ADR 0007 §4 carries.
func setCookie(w http.ResponseWriter, name, value string, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(maxAge / time.Second),
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// clearCookie tells the browser to drop cookie name. The attributes repeat
// those of setCookie, since a __Host- cookie must be Secure with Path=/.
func clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Path:     "/",
		MaxAge:   -1,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// cookieValue returns the value of the first cookie name in r, or "".
func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}
