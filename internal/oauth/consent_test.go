package oauth_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
)

// testState is the state goodQuery sends.
const testState = "st/at e&=1"

// ana is the allowlisted person of newEnv.
var ana = auth.Principal{Email: "ana@example.test", Name: "Ana", Role: auth.RoleMember}

// pendingRequest stores a valid authorization request of clientID, with
// mods applied, and returns its id.
func pendingRequest(t *testing.T, svc *oauth.Service, clientID string, mods ...func(url.Values)) string {
	t.Helper()
	q := goodQuery(clientID)
	for _, m := range mods {
		m(q)
	}
	p, ok := svc.Authorize(t.Context(), q.Encode()).(oauth.Pending)
	if !ok {
		t.Fatalf("Authorize: want pending")
	}
	return p.RequestID
}

// redirectParams checks that got redirects to base with a query appended
// after it, and returns the appended parameters.
func redirectParams(t *testing.T, got oauth.DecideOutcome, base string) url.Values {
	t.Helper()
	r, ok := got.(oauth.RedirectTo)
	if !ok {
		t.Fatalf("Decide = %#v, want a redirect", got)
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	rest, ok := strings.CutPrefix(r.URL, base+sep)
	if !ok {
		t.Fatalf("redirect %q does not start with %q", r.URL, base+sep)
	}
	params, err := url.ParseQuery(rest)
	if err != nil {
		t.Fatalf("redirect query %q: %v", rest, err)
	}
	return params
}

// wantPage checks that got shows page.
func wantPage(t *testing.T, got oauth.DecideOutcome, page oauth.PageKind) {
	t.Helper()
	if p, ok := got.(oauth.ShowPage); !ok || p.Page != page {
		t.Errorf("Decide = %#v, want page %q", got, page)
	}
}

func TestDecideAllowIssuesCode(t *testing.T) {
	tests := []struct {
		name      string
		mods      []func(url.Values)
		redirect  string
		wantState string
	}{
		{name: "state and query kept", redirect: authRedirect, wantState: testState},
		{name: "no state", mods: []func(url.Values){func(q url.Values) { q.Del("state") }},
			redirect: authRedirect},
		{name: "loopback port as sent",
			mods:     []func(url.Values){func(q url.Values) { q.Set("redirect_uri", "http://127.0.0.1:4321/callback") }},
			redirect: "http://127.0.0.1:4321/callback", wantState: testState},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id := registerPublic(t, e, "Test app", authRedirect, authLoopback)
			rowID := e.client(t, id).RowID
			reqID := pendingRequest(t, e.svc, id, tt.mods...)

			e.clock.Advance(time.Minute)
			params := redirectParams(t, e.svc.Decide(t.Context(), reqID, ana, true), tt.redirect)

			code := params.Get("code")
			if !auth.ValidToken(code) {
				t.Fatalf("code %q is not a 43-character token", code)
			}
			if got := params.Get("iss"); got != testPublicURL {
				t.Errorf("iss = %q, want %q", got, testPublicURL)
			}
			if _, has := params["state"]; has != (tt.wantState != "") || params.Get("state") != tt.wantState {
				t.Errorf("state = %q (present %v), want %q", params.Get("state"), has, tt.wantState)
			}
			if _, has := params["error"]; has || len(params) != 3-btoi(tt.wantState == "") {
				t.Errorf("redirect params = %v, want only code, iss and state", params)
			}

			stored, ok, err := e.store.CodeByHash(t.Context(), auth.HashToken(code))
			if err != nil || !ok {
				t.Fatalf("CodeByHash = %v, %v", ok, err)
			}
			now := testNow.Add(time.Minute)
			want := oauth.Code{
				Hash:         auth.HashToken(code),
				ClientRowID:  rowID,
				RedirectURI:  tt.redirect,
				Challenge:    testChallenge,
				Resource:     testPublicURL + "/mcp",
				Scope:        "docs:read",
				Email:        "ana@example.test",
				HostedDomain: "",
				CreatedAt:    now,
				ExpiresAt:    now.Add(10 * time.Minute),
			}
			if !bytes.Equal(stored.Hash, want.Hash) || stored.ClientRowID != want.ClientRowID ||
				stored.RedirectURI != want.RedirectURI || stored.Challenge != want.Challenge ||
				stored.Resource != want.Resource || stored.Scope != want.Scope ||
				stored.Email != want.Email || stored.HostedDomain != want.HostedDomain ||
				!stored.CreatedAt.Equal(want.CreatedAt) || !stored.ExpiresAt.Equal(want.ExpiresAt) ||
				stored.UsedAt != nil {
				t.Errorf("stored code = %+v\nwant          %+v", stored, want)
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_codes"); n != 1 {
				t.Errorf("codes = %d, want 1", n)
			}
		})
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestDecideAllowRecordsHostedDomain(t *testing.T) {
	e := newEnv(t)
	svc := oauth.NewService(oauth.ServiceDeps{
		Repo: e.store, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
		Allowlist: auth.NewAllowlist(nil, []string{"corp.example.test"}, nil),
		Logger:    slog.New(slog.DiscardHandler),
	})
	id := registerPublic(t, e, "Test app", authRedirect)
	reqID := pendingRequest(t, svc, id)
	p := auth.Principal{Email: "bo@corp.example.test", HostedDomain: "corp.example.test", Role: auth.RoleMember}

	params := redirectParams(t, svc.Decide(t.Context(), reqID, p, true), authRedirect)
	stored, ok, err := e.store.CodeByHash(t.Context(), auth.HashToken(params.Get("code")))
	if err != nil || !ok {
		t.Fatalf("CodeByHash = %v, %v", ok, err)
	}
	if stored.Email != "bo@corp.example.test" || stored.HostedDomain != "corp.example.test" {
		t.Errorf("code person = %q, %q; want bo@corp.example.test, corp.example.test", stored.Email, stored.HostedDomain)
	}

	// The same email without the hd claim is refused (ADR 0007 §1).
	p.HostedDomain = ""
	params = redirectParams(t, svc.Decide(t.Context(), pendingRequest(t, svc, id), p, true), authRedirect)
	if params.Get("error") != "access_denied" || params.Has("code") {
		t.Errorf("without hd: redirect params = %v, want access_denied and no code", params)
	}
	if n := e.count(t, "SELECT count(*) FROM oauth_codes"); n != 1 {
		t.Errorf("codes = %d, want 1", n)
	}
}

func TestDecideDeny(t *testing.T) {
	tests := []struct {
		name      string
		mods      []func(url.Values)
		wantState string
	}{
		{name: "with state", wantState: testState},
		{name: "no state", mods: []func(url.Values){func(q url.Values) { q.Del("state") }}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id := registerPublic(t, e, "Test app", authRedirect)
			reqID := pendingRequest(t, e.svc, id, tt.mods...)

			params := redirectParams(t, e.svc.Decide(t.Context(), reqID, ana, false), authRedirect)
			want := url.Values{"error": {"access_denied"}, "iss": {testPublicURL}}
			if tt.wantState != "" {
				want.Set("state", tt.wantState)
			}
			if params.Encode() != want.Encode() {
				t.Errorf("redirect params = %v, want %v", params, want)
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_codes"); n != 0 {
				t.Errorf("codes = %d, want 0", n)
			}
		})
	}
}

