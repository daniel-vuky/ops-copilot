package auth_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// exchangeDetail is the text of the fake provider's Exchange error. It must
// never reach a Finish or the error FinishLogin returns.
const exchangeDetail = "exchange-detail-from-provider"

var t0 = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

// fixture holds a Service and the fakes behind it.
type fixture struct {
	svc      *auth.Service
	sessions *fakeSessions
	provider *fakeProvider
	tx       *fakeTx
	clock    *fakeClock
	sealer   *auth.LoginSealer
}

// testAllowlist admits owner@example.test (admin), member@example.test and
// anyone at example.com whose hd is example.com.
func testAllowlist() auth.Allowlist {
	return auth.NewAllowlist(
		[]string{"owner@example.test", "member@example.test"},
		[]string{"example.com"},
		[]string{"owner@example.test"},
	)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	sealer, err := auth.NewLoginSealer()
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{
		sessions: newFakeSessions(),
		provider: &fakeProvider{identity: auth.Identity{
			Email:         "Member@Example.TEST",
			EmailVerified: true,
			HostedDomain:  "",
			Name:          "Mem Ber",
		}},
		tx:     &fakeTx{},
		clock:  &fakeClock{now: t0},
		sealer: sealer,
	}
	f.svc = f.newService(testAllowlist())
	return f
}

// newService builds another Service over the same fakes, with al.
func (f *fixture) newService(al auth.Allowlist) *auth.Service {
	return auth.NewService(auth.ServiceDeps{
		Sessions:  f.sessions,
		Provider:  f.provider,
		Tx:        f.tx,
		Clock:     f.clock,
		Allowlist: al,
		Sealer:    f.sealer,
	})
}

// start begins a sign-in to target and returns the login cookie and the
// state sent to the provider.
func (f *fixture) start(t *testing.T, target string) (cookie, state string) {
	t.Helper()
	cookie, _, err := f.svc.StartLogin(context.Background(), auth.SPAReturnTarget(target))
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	return cookie, f.provider.LastAuth().state
}

// open opens a login cookie with the fixture's sealer at the fixture's now.
func (f *fixture) open(t *testing.T, cookie string) auth.LoginPayload {
	t.Helper()
	p, err := f.sealer.Open(cookie, f.clock.Now())
	if err != nil {
		t.Fatalf("Open(login cookie): %v", err)
	}
	return p
}

func TestStartLoginSealsPendingCookie(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	cookie, redirect, err := f.svc.StartLogin(context.Background(), auth.SPAReturnTarget("/alerts?x=1"))
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	call := f.provider.LastAuth()
	if redirect != "https://idp.example.test/auth?state="+call.state {
		t.Errorf("redirect = %q, want the provider's URL", redirect)
	}
	for name, v := range map[string]string{"state": call.state, "nonce": call.nonce, "verifier": call.verifier} {
		if !auth.ValidToken(v) {
			t.Errorf("%s %q is not a 43-character token", name, v)
		}
	}
	if call.state == call.nonce || call.state == call.verifier || call.nonce == call.verifier {
		t.Error("state, nonce and verifier are not distinct")
	}

	p := f.open(t, cookie)
	if p.Kind != auth.LoginPending {
		t.Errorf("Kind = %q, want pending", p.Kind)
	}
	if p.State != call.state || p.Nonce != call.nonce || p.Verifier != call.verifier {
		t.Errorf("payload = %+v, want the values sent to the provider %+v", p, call)
	}
	if p.ReturnTo != "/alerts?x=1" {
		t.Errorf("ReturnTo = %q, want /alerts?x=1", p.ReturnTo)
	}
	if want := t0.Add(10 * time.Minute); !p.Exp.Equal(want) {
		t.Errorf("Exp = %v, want %v", p.Exp, want)
	}
	if n := f.tx.Writes(); n != 0 {
		t.Errorf("Writes = %d, want 0", n)
	}
}

func TestStartLoginProviderUnavailable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.provider.authURLErr = errFake

	cookie, redirect, err := f.svc.StartLogin(context.Background(), auth.SPAReturnTarget("/cves"))
	if !errors.Is(err, auth.ErrProviderUnavailable) {
		t.Fatalf("err = %v, want ErrProviderUnavailable", err)
	}
	if redirect != "" {
		t.Errorf("redirect = %q, want empty", redirect)
	}
	p := f.open(t, cookie)
	if p.Kind != auth.LoginFailed || p.ReturnTo != "/cves" {
		t.Errorf("payload = %+v, want failed for /cves", p)
	}
}

func TestStartLoginOversizeTargetFallsBackToRoot(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	long := auth.ReturnTargetForTest("/" + strings.Repeat("a", auth.MaxSealedLen))

	cookie, _, err := f.svc.StartLogin(context.Background(), long)
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	if p := f.open(t, cookie); p.Kind != auth.LoginPending || p.ReturnTo != "/" {
		t.Errorf("payload = %+v, want pending for /", p)
	}

	// The failed cookie of an unavailable provider falls back the same way.
	f.provider.authURLErr = errFake
	cookie, _, err = f.svc.StartLogin(context.Background(), long)
	if !errors.Is(err, auth.ErrProviderUnavailable) {
		t.Fatalf("err = %v, want ErrProviderUnavailable", err)
	}
	if p := f.open(t, cookie); p.Kind != auth.LoginFailed || p.ReturnTo != "/" {
		t.Errorf("payload = %+v, want failed for /", p)
	}
}

