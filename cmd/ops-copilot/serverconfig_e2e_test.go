package main

import (
	"net/http"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// TestServerConfigurationView checks GET /api/settings/server through the
// real handler and the /api guard (ADR 0019 decision 2, ADR 0007 §6): no
// session is refused, a member and an admin get the same read-only rows,
// no method changes them, and nothing of the view reaches the log.
func TestServerConfigurationView(t *testing.T) {
	const (
		path = "/api/settings/server"
		want = `{"allowed_people":2,"allowed_domains":["example.org"],"admins":["owner@example.com"],` +
			`"model":"claude-opus-5-5","budget":{"tokens":200000,"turns":30,"minutes":10},` +
			`"concurrency":{"running":2,"waiting":20},` +
			`"company_mcp":{"token_set":false,"allowed_tools":0},` +
			`"zero_wire":{"enabled":false,"last_fetched_at":null},"display_tz":"Asia/Ho_Chi_Minh"}`
	)
	cfg := e2eConfig()
	cfg.AllowedDomains = []string{"example.org"}
	cfg.DisplayTZ = "Asia/Ho_Chi_Minh"
	// The investigation rows (ADR 0024 decision 15); waiting is
	// investigations.MaxWaitingRuns, passed by the wiring.
	cfg.Model = "claude-opus-5-5"
	cfg.InvestigationMaxTokens = 200000
	cfg.InvestigationMaxTurns = 30
	cfg.InvestigationMaxMinutes = 10
	cfg.InvestigationConcurrency = 2
	idp := newFakeIDP()
	admin, logs := startE2E(t, cfg, openE2EDB(t), idp)
	member := &browser{t: t, srv: admin.srv, client: admin.client, cookies: map[string]string{}}

	res, body := admin.do(http.MethodGet, path, nil)
	if res.StatusCode != http.StatusUnauthorized || errorCode(t, body) != "unauthenticated" {
		t.Errorf("GET before sign-in: status %d, body %s; want 401 unauthenticated", res.StatusCode, body)
	}

	idp.signInAs(auth.Identity{Email: e2eAdmin, EmailVerified: true, Name: "Owner Example"})
	admin.signIn("/settings")
	idp.signInAs(auth.Identity{Email: e2eMember, EmailVerified: true, Name: "Member Example"})
	member.signIn("/settings")

	for who, b := range map[string]*browser{"admin": admin, "member": member} {
		res, body := b.do(http.MethodGet, path, nil)
		if res.StatusCode != http.StatusOK || string(body) != want {
			t.Errorf("%s GET: status %d, body %s; want 200 %s", who, res.StatusCode, body, want)
		}
		if got := res.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s GET: Cache-Control %q, want no-store", who, got)
		}
		if got := res.Header.Get("Content-Type"); got != "application/json; charset=utf-8" {
			t.Errorf("%s GET: Content-Type %q", who, got)
		}
	}

	res, body = member.do(http.MethodHead, path, nil)
	if res.StatusCode != http.StatusOK || len(body) != 0 {
		t.Errorf("HEAD: status %d, %d body bytes; want 200 and no body", res.StatusCode, len(body))
	}

	res, body = member.do(http.MethodPost, path, nil)
	if res.StatusCode != http.StatusForbidden || errorCode(t, body) != "csrf" {
		t.Errorf("POST without CSRF: status %d, body %s; want 403 csrf", res.StatusCode, body)
	}

	csrf := member.me().CSRFToken
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		res, body = member.do(m, path, http.Header{"X-Csrf-Token": {csrf}})
		if res.StatusCode != http.StatusMethodNotAllowed || errorCode(t, body) != "method_not_allowed" {
			t.Errorf("%s with CSRF: status %d, body %s; want 405 method_not_allowed", m, res.StatusCode, body)
		}
		if got := res.Header.Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s with CSRF: Allow %q, want GET, HEAD", m, got)
		}
	}

	// Nothing on this route is logged beyond the access log line (ADR 0019
	// decision 2): no row value reaches the log.
	admin.srv.Close() // waits for every handler, so the log is complete
	assertLogOmits(t, logs.String(), map[string]string{
		"allowed domain": "example.org",
		"admin email":    e2eAdmin,
	})
}