// TestDecideNotAllowed: a person no longer on the allowlist gets no code,
// and the client is told access_denied.
func TestDecideNotAllowed(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)

	for name, p := range map[string]auth.Principal{
		"removed":     {Email: "eve@example.test", Role: auth.RoleMember},
		"empty email": {},
	} {
		t.Run(name, func(t *testing.T) {
			reqID := pendingRequest(t, e.svc, id)
			params := redirectParams(t, e.svc.Decide(t.Context(), reqID, p, true), authRedirect)
			want := url.Values{"error": {"access_denied"}, "iss": {testPublicURL}, "state": {testState}}
			if params.Encode() != want.Encode() {
				t.Errorf("redirect params = %v, want %v", params, want)
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_codes"); n != 0 {
				t.Errorf("codes = %d, want 0", n)
			}
			wantPage(t, e.svc.Decide(t.Context(), reqID, ana, true), oauth.PageExpired)
		})
	}
}

func TestDecideConsumesRequest(t *testing.T) {
	for _, first := range []bool{true, false} {
		for _, second := range []bool{true, false} {
			e := newEnv(t)
			id := registerPublic(t, e, "Test app", authRedirect)
			reqID := pendingRequest(t, e.svc, id)
			if _, ok := e.svc.Decide(t.Context(), reqID, ana, first).(oauth.RedirectTo); !ok {
				t.Fatalf("first Decide(allow=%v): want a redirect", first)
			}
			wantPage(t, e.svc.Decide(t.Context(), reqID, ana, second), oauth.PageExpired)
			if _, ok := e.svc.Request(reqID); ok {
				t.Errorf("request still pending after Decide")
			}
			wantCodes := btoi(first)
			if n := e.count(t, "SELECT count(*) FROM oauth_codes"); n != wantCodes {
				t.Errorf("allow=%v then %v: codes = %d, want %d", first, second, n, wantCodes)
			}
		}
	}
}