func TestFinishLoginSuccess(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.provider.identity = auth.Identity{
		Email:         "Someone@Example.COM",
		EmailVerified: true,
		HostedDomain:  "Example.com",
		Name:          "Some\x00One",
	}
	cookie, state := f.start(t, "/alerts")
	call := f.provider.LastAuth()

	fin, err := f.svc.FinishLogin(context.Background(), cookie, state, "the-code", "", "")
	if err != nil {
		t.Fatalf("FinishLogin: %v", err)
	}
	if fin.OutcomeCookie != "" || fin.Reason != "" || fin.ReturnTo != "/alerts" {
		t.Errorf("Finish = %+v, want no outcome, no reason, ReturnTo /alerts", fin)
	}
	assertToken(t, fin.SessionID)

	ex := f.provider.Exchanges()
	if len(ex) != 1 {
		t.Fatalf("Exchange calls = %d, want 1", len(ex))
	}
	if ex[0].code != "the-code" || ex[0].verifier != call.verifier || ex[0].nonce != call.nonce {
		t.Errorf("Exchange(%q, %q, %q), want the code and the pending verifier and nonce", ex[0].code, ex[0].verifier, ex[0].nonce)
	}
	if ex[0].inWrite {
		t.Error("Exchange ran inside a Write")
	}
	if left := ex[0].deadlineLeft; left <= 9*time.Second || left > 10*time.Second {
		t.Errorf("Exchange deadline in %v, want 10 s", left)
	}

	if n := f.tx.Writes(); n != 1 {
		t.Fatalf("Writes = %d, want 1", n)
	}
	if left := f.tx.Deadlines()[0]; left <= 4*time.Second || left > 5*time.Second {
		t.Errorf("Write deadline in %v, want 5 s", left)
	}
	rows := f.sessions.All()
	if len(rows) != 1 {
		t.Fatalf("sessions = %d, want 1", len(rows))
	}
	got := rows[0]
	if string(got.IDHash) != string(hashOf(fin.SessionID)) {
		t.Error("IDHash is not the hash of the session id")
	}
	if got.Email != "someone@example.com" || got.Name != "SomeOne" || got.HostedDomain != "example.com" {
		t.Errorf("session = {%q %q %q}, want {someone@example.com SomeOne example.com}", got.Email, got.Name, got.HostedDomain)
	}
	if !got.CreatedAt.Equal(t0) || !got.ExpiresAt.Equal(t0.Add(7*24*time.Hour)) {
		t.Errorf("CreatedAt %v ExpiresAt %v, want %v and 7 days later", got.CreatedAt, got.ExpiresAt, t0)
	}

	p, err := f.svc.Authenticate(context.Background(), fin.SessionID)
	if err != nil || p.Email != "someone@example.com" || p.Role != auth.RoleMember {
		t.Errorf("Authenticate = %+v, %v; want member someone@example.com", p, err)
	}
}

func TestFinishLoginNameFallsBackToLocalPart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.provider.identity.Name = ""
	cookie, state := f.start(t, "/")

	if _, err := f.svc.FinishLogin(context.Background(), cookie, state, "c", "", ""); err != nil {
		t.Fatalf("FinishLogin: %v", err)
	}
	if got := f.sessions.All()[0].Name; got != "member" {
		t.Errorf("Name = %q, want member", got)
	}
}

func TestFinishLoginReplacesOldSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	old := newToken(t)
	f.sessions.Put(auth.Session{
		IDHash: hashOf(old), Email: "member@example.test", Name: "m",
		CreatedAt: t0, ExpiresAt: t0.Add(time.Hour),
	})
	cookie, state := f.start(t, "/")

	fin, err := f.svc.FinishLogin(context.Background(), cookie, state, "c", "", old)
	if err != nil {
		t.Fatalf("FinishLogin: %v", err)
	}
	if f.sessions.Has(old) {
		t.Error("old session still stored")
	}
	if !f.sessions.Has(fin.SessionID) {
		t.Error("new session not stored")
	}
	if n := f.tx.Writes(); n != 1 {
		t.Errorf("Writes = %d, want 1 (delete and insert together)", n)
	}
}

func TestFinishLoginIgnoresMalformedOldSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, state := f.start(t, "/")

	if _, err := f.svc.FinishLogin(context.Background(), cookie, state, "c", "", "not-a-token"); err != nil {
		t.Fatalf("FinishLogin: %v", err)
	}
	if n := len(f.sessions.deleted); n != 0 {
		t.Errorf("deletes = %d, want 0", n)
	}
}

