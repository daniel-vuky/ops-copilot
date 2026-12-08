package projects_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
	projectssqlite "github.com/daniel-vuky/ops-copilot/internal/projects/adapters/sqlite"
)

// testNow is the "now" of these tests, on a whole millisecond so it
// survives the round trip through Unix ms.
var testNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// fakeClock is a clock.Clock that tests move by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// receivesMail admits ops@example.com and anyone at example.org, as an
// allowlist with ALLOWED_EMAILS=ops@example.com and
// ALLOWED_DOMAINS=example.org would.
func receivesMail(email string) bool {
	return email == "ops@example.com" || strings.HasSuffix(email, "@example.org")
}

// env is a Service on a real database with the embedded migrations.
type env struct {
	svc   *projects.Service
	clock *fakeClock
}

// newEnv opens a database in a temp dir and builds a Service on it, with a
// fake clock at testNow.
func newEnv(t *testing.T) *env {
	t.Helper()
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{
		Dir:        t.TempDir(),
		Migrations: platformsqlite.EmbeddedMigrations(),
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	clk := &fakeClock{now: testNow}
	svc := projects.NewService(projects.ServiceDeps{
		Repo:         projectssqlite.NewStore(db),
		Tx:           db,
		Clock:        clk,
		ReceivesMail: receivesMail,
	})
	return &env{svc: svc, clock: clk}
}

// create creates c, failing the test on error.
func (e *env) create(t *testing.T, c projects.Core) projects.Project {
	t.Helper()
	p, err := e.svc.Create(t.Context(), c)
	if err != nil {
		t.Fatalf("Create %q: %v", c.Name, err)
	}
	return p
}

// wantInvalid fails unless err is a *projects.InvalidError for entry of
// field.
func wantInvalid(t *testing.T, err error, field, entry string) {
	t.Helper()
	var inv *projects.InvalidError
	if !errors.As(err, &inv) {
		t.Fatalf("err = %v, want *InvalidError", err)
	}
	if inv.Field != field || inv.Entry != entry {
		t.Errorf("InvalidError = {%q, %q}, want {%q, %q}", inv.Field, inv.Entry, field, entry)
	}
}

// wantDuplicate fails unless err is a *projects.DuplicateError for entry
// of field owned by project.
func wantDuplicate(t *testing.T, err error, field, entry, project string) {
	t.Helper()
	var dup *projects.DuplicateError
	if !errors.As(err, &dup) {
		t.Fatalf("err = %v, want *DuplicateError", err)
	}
	if dup.Field != field || dup.Entry != entry || dup.Project != project {
		t.Errorf("DuplicateError = {%q, %q, %q}, want {%q, %q, %q}",
			dup.Field, dup.Entry, dup.Project, field, entry, project)
	}
}

func TestCreateAndGet(t *testing.T) {
	e := newEnv(t)
	p := e.create(t, projects.Core{
		Name:           "  Orders ",
		NewRelicApps:   []string{" App ", "app", "Ä", "ä"},
		ResourceGroups: []string{"rg-orders", "RG-ORDERS"},
	})
	want := projects.Project{
		ID: p.ID, Name: "Orders",
		NewRelicApps:   []string{"App", "Ä", "ä"},
		ResourceGroups: []string{"rg-orders"},
		Repositories:   []string{},
		Recipients:     []string{},
		CreatedAt:      testNow, UpdatedAt: testNow,
	}
	if !equalProject(p, want) {
		t.Errorf("Create = %+v, want %+v", p, want)
	}
	got, err := e.svc.Get(t.Context(), p.ID)
	if err != nil || !equalProject(got, want) {
		t.Errorf("Get = %+v, %v; want %+v", got, err, want)
	}
	if _, err := e.svc.Get(t.Context(), 999); !errors.Is(err, projects.ErrNotFound) {
		t.Errorf("Get(999) = %v, want ErrNotFound", err)
	}

	list, err := e.svc.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	wantList := []projects.Summary{
		{ID: projects.UnassignedID, Name: "Unassigned", Builtin: true},
		{ID: p.ID, Name: "Orders", NewRelicApps: 3, ResourceGroups: 1},
	}
	if !slices.Equal(list, wantList) {
		t.Errorf("List = %+v, want %+v", list, wantList)
	}
}

func TestCreateInvalid(t *testing.T) {
	e := newEnv(t)
	_, err := e.svc.Create(t.Context(), projects.Core{Name: "unassigned"})
	wantInvalid(t, err, projects.FieldName, "unassigned")
	_, err = e.svc.Create(t.Context(), projects.Core{Name: "Orders", ResourceGroups: []string{"rg-orders", "bad."}})
	wantInvalid(t, err, projects.FieldResourceGroups, "bad.")
	// ADR 0012 §2: line and paragraph separators (Zl, Zp) are refused like
	// control and format characters.
	_, err = e.svc.Create(t.Context(), projects.Core{Name: "Ord\u2028ers"})
	wantInvalid(t, err, projects.FieldName, "Ord\u2028ers")
	_, err = e.svc.Create(t.Context(), projects.Core{Name: "Orders", NewRelicApps: []string{"ok", "a\u2029b"}})
	wantInvalid(t, err, projects.FieldNewRelicApps, "a\u2029b")
	if list, _ := e.svc.List(t.Context()); len(list) != 1 {
		t.Errorf("List has %d projects, want only Unassigned", len(list))
	}
}

func TestDuplicateAcrossProjects(t *testing.T) {
	e := newEnv(t)
	orders := e.create(t, projects.Core{Name: "Orders", NewRelicApps: []string{"App"}, ResourceGroups: []string{"RG-1"}})

	_, err := e.svc.Create(t.Context(), projects.Core{Name: "Billing", NewRelicApps: []string{"app"}})
	wantDuplicate(t, err, projects.FieldNewRelicApps, "app", "Orders")
	_, err = e.svc.Create(t.Context(), projects.Core{Name: "Billing", ResourceGroups: []string{"rg-1"}})
	wantDuplicate(t, err, projects.FieldResourceGroups, "rg-1", "Orders")
	_, err = e.svc.Create(t.Context(), projects.Core{Name: "orders"})
	wantDuplicate(t, err, projects.FieldName, "orders", "Orders")

	billing := e.create(t, projects.Core{Name: "Billing"})
	// The reserved name in another case is invalid, not another project's.
	_, err = e.svc.UpdateCore(t.Context(), billing.ID, projects.Core{Name: "UNASSIGNED"})
	wantInvalid(t, err, projects.FieldName, "UNASSIGNED")
	_, err = e.svc.UpdateCore(t.Context(), billing.ID, projects.Core{Name: "Billing", NewRelicApps: []string{"APP"}})
	wantDuplicate(t, err, projects.FieldNewRelicApps, "APP", "Orders")

	// The failed writes left nothing behind.
	got, err := e.svc.Get(t.Context(), billing.ID)
	if err != nil || len(got.NewRelicApps) != 0 {
		t.Errorf("Billing after refused update = %+v, %v", got, err)
	}
	list, _ := e.svc.List(t.Context())
	if len(list) != 3 {
		t.Errorf("List has %d projects, want 3", len(list))
	}

	// A project keeps its own names in another case.
	p, err := e.svc.UpdateCore(t.Context(), orders.ID, projects.Core{Name: "ORDERS", NewRelicApps: []string{"APP"}})
	if err != nil {
		t.Fatalf("UpdateCore own names: %v", err)
	}
	if p.Name != "ORDERS" || !slices.Equal(p.NewRelicApps, []string{"APP"}) || len(p.ResourceGroups) != 0 {
		t.Errorf("UpdateCore = %+v", p)
	}
}

func TestUnassignedRules(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.UpdateCore(ctx, projects.UnassignedID, projects.Core{Name: "Unassigned"}); !errors.Is(err,
		projects.ErrBuiltin) {
		t.Errorf("UpdateCore(Unassigned) = %v, want ErrBuiltin", err)
	}
	if _, err := e.svc.UpdateCore(ctx, projects.UnassignedID, projects.Core{Name: "Other"}); !errors.Is(err,
		projects.ErrBuiltin) {
		t.Errorf("UpdateCore(Unassigned, rename) = %v, want ErrBuiltin", err)
	}
	if _, err := e.svc.SetRepositories(ctx, projects.UnassignedID, []string{"acme/orders"}); !errors.Is(err,
		projects.ErrBuiltin) {
		t.Errorf("SetRepositories(Unassigned) = %v, want ErrBuiltin", err)
	}

	e.clock.Advance(time.Hour)
	p, err := e.svc.SetRecipients(ctx, projects.UnassignedID, []string{"Ops@Example.com", "dev@example.org"})
	if err != nil {
		t.Fatalf("SetRecipients(Unassigned): %v", err)
	}
	if !slices.Equal(p.Recipients, []string{"ops@example.com", "dev@example.org"}) || p.Name != "Unassigned" ||
		!p.Builtin {
		t.Errorf("Unassigned = %+v", p)
	}
	if !p.UpdatedAt.Equal(testNow.Add(time.Hour)) || !p.CreatedAt.Equal(time.UnixMilli(0)) {
		t.Errorf("times = %v, %v", p.CreatedAt, p.UpdatedAt)
	}
	if len(p.NewRelicApps)+len(p.ResourceGroups)+len(p.Repositories) != 0 {
		t.Errorf("Unassigned has lists: %+v", p)
	}
}

func TestUnknownProject(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	// An unknown id answers ErrNotFound before the input is judged.
	if _, err := e.svc.UpdateCore(ctx, 999, projects.Core{Name: ""}); !errors.Is(err, projects.ErrNotFound) {
		t.Errorf("UpdateCore = %v, want ErrNotFound", err)
	}
	if _, err := e.svc.SetRepositories(ctx, 999, []string{"bad"}); !errors.Is(err, projects.ErrNotFound) {
		t.Errorf("SetRepositories = %v, want ErrNotFound", err)
	}
	if _, err := e.svc.SetRecipients(ctx, 999, []string{"bad"}); !errors.Is(err, projects.ErrNotFound) {
		t.Errorf("SetRecipients = %v, want ErrNotFound", err)
	}
	if _, err := e.svc.SetRecipients(ctx, -1, nil); !errors.Is(err, projects.ErrNotFound) {
		t.Errorf("SetRecipients(-1) = %v, want ErrNotFound", err)
	}
}

func TestRepositoriesAndRecipients(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	p := e.create(t, projects.Core{Name: "Orders"})

	_, err := e.svc.SetRepositories(ctx, p.ID, []string{"acme/orders", "acme/../etc"})
	wantInvalid(t, err, projects.FieldRepositories, "acme/../etc")
	_, err = e.svc.SetRecipients(ctx, p.ID, []string{"ops@example.com", " stranger@example.net "})
	wantInvalid(t, err, projects.FieldRecipients, "stranger@example.net")

	got, err := e.svc.SetRepositories(ctx, p.ID, []string{" acme/orders", "acme/orders", "Acme/Orders"})
	if err != nil {
		t.Fatalf("SetRepositories: %v", err)
	}
	if !slices.Equal(got.Repositories, []string{"acme/orders", "Acme/Orders"}) {
		t.Errorf("Repositories = %#v", got.Repositories)
	}
	got, err = e.svc.SetRecipients(ctx, p.ID, []string{"OPS@example.com", "ops@example.com"})
	if err != nil {
		t.Fatalf("SetRecipients: %v", err)
	}
	if !slices.Equal(got.Recipients, []string{"ops@example.com"}) || len(got.Repositories) != 2 {
		t.Errorf("after SetRecipients = %+v", got)
	}
}

func TestUpdatedAtFollowsClock(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	p := e.create(t, projects.Core{Name: "Orders"})
	steps := []func() (projects.Project, error){
		func() (projects.Project, error) {
			return e.svc.UpdateCore(ctx, p.ID, projects.Core{Name: "Orders", NewRelicApps: []string{"a"}})
		},
		func() (projects.Project, error) { return e.svc.SetRepositories(ctx, p.ID, []string{"acme/orders"}) },
		func() (projects.Project, error) { return e.svc.SetRecipients(ctx, p.ID, []string{"ops@example.com"}) },
	}
	for i, step := range steps {
		e.clock.Advance(time.Minute)
		got, err := step()
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if !got.UpdatedAt.Equal(e.clock.Now()) || !got.CreatedAt.Equal(testNow) {
			t.Errorf("step %d: times = %v, %v; want %v, %v", i, got.CreatedAt, got.UpdatedAt, testNow, e.clock.Now())
		}
	}
}

func TestNilReceivesMailAdmitsNoOne(t *testing.T) {
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{
		Dir:        t.TempDir(),
		Migrations: platformsqlite.EmbeddedMigrations(),
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := projects.NewService(projects.ServiceDeps{Repo: projectssqlite.NewStore(db), Tx: db})
	_, err = svc.SetRecipients(t.Context(), projects.UnassignedID, []string{"ops@example.com"})
	wantInvalid(t, err, projects.FieldRecipients, "ops@example.com")
}

// countingTx is a store.Transactor that counts the Writes it opens.
type countingTx struct {
	inner  store.Transactor
	writes atomic.Int64
}

func (c *countingTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	c.writes.Add(1)
	return c.inner.Write(ctx, fn)
}

// TestInvalidUpdateOpensNoWrite checks that an update whose input is
// already invalid answers from a plain read, never opening a write
// transaction (ADR 0001 §3), with the same precedence as a valid one:
// ErrNotFound, then ErrBuiltin, then *InvalidError.
func TestInvalidUpdateOpensNoWrite(t *testing.T) {
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{
		Dir:        t.TempDir(),
		Migrations: platformsqlite.EmbeddedMigrations(),
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tx := &countingTx{inner: db}
	svc := projects.NewService(projects.ServiceDeps{
		Repo: projectssqlite.NewStore(db), Tx: tx, ReceivesMail: receivesMail,
	})
	ctx := t.Context()
	p, err := svc.Create(ctx, projects.Core{Name: "Orders"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	before := tx.writes.Load()

	if _, err := svc.UpdateCore(ctx, 999, projects.Core{Name: ""}); !errors.Is(err, projects.ErrNotFound) {
		t.Errorf("UpdateCore(999, invalid) = %v, want ErrNotFound", err)
	}
	if _, err := svc.SetRepositories(ctx, projects.UnassignedID, []string{"bad"}); !errors.Is(err,
		projects.ErrBuiltin) {
		t.Errorf("SetRepositories(Unassigned, invalid) = %v, want ErrBuiltin", err)
	}
	_, err = svc.SetRecipients(ctx, projects.UnassignedID, []string{"stranger@example.net"})
	wantInvalid(t, err, projects.FieldRecipients, "stranger@example.net")
	_, err = svc.UpdateCore(ctx, p.ID, projects.Core{Name: "unassigned"})
	wantInvalid(t, err, projects.FieldName, "unassigned")

	if n := tx.writes.Load() - before; n != 0 {
		t.Errorf("invalid updates opened %d writes, want 0", n)
	}
	if _, err := svc.SetRepositories(ctx, p.ID, []string{"acme/orders"}); err != nil {
		t.Fatalf("SetRepositories: %v", err)
	}
	if n := tx.writes.Load() - before; n != 1 {
		t.Errorf("a valid update opened %d writes, want 1", n)
	}
}

// equalProject compares two projects field by field, times with Equal.
func equalProject(a, b projects.Project) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Builtin == b.Builtin &&
		slices.Equal(a.NewRelicApps, b.NewRelicApps) && slices.Equal(a.ResourceGroups, b.ResourceGroups) &&
		slices.Equal(a.Repositories, b.Repositories) && slices.Equal(a.Recipients, b.Recipients) &&
		a.CreatedAt.Equal(b.CreatedAt) && a.UpdatedAt.Equal(b.UpdatedAt)
}

// lookup is one FindOwner call a fake repository saw.
type lookup struct {
	kind projects.ResourceKind
	name string
}

// ownerRepo is a projects.Repository whose FindOwner answers from owners,
// by exact name, and records every call; err, when set, is returned by
// every call instead. Its other methods are not implemented.
type ownerRepo struct {
	projects.Repository
	owners map[string]int64
	err    error
	calls  []lookup
}

func (r *ownerRepo) FindOwner(_ context.Context, kind projects.ResourceKind, name string) (int64, bool, error) {
	r.calls = append(r.calls, lookup{kind: kind, name: name})
	if r.err != nil {
		return 0, false, r.err
	}
	id, ok := r.owners[name]
	return id, ok, nil
}

// numbered returns n names "app-<first>" up to "app-<first+n-1>".
func numbered(first, n int) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, fmt.Sprintf("app-%d", first+i))
	}
	return out
}

// lookups returns a FindOwner call of kind for each name.
func lookups(kind projects.ResourceKind, names []string) []lookup {
	out := make([]lookup, 0, len(names))
	for _, n := range names {
		out = append(out, lookup{kind: kind, name: n})
	}
	return out
}

func TestMatchAlert(t *testing.T) {
	const shop = 7
	long := strings.Repeat("a", projects.MaxMatchNameBytes)
	tests := []struct {
		name      string
		kind      projects.ResourceKind
		names     []string
		wantID    int64
		wantCalls []lookup
	}{
		{
			name:      "first hit decides, trimmed, and stops the lookups",
			kind:      projects.KindNewRelicApp,
			names:     []string{" ", "unknown", "  Checkout-API  ", "rg"},
			wantID:    shop,
			wantCalls: lookups(projects.KindNewRelicApp, []string{"unknown", "Checkout-API"}),
		},
		{
			name:      "kind is passed on",
			kind:      projects.KindResourceGroup,
			names:     []string{"rg-x", "Checkout-API"},
			wantID:    shop,
			wantCalls: lookups(projects.KindResourceGroup, []string{"rg-x", "Checkout-API"}),
		},
		{
			name:   "empty, over 1,024 bytes and invalid UTF-8 make no call",
			kind:   projects.KindNewRelicApp,
			names:  []string{"", " \t\r\n", long + "a", " " + long + "b ", "bad\xffname", "\xc3"},
			wantID: projects.UnassignedID,
		},
		{
			name:      "1,024 bytes after trimming is tried",
			kind:      projects.KindNewRelicApp,
			names:     []string{"  " + long + "\t"},
			wantID:    projects.UnassignedID,
			wantCalls: lookups(projects.KindNewRelicApp, []string{long}),
		},
		{
			name:      "only the first 100 names are tried",
			kind:      projects.KindNewRelicApp,
			names:     numbered(0, 150),
			wantID:    projects.UnassignedID,
			wantCalls: lookups(projects.KindNewRelicApp, numbered(0, projects.MaxMatchNames)),
		},
		{
			name:      "skipped names do not count toward 100",
			kind:      projects.KindNewRelicApp,
			names:     append([]string{"", " ", "\xff"}, numbered(0, 150)...),
			wantID:    projects.UnassignedID,
			wantCalls: lookups(projects.KindNewRelicApp, numbered(0, projects.MaxMatchNames)),
		},
		{
			name:      "an owned name past the first 100 is not tried",
			kind:      projects.KindNewRelicApp,
			names:     append(numbered(0, projects.MaxMatchNames), "Checkout-API"),
			wantID:    projects.UnassignedID,
			wantCalls: lookups(projects.KindNewRelicApp, numbered(0, projects.MaxMatchNames)),
		},
		{
			name:   "nil names",
			kind:   projects.KindNewRelicApp,
			wantID: projects.UnassignedID,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &ownerRepo{owners: map[string]int64{"Checkout-API": shop}}
			svc := projects.NewService(projects.ServiceDeps{Repo: repo})
			id, err := svc.MatchAlert(t.Context(), tt.kind, tt.names)
			if err != nil {
				t.Fatalf("MatchAlert: %v", err)
			}
			if id != tt.wantID {
				t.Errorf("MatchAlert = %d, want %d", id, tt.wantID)
			}
			if !slices.Equal(repo.calls, tt.wantCalls) {
				t.Errorf("FindOwner calls = %+v, want %+v", repo.calls, tt.wantCalls)
			}
		})
	}
}

func TestMatchAlertRepoError(t *testing.T) {
	boom := errors.New("disk I/O error")
	repo := &ownerRepo{err: boom}
	svc := projects.NewService(projects.ServiceDeps{Repo: repo})
	id, err := svc.MatchAlert(t.Context(), projects.KindNewRelicApp, []string{"secret-app", "other-app"})
	if !errors.Is(err, boom) {
		t.Fatalf("MatchAlert = %d, %v, want an error wrapping %v", id, err, boom)
	}
	if strings.Contains(err.Error(), "secret-app") {
		t.Errorf("error text %q holds a resource name", err)
	}
	if len(repo.calls) != 1 {
		t.Errorf("FindOwner called %d times, want 1", len(repo.calls))
	}
}