func TestDecideExpiredOrUnknown(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)

	wantPage(t, e.svc.Decide(t.Context(), strings.Repeat("A", 43), ana, true), oauth.PageExpired)
	wantPage(t, e.svc.Decide(t.Context(), "", ana, false), oauth.PageExpired)

	reqID := pendingRequest(t, e.svc, id)
	e.clock.Advance(10 * time.Minute)
	wantPage(t, e.svc.Decide(t.Context(), reqID, ana, true), oauth.PageExpired)

	// Just under 10 minutes, a request is still answered.
	reqID = pendingRequest(t, e.svc, id)
	e.clock.Advance(10*time.Minute - time.Millisecond)
	redirectParams(t, e.svc.Decide(t.Context(), reqID, ana, false), authRedirect)
}

func TestDecideClientDeleted(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)
	reqID := pendingRequest(t, e.svc, id)
	e.write(t, func(ctx context.Context) error {
		n, err := e.store.DeleteStaleClients(ctx, testNow.Add(time.Millisecond))
		if err == nil && n != 1 {
			t.Errorf("DeleteStaleClients = %d, want 1", n)
		}
		return err
	})

	wantPage(t, e.svc.Decide(t.Context(), reqID, ana, true), oauth.PageUnknownApp)
	if n := e.count(t, "SELECT count(*) FROM oauth_codes"); n != 0 {
		t.Errorf("codes = %d, want 0", n)
	}
	wantPage(t, e.svc.Decide(t.Context(), reqID, ana, true), oauth.PageExpired)
}

// insertCodeFailingRepo is a Repository whose InsertCode fails.
type insertCodeFailingRepo struct{ oauth.Repository }

func (insertCodeFailingRepo) InsertCode(context.Context, oauth.Code) error {
	return errors.New("disk on fire")
}

// clientReadFailingRepo is a Repository whose ClientByRowID fails.
type clientReadFailingRepo struct{ oauth.Repository }

func (clientReadFailingRepo) ClientByRowID(context.Context, int64) (oauth.Client, bool, error) {
	return oauth.Client{}, false, errors.New("disk on fire")
}

func TestDecideStoreError(t *testing.T) {
	for name, wrap := range map[string]func(oauth.Repository) oauth.Repository{
		"insert code": func(r oauth.Repository) oauth.Repository { return insertCodeFailingRepo{r} },
		"read client": func(r oauth.Repository) oauth.Repository { return clientReadFailingRepo{r} },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			var logs bytes.Buffer
			svc := oauth.NewService(oauth.ServiceDeps{
				Repo: wrap(e.store), Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
				Allowlist: auth.NewAllowlist([]string{"ana@example.test"}, nil, nil),
				Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
			})
			id := registerPublic(t, e, "Test app", authRedirect)
			reqID := pendingRequest(t, svc, id)

			wantPage(t, svc.Decide(t.Context(), reqID, ana, true), oauth.PageCannotComplete)
			if n := e.count(t, "SELECT count(*) FROM oauth_codes"); n != 0 {
				t.Errorf("codes = %d, want 0", n)
			}
			if !strings.Contains(logs.String(), "disk on fire") {
				t.Errorf("logs %q do not record the store error", logs.String())
			}
			for _, secret := range []string{reqID, "st/at", "ana@example.test", testChallenge} {
				if strings.Contains(logs.String(), secret) {
					t.Errorf("logs contain %q: %s", secret, logs.String())
				}
			}
			wantPage(t, svc.Decide(t.Context(), reqID, ana, true), oauth.PageExpired)
		})
	}
}

// TestDecideConcurrent: two answers to one request give one code.
func TestDecideConcurrent(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)
	reqID := pendingRequest(t, e.svc, id)

	var wg sync.WaitGroup
	outcomes := make([]oauth.DecideOutcome, 2)
	for i := range outcomes {
		wg.Go(func() { outcomes[i] = e.svc.Decide(t.Context(), reqID, ana, true) })
	}
	wg.Wait()

	redirects := 0
	for _, o := range outcomes {
		switch o := o.(type) {
		case oauth.RedirectTo:
			redirects++
		case oauth.ShowPage:
			if o.Page != oauth.PageExpired {
				t.Errorf("page %q, want %q", o.Page, oauth.PageExpired)
			}
		default:
			t.Errorf("outcome %#v", o)
		}
	}
	if redirects != 1 {
		t.Errorf("redirects = %d, want 1", redirects)
	}
	if n := e.count(t, "SELECT count(*) FROM oauth_codes"); n != 1 {
		t.Errorf("codes = %d, want 1", n)
	}
}