func TestFinishLoginFailures(t *testing.T) {
	t.Parallel()

	type input struct{ cookie, state, oauthError string }
	tests := []struct {
		name string
		// setup prepares f and returns FinishLogin's input.
		setup        func(t *testing.T, f *fixture) input
		wantErr      error
		wantReason   string
		wantKind     auth.LoginKind
		wantReturn   string
		wantEmail    string
		wantExchange int
	}{
		{
			name:    "no cookie",
			setup:   func(*testing.T, *fixture) input { return input{state: "s"} },
			wantErr: auth.ErrLoginFailed, wantReason: "login_cookie_invalid",
			wantKind: auth.LoginFailed, wantReturn: "/",
		},
		{
			name:    "garbage cookie",
			setup:   func(*testing.T, *fixture) input { return input{cookie: "%%%", state: "s"} },
			wantErr: auth.ErrLoginFailed, wantReason: "login_cookie_invalid",
			wantKind: auth.LoginFailed, wantReturn: "/",
		},
		{
			name: "cookie sealed by another sealer",
			setup: func(t *testing.T, _ *fixture) input {
				other, err := auth.NewLoginSealer()
				if err != nil {
					t.Fatal(err)
				}
				c, err := other.Seal(auth.LoginPayload{
					Kind: auth.LoginPending, State: "s", Nonce: "n", Verifier: "v",
					ReturnTo: "/alerts", Exp: t0.Add(10 * time.Minute),
				})
				if err != nil {
					t.Fatal(err)
				}
				return input{cookie: c, state: "s"}
			},
			wantErr: auth.ErrLoginFailed, wantReason: "login_cookie_invalid",
			wantKind: auth.LoginFailed, wantReturn: "/",
		},
		{
			name: "expired cookie",
			setup: func(t *testing.T, f *fixture) input {
				c, s := f.start(t, "/alerts")
				f.clock.Advance(10 * time.Minute)
				return input{cookie: c, state: s}
			},
			wantErr: auth.ErrLoginFailed, wantReason: "login_cookie_invalid",
			wantKind: auth.LoginFailed, wantReturn: "/",
		},
		{
			name: "outcome cookie, not pending",
			setup: func(t *testing.T, f *fixture) input {
				c, err := f.sealer.Seal(auth.LoginPayload{
					Kind: auth.LoginFailed, ReturnTo: "/cves", Exp: t0.Add(time.Minute),
				})
				if err != nil {
					t.Fatal(err)
				}
				return input{cookie: c}
			},
			wantErr: auth.ErrLoginFailed, wantReason: "login_reused",
			wantKind: auth.LoginFailed, wantReturn: "/cves",
		},
		{
			name: "state mismatch",
			setup: func(t *testing.T, f *fixture) input {
				c, _ := f.start(t, "/alerts")
				return input{cookie: c, state: newToken(t)}
			},
			wantErr: auth.ErrLoginFailed, wantReason: "state_mismatch",
			wantKind: auth.LoginFailed, wantReturn: "/alerts",
		},
		{
			name: "empty state",
			setup: func(t *testing.T, f *fixture) input {
				c, _ := f.start(t, "/alerts")
				return input{cookie: c}
			},
			wantErr: auth.ErrLoginFailed, wantReason: "state_mismatch",
			wantKind: auth.LoginFailed, wantReturn: "/alerts",
		},
		{
			name: "state checked before the error parameter",
			setup: func(t *testing.T, f *fixture) input {
				c, _ := f.start(t, "/alerts")
				return input{cookie: c, state: "wrong", oauthError: "access_denied"}
			},
			wantErr: auth.ErrLoginFailed, wantReason: "state_mismatch",
			wantKind: auth.LoginFailed, wantReturn: "/alerts",
		},
		{
			name: "provider error parameter",
			setup: func(t *testing.T, f *fixture) input {
				c, s := f.start(t, "/alerts")
				return input{cookie: c, state: s, oauthError: "access_denied"}
			},
			wantErr: auth.ErrLoginFailed, wantReason: "provider_error",
			wantKind: auth.LoginFailed, wantReturn: "/alerts",
		},
		{
			name: "exchange fails",
			setup: func(t *testing.T, f *fixture) input {
				f.provider.exchangeErr = errors.New(exchangeDetail)
				c, s := f.start(t, "/alerts")
				return input{cookie: c, state: s}
			},
			wantErr: auth.ErrLoginFailed, wantReason: "exchange_failed",
			wantKind: auth.LoginFailed, wantReturn: "/alerts", wantExchange: 1,
		},
		{
			name: "email not verified",
			setup: func(t *testing.T, f *fixture) input {
				f.provider.identity.EmailVerified = false
				c, s := f.start(t, "/alerts")
				return input{cookie: c, state: s}
			},
			wantErr: auth.ErrLoginFailed, wantReason: "email_not_verified",
			wantKind: auth.LoginFailed, wantReturn: "/alerts", wantExchange: 1,
		},
		{
			name: "not allowed",
			setup: func(t *testing.T, f *fixture) input {
				f.provider.identity = auth.Identity{Email: "Stranger@Example.ORG", EmailVerified: true, Name: "S"}
				c, s := f.start(t, "/alerts")
				return input{cookie: c, state: s}
			},
			wantErr: auth.ErrNotAllowed, wantReason: "not_allowed",
			wantKind: auth.LoginRefused, wantReturn: "/alerts", wantEmail: "stranger@example.org",
			wantExchange: 1,
		},
		{
			name: "allowed domain with another hd",
			setup: func(t *testing.T, f *fixture) input {
				f.provider.identity = auth.Identity{Email: "a@example.com", EmailVerified: true, HostedDomain: "other.example"}
				c, s := f.start(t, "/")
				return input{cookie: c, state: s}
			},
			wantErr: auth.ErrNotAllowed, wantReason: "not_allowed",
			wantKind: auth.LoginRefused, wantReturn: "/", wantEmail: "a@example.com",
			wantExchange: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			in := tt.setup(t, f)

			fin, err := f.svc.FinishLogin(context.Background(), in.cookie, in.state, "c", in.oauthError, "")
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if strings.Contains(err.Error(), exchangeDetail) {
				t.Errorf("err %q carries the exchange error text", err)
			}
			if fin.Reason != tt.wantReason || fin.ReturnTo != tt.wantReturn || fin.SessionID != "" {
				t.Errorf("Finish = {Reason %q ReturnTo %q SessionID %q}, want {%q %q \"\"}",
					fin.Reason, fin.ReturnTo, fin.SessionID, tt.wantReason, tt.wantReturn)
			}
			p := f.open(t, fin.OutcomeCookie)
			if p.Kind != tt.wantKind || p.ReturnTo != tt.wantReturn || p.Email != tt.wantEmail {
				t.Errorf("outcome = {%q %q %q}, want {%q %q %q}",
					p.Kind, p.ReturnTo, p.Email, tt.wantKind, tt.wantReturn, tt.wantEmail)
			}
			if p.State != "" || p.Nonce != "" || p.Verifier != "" {
				t.Errorf("outcome carries pending secrets: %+v", p)
			}
			if want := f.clock.Now().Add(10 * time.Minute); !p.Exp.Equal(want) {
				t.Errorf("outcome Exp = %v, want %v", p.Exp, want)
			}
			if n := len(f.provider.Exchanges()); n != tt.wantExchange {
				t.Errorf("Exchange calls = %d, want %d", n, tt.wantExchange)
			}
			if n := f.tx.Writes(); n != 0 {
				t.Errorf("Writes = %d, want 0", n)
			}
			if n := len(f.sessions.All()); n != 0 {
				t.Errorf("sessions = %d, want 0", n)
			}
		})
	}
}

func TestFinishLoginStoreError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		setup func(f *fixture)
		want  error
	}{
		{"insert fails", func(f *fixture) { f.sessions.createErr = errFake }, errFake},
		{"writer busy", func(f *fixture) { f.tx.err = store.ErrWriterBusy }, store.ErrWriterBusy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			tt.setup(f)
			cookie, state := f.start(t, "/alerts")

			fin, err := f.svc.FinishLogin(context.Background(), cookie, state, "c", "", "")
			if !errors.Is(err, auth.ErrLoginFailed) || !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want ErrLoginFailed wrapping %v", err, tt.want)
			}
			if fin.Reason != "store_error" || fin.SessionID != "" || fin.ReturnTo != "/alerts" {
				t.Errorf("Finish = %+v, want store_error for /alerts and no session", fin)
			}
			if p := f.open(t, fin.OutcomeCookie); p.Kind != auth.LoginFailed || p.ReturnTo != "/alerts" {
				t.Errorf("outcome = %+v, want failed for /alerts", p)
			}
		})
	}
}

func TestFinishLoginSealFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.SetSealForTest(func(auth.LoginPayload) (string, error) { return "", errFake })

	fin, err := f.svc.FinishLogin(context.Background(), "", "", "c", "", "")
	if !errors.Is(err, auth.ErrLoginFailed) {
		t.Fatalf("err = %v, want ErrLoginFailed", err)
	}
	if fin.OutcomeCookie != "" || fin.ReturnTo != "/" || fin.Reason != "login_cookie_invalid" {
		t.Errorf("Finish = %+v, want empty cookie, ReturnTo / and the reason", fin)
	}
}

// holdSlots makes the provider block and starts four FinishLogin calls that
// hold every exchange slot. It returns once all four are inside Exchange.
// release lets them finish and returns their errors.
func holdSlots(t *testing.T, f *fixture) (release func() []error) {
	t.Helper()
	f.provider.mu.Lock()
	f.provider.entered = make(chan struct{}, 8)
	f.provider.block = make(chan struct{})
	f.provider.mu.Unlock()

	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range 4 {
		cookie, state := f.start(t, "/alerts")
		wg.Go(func() {
			_, errs[i] = f.svc.FinishLogin(context.Background(), cookie, state, "c", "", "")
		})
	}
	for range 4 {
		select {
		case <-f.provider.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("four exchanges did not start")
		}
	}
	return func() []error {
		f.provider.mu.Lock()
		close(f.provider.block)
		f.provider.block = nil
		f.provider.mu.Unlock()
		wg.Wait()
		return errs
	}
}

// TestFinishLoginBusy holds the four exchange slots and checks that a fifth
// callback fails with busy after the slot wait, without calling Exchange.
func TestFinishLoginBusy(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const wait = 50 * time.Millisecond
	f.svc.SetSlotWaitForTest(wait)
	cookie, state := f.start(t, "/alerts")
	later, laterState := f.start(t, "/alerts")
	release := holdSlots(t, f)

	began := time.Now()
	fin, err := f.svc.FinishLogin(context.Background(), cookie, state, "c", "", "")
	if !errors.Is(err, auth.ErrLoginFailed) || fin.Reason != auth.ReasonBusy {
		t.Errorf("fifth FinishLogin = %+v, %v; want busy", fin, err)
	}
	if waited := time.Since(began); waited < wait {
		t.Errorf("fifth FinishLogin returned after %v, want at least %v", waited, wait)
	}
	if fin.ReturnTo != "/alerts" {
		t.Errorf("busy ReturnTo = %q, want /alerts", fin.ReturnTo)
	}
	if n := len(f.provider.Exchanges()); n != 4 {
		t.Errorf("Exchange calls = %d, want 4", n)
	}

	for i, err := range release() {
		if err != nil {
			t.Errorf("FinishLogin %d: %v", i, err)
		}
	}

	// The slots are free again.
	if _, err := f.svc.FinishLogin(context.Background(), later, laterState, "c", "", ""); err != nil {
		t.Errorf("FinishLogin after the slots freed: %v", err)
	}
}

// TestFinishLoginCancelledWhileWaiting checks that a callback whose context
// ends while it waits for a slot fails as cancelled, not busy.
func TestFinishLoginCancelledWhileWaiting(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.SetSlotWaitForTest(time.Minute)
	cookie, state := f.start(t, "/alerts")
	release := holdSlots(t, f)
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	fin, err := f.svc.FinishLogin(ctx, cookie, state, "c", "", "")
	if !errors.Is(err, auth.ErrLoginFailed) || fin.Reason != auth.ReasonCancelled {
		t.Errorf("FinishLogin = %+v, %v; want cancelled", fin, err)
	}
	if auth.ReasonCancelled != "cancelled" {
		t.Errorf("ReasonCancelled = %q, want cancelled", auth.ReasonCancelled)
	}
	if fin.ReturnTo != "/alerts" {
		t.Errorf("ReturnTo = %q, want /alerts", fin.ReturnTo)
	}
	if n := len(f.provider.Exchanges()); n != 4 {
		t.Errorf("Exchange calls = %d, want 4", n)
	}
}

// TestFinishLoginRefusedNearLimitTarget checks that a refused outcome too
// large for its target falls back to "/" and keeps the refusal and email.
func TestFinishLoginRefusedNearLimitTarget(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// The longest valid email: 64 + 1 + 63 + 1 + 63 + 1 + 56 + 4 = 253 bytes.
	email := strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + "." +
		strings.Repeat("c", 63) + "." + strings.Repeat("d", 56) + ".org"
	if _, ok := auth.NormalizeEmail(email); !ok {
		t.Fatal("test email does not normalise")
	}
	f.provider.identity = auth.Identity{Email: email, EmailVerified: true}

	// The longest target of quotes (each escaped to two bytes in JSON) whose
	// pending cookie still seals: the refused payload, whose email is
	// longer than the pending state, nonce and verifier, then does not.
	var cookie, state, target string
	for n := auth.MaxSealedLen / 2; n > 0; n-- {
		target = "/" + strings.Repeat(`"`, n)
		c, _, err := f.svc.StartLogin(context.Background(), auth.ReturnTargetForTest(target))
		if err != nil {
			t.Fatal(err)
		}
		if f.open(t, c).ReturnTo == target {
			cookie, state = c, f.provider.LastAuth().state
			break
		}
	}
	if cookie == "" {
		t.Fatal("no near-limit target found")
	}
	if _, err := f.sealer.Seal(auth.LoginPayload{
		Kind: auth.LoginRefused, Email: email, ReturnTo: target, Exp: t0.Add(time.Minute),
	}); !errors.Is(err, auth.ErrSealTooLarge) {
		t.Fatalf("refused payload for the target seals (%v); the test needs it too large", err)
	}

	fin, err := f.svc.FinishLogin(context.Background(), cookie, state, "c", "", "")
	if !errors.Is(err, auth.ErrNotAllowed) {
		t.Fatalf("err = %v, want ErrNotAllowed", err)
	}
	if fin.ReturnTo != "/" || fin.Reason != auth.ReasonNotAllowed {
		t.Errorf("Finish = {ReturnTo %q Reason %q}, want / and not_allowed", fin.ReturnTo, fin.Reason)
	}
	p := f.open(t, fin.OutcomeCookie)
	if p.Kind != auth.LoginRefused || p.Email != email || p.ReturnTo != "/" {
		t.Errorf("outcome = {%q %q %q}, want refused with the email for /", p.Kind, p.Email, p.ReturnTo)
	}
}

func TestFinishLoginEmptyCode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, state := f.start(t, "/alerts")

	fin, err := f.svc.FinishLogin(context.Background(), cookie, state, "", "", "")
	if !errors.Is(err, auth.ErrLoginFailed) || fin.Reason != auth.ReasonProviderError {
		t.Errorf("FinishLogin = %+v, %v; want provider_error", fin, err)
	}
	if n := len(f.provider.Exchanges()); n != 0 {
		t.Errorf("Exchange calls = %d, want 0", n)
	}
	if n := f.tx.Writes(); n != 0 {
		t.Errorf("Writes = %d, want 0", n)
	}
}

func TestFinishLoginRefusedEmailFallback(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, raw, want string }{
		{"normalised", "Stranger@Example.ORG", "stranger@example.org"},
		{"control and bidi characters dropped", "Bad\x00Name@Example.ORG\u202e", "badname@example.org"},
		{"non-ASCII kept, never folded", "\u212Aelvin@Example.ORG", "\u212Aelvin@example.org"},
		{"cut to 254 bytes", strings.Repeat("\u00e9", 200) + "@example.org", strings.Repeat("\u00e9", 127)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.provider.identity = auth.Identity{Email: tt.raw, EmailVerified: true}
			cookie, state := f.start(t, "/")

			fin, err := f.svc.FinishLogin(context.Background(), cookie, state, "c", "", "")
			if !errors.Is(err, auth.ErrNotAllowed) {
				t.Fatalf("err = %v, want ErrNotAllowed", err)
			}
			if got := f.svc.SignInResult(fin.OutcomeCookie); got != (auth.Result{State: auth.SignInRefused, Email: tt.want, ReturnTo: "/"}) {
				t.Errorf("SignInResult = %+v, want refused %q", got, tt.want)
			}
		})
	}
}

func TestNewServicePanicsOnMissingDependency(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	full := auth.ServiceDeps{
		Sessions: f.sessions, Provider: f.provider, Tx: f.tx,
		Clock: f.clock, Allowlist: testAllowlist(), Sealer: f.sealer,
	}
	tests := []struct {
		field string
		clear func(d *auth.ServiceDeps)
	}{
		{"Sessions", func(d *auth.ServiceDeps) { d.Sessions = nil }},
		{"Provider", func(d *auth.ServiceDeps) { d.Provider = nil }},
		{"Tx", func(d *auth.ServiceDeps) { d.Tx = nil }},
		{"Clock", func(d *auth.ServiceDeps) { d.Clock = nil }},
		{"Sealer", func(d *auth.ServiceDeps) { d.Sealer = nil }},
	}
	for _, tt := range tests {
		d := full
		tt.clear(&d)
		func() {
			defer func() {
				r := recover()
				if msg, _ := r.(string); !strings.Contains(msg, tt.field) {
					t.Errorf("NewService without %s: recovered %v, want a panic naming %s", tt.field, r, tt.field)
				}
			}()
			auth.NewService(d)
		}()
	}
}

func TestRejectLogin(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, _ := f.start(t, "/alerts")

	fin := f.svc.RejectLogin(cookie, "rate_limited")
	if fin.Reason != "rate_limited" || fin.ReturnTo != "/alerts" || fin.SessionID != "" {
		t.Errorf("Finish = %+v, want rate_limited for /alerts", fin)
	}
	if p := f.open(t, fin.OutcomeCookie); p.Kind != auth.LoginFailed || p.ReturnTo != "/alerts" || p.State != "" {
		t.Errorf("outcome = %+v, want failed for /alerts", p)
	}

	fin = f.svc.RejectLogin("garbage", "rate_limited")
	if fin.ReturnTo != "/" {
		t.Errorf("unreadable cookie: ReturnTo = %q, want /", fin.ReturnTo)
	}
	if p := f.open(t, fin.OutcomeCookie); p.Kind != auth.LoginFailed || p.ReturnTo != "/" {
		t.Errorf("unreadable cookie: outcome = %+v, want failed for /", p)
	}

	if n := len(f.provider.Exchanges()); n != 0 {
		t.Errorf("Exchange calls = %d, want 0", n)
	}
	if n := f.tx.Writes(); n != 0 {
		t.Errorf("Writes = %d, want 0", n)
	}

	f.svc.SetSealForTest(func(auth.LoginPayload) (string, error) { return "", errFake })
	if fin := f.svc.RejectLogin(cookie, "rate_limited"); fin.OutcomeCookie != "" || fin.ReturnTo != "/" {
		t.Errorf("seal failure: Finish = %+v, want empty cookie and /", fin)
	}
}

func TestAuthenticate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.provider.identity = auth.Identity{Email: "owner@example.test", EmailVerified: true, Name: "Owner"}
	cookie, state := f.start(t, "/")
	fin, err := f.svc.FinishLogin(context.Background(), cookie, state, "c", "", "")
	if err != nil {
		t.Fatal(err)
	}

	p, err := f.svc.Authenticate(context.Background(), fin.SessionID)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if p != (auth.Principal{Email: "owner@example.test", Name: "Owner", Role: auth.RoleAdmin}) {
		t.Errorf("Principal = %+v, want admin owner@example.test", p)
	}

	f.clock.Advance(7 * 24 * time.Hour)
	if _, err := f.svc.Authenticate(context.Background(), fin.SessionID); !errors.Is(err, auth.ErrSessionNotFound) {
		t.Errorf("after 7 days: err = %v, want ErrSessionNotFound", err)
	}
}

func TestAuthenticateFillsHostedDomain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.provider.identity = auth.Identity{
		Email: "Dee@Example.COM", EmailVerified: true, HostedDomain: "Example.COM", Name: "Dee",
	}
	cookie, state := f.start(t, "/")
	fin, err := f.svc.FinishLogin(context.Background(), cookie, state, "c", "", "")
	if err != nil {
		t.Fatal(err)
	}

	p, err := f.svc.Authenticate(context.Background(), fin.SessionID)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	want := auth.Principal{Email: "dee@example.com", Name: "Dee", HostedDomain: "example.com", Role: auth.RoleMember}
	if p != want {
		t.Errorf("Principal = %+v, want %+v", p, want)
	}

	// An account outside Google Workspace has no hd.
	byEmail := newToken(t)
	f.sessions.Put(auth.Session{
		IDHash: hashOf(byEmail), Email: "member@example.test", Name: "m",
		CreatedAt: t0, ExpiresAt: t0.Add(time.Hour),
	})
	if p, err := f.svc.Authenticate(context.Background(), byEmail); err != nil || p.HostedDomain != "" {
		t.Errorf("no hd: Principal = %+v, err = %v; want an empty HostedDomain", p, err)
	}
}

// TestConsentSignInOutcomeCarriesTarget checks that a sign-in started for
// the consent target reports that target with its refused or failed outcome
// (ADR 0011 §6), so the consent page shows only its own outcome.
func TestConsentSignInOutcomeCarriesTarget(t *testing.T) {
	t.Parallel()
	id := newToken(t)
	target := auth.ConsentTarget(id)
	wantTo := "/oauth/consent?request=" + id

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.provider.identity = auth.Identity{Email: "Stranger@Example.ORG", EmailVerified: true}
		cookie, _, err := f.svc.StartLogin(context.Background(), target)
		if err != nil {
			t.Fatal(err)
		}
		fin, err := f.svc.FinishLogin(context.Background(), cookie, f.provider.LastAuth().state, "c", "", "")
		if !errors.Is(err, auth.ErrNotAllowed) {
			t.Fatalf("err = %v, want ErrNotAllowed", err)
		}
		if fin.ReturnTo != wantTo {
			t.Errorf("Finish.ReturnTo = %q, want %q", fin.ReturnTo, wantTo)
		}
		want := auth.Result{State: auth.SignInRefused, Email: "stranger@example.org", ReturnTo: wantTo}
		if got := f.svc.SignInResult(fin.OutcomeCookie); got != want {
			t.Errorf("SignInResult = %+v, want %+v", got, want)
		}
	})

	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		cookie, _, err := f.svc.StartLogin(context.Background(), target)
		if err != nil {
			t.Fatal(err)
		}
		fin, _ := f.svc.FinishLogin(context.Background(), cookie, "wrong-state", "c", "", "")
		want := auth.Result{State: auth.SignInFailed, ReturnTo: wantTo}
		if got := f.svc.SignInResult(fin.OutcomeCookie); got != want {
			t.Errorf("SignInResult = %+v, want %+v", got, want)
		}
	})

	t.Run("provider unavailable", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.provider.authURLErr = errFake
		failed, _, err := f.svc.StartLogin(context.Background(), target)
		if !errors.Is(err, auth.ErrProviderUnavailable) {
			t.Fatalf("err = %v, want ErrProviderUnavailable", err)
		}
		want := auth.Result{State: auth.SignInFailed, ReturnTo: wantTo}
		if got := f.svc.SignInResult(failed); got != want {
			t.Errorf("SignInResult = %+v, want %+v", got, want)
		}
	})

	t.Run("pending", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		cookie, _, err := f.svc.StartLogin(context.Background(), target)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.svc.SignInResult(cookie); got != (auth.Result{State: auth.SignInNone}) {
			t.Errorf("pending: SignInResult = %+v, want none with no target", got)
		}
	})
}

func TestAuthenticateRefusesRemovedEmail(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	// One person admitted by email, one by domain with a matching hd.
	byEmail, byDomain := newToken(t), newToken(t)
	f.sessions.Put(auth.Session{
		IDHash: hashOf(byEmail), Email: "member@example.test", Name: "m",
		CreatedAt: t0, ExpiresAt: t0.Add(time.Hour),
	})
	f.sessions.Put(auth.Session{
		IDHash: hashOf(byDomain), Email: "d@example.com", Name: "d", HostedDomain: "example.com",
		CreatedAt: t0, ExpiresAt: t0.Add(time.Hour),
	})
	for _, raw := range []string{byEmail, byDomain} {
		if _, err := f.svc.Authenticate(context.Background(), raw); err != nil {
			t.Fatalf("before removal: %v", err)
		}
	}

	// The configuration is rebuilt without them.
	smaller := f.newService(auth.NewAllowlist([]string{"owner@example.test"}, nil, nil))
	for _, raw := range []string{byEmail, byDomain} {
		if _, err := smaller.Authenticate(context.Background(), raw); !errors.Is(err, auth.ErrNotAllowed) {
			t.Errorf("after removal: err = %v, want ErrNotAllowed", err)
		}
		if !f.sessions.Has(raw) {
			t.Error("a refused session row was deleted; it must stay")
		}
	}
}

func TestAuthenticateMalformedValue(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// A store consulted for these values would answer errFake.
	f.sessions.readErr = errFake

	valid := newToken(t)
	for _, raw := range []string{
		"",
		"short",
		valid + "A",
		valid[:42] + "+",
		valid[:42] + "=",
		" " + valid[1:],
	} {
		if _, err := f.svc.Authenticate(context.Background(), raw); !errors.Is(err, auth.ErrSessionNotFound) {
			t.Errorf("Authenticate(%q) = %v, want ErrSessionNotFound", raw, err)
		}
	}
}

func TestAuthenticateStoreErrorPassesThrough(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.sessions.readErr = errFake

	_, err := f.svc.Authenticate(context.Background(), newToken(t))
	if !errors.Is(err, errFake) {
		t.Errorf("err = %v, want the store error", err)
	}
	if errors.Is(err, auth.ErrSessionNotFound) || errors.Is(err, auth.ErrNotAllowed) {
		t.Errorf("err = %v; a store error must not read as signed out", err)
	}
}

func TestSignOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, state := f.start(t, "/")
	fin, err := f.svc.FinishLogin(context.Background(), cookie, state, "c", "", "")
	if err != nil {
		t.Fatal(err)
	}
	writes := f.tx.Writes()

	if err := f.svc.SignOut(context.Background(), fin.SessionID); err != nil {
		t.Fatalf("SignOut: %v", err)
	}
	if f.sessions.Has(fin.SessionID) {
		t.Error("session still stored after SignOut")
	}
	if n := f.tx.Writes() - writes; n != 1 {
		t.Errorf("SignOut Writes = %d, want 1", n)
	}
	if left := f.tx.Deadlines()[writes]; left <= 4*time.Second || left > 5*time.Second {
		t.Errorf("Write deadline in %v, want 5 s", left)
	}
	if _, err := f.svc.Authenticate(context.Background(), fin.SessionID); !errors.Is(err, auth.ErrSessionNotFound) {
		t.Errorf("Authenticate after SignOut = %v, want ErrSessionNotFound", err)
	}
}

func TestSignOutMalformedValueWritesNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	if err := f.svc.SignOut(context.Background(), "not-a-token"); err != nil {
		t.Errorf("SignOut: %v", err)
	}
	if n := f.tx.Writes(); n != 0 {
		t.Errorf("Writes = %d, want 0", n)
	}
}

func TestSignOutStoreError(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.tx.err = store.ErrWriterBusy

	if err := f.svc.SignOut(context.Background(), newToken(t)); !errors.Is(err, store.ErrWriterBusy) {
		t.Errorf("err = %v, want ErrWriterBusy", err)
	}
}

func TestSignInResult(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	seal := func(p auth.LoginPayload) string {
		t.Helper()
		p.Exp = t0.Add(10 * time.Minute)
		c, err := f.sealer.Seal(p)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	pending, _ := f.start(t, "/alerts")

	tests := []struct {
		name   string
		cookie string
		want   auth.Result
	}{
		{"refused", seal(auth.LoginPayload{Kind: auth.LoginRefused, Email: "x@example.org", ReturnTo: "/a"}),
			auth.Result{State: auth.SignInRefused, Email: "x@example.org", ReturnTo: "/a"}},
		{"failed", seal(auth.LoginPayload{Kind: auth.LoginFailed, ReturnTo: "/a"}),
			auth.Result{State: auth.SignInFailed, ReturnTo: "/a"}},
		{"failed without target", seal(auth.LoginPayload{Kind: auth.LoginFailed}),
			auth.Result{State: auth.SignInFailed, ReturnTo: "/"}},
		{"pending", pending, auth.Result{State: auth.SignInNone}},
		{"empty", "", auth.Result{State: auth.SignInNone}},
		{"garbage", "!!", auth.Result{State: auth.SignInNone}},
	}
	for _, tt := range tests {
		if got := f.svc.SignInResult(tt.cookie); got != tt.want {
			t.Errorf("%s: SignInResult = %+v, want %+v", tt.name, got, tt.want)
		}
	}

	if auth.SignInRefused != "refused" || auth.SignInFailed != "failed" || auth.SignInNone != "none" {
		t.Error("SignInState values differ from ADR 0007 §2")
	}

	refused := tests[0].cookie
	f.clock.Advance(10 * time.Minute)
	if got := f.svc.SignInResult(refused); got != (auth.Result{State: auth.SignInNone}) {
		t.Errorf("expired: SignInResult = %+v, want none", got)
	}
}

func newToken(t *testing.T) string {
	t.Helper()
	v, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func hashOf(raw string) []byte { return auth.HashToken(raw) }

func assertToken(t *testing.T, v string) {
	t.Helper()
	if !auth.ValidToken(v) {
		t.Errorf("%q is not a 43-character token", v)
	}
}

// TestReasonSpellings pins the reason codes that reach the log: one
// spelling each, British "cancelled" included.
func TestReasonSpellings(t *testing.T) {
	t.Parallel()
	for got, want := range map[string]string{
		auth.ReasonLoginCookieInvalid:  "login_cookie_invalid",
		auth.ReasonLoginReused:         "login_reused",
		auth.ReasonStateMismatch:       "state_mismatch",
		auth.ReasonProviderError:       "provider_error",
		auth.ReasonExchangeFailed:      "exchange_failed",
		auth.ReasonEmailNotVerified:    "email_not_verified",
		auth.ReasonNotAllowed:          "not_allowed",
		auth.ReasonStoreError:          "store_error",
		auth.ReasonBusy:                "busy",
		auth.ReasonRateLimited:         "rate_limited",
		auth.ReasonCancelled:           "cancelled",
		auth.ReasonProviderUnavailable: "provider_unavailable",
		auth.ReasonStartFailed:         "start_failed",
	} {
		if got != want {
			t.Errorf("reason %q, want %q", got, want)
		}
	}
}
