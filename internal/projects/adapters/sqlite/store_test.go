package sqlite

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// testNow is the "now" of these tests, on a whole millisecond so it
// survives the round trip through Unix ms.
var testNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// openStore opens a database with the embedded migrations in a temp dir
// and returns it with a store on it.
func openStore(t *testing.T) (*platformsqlite.DB, *Store) {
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
	return db, NewStore(db)
}

// write runs fn in its own Write and returns the Write's error.
func write(t *testing.T, db *platformsqlite.DB, fn func(ctx context.Context) error) error {
	t.Helper()
	return db.Write(t.Context(), fn)
}

// insert stores c at at and returns its id, failing the test on error.
func insert(t *testing.T, db *platformsqlite.DB, st *Store, c projects.Core, at time.Time) int64 {
	t.Helper()
	var id int64
	err := write(t, db, func(ctx context.Context) error {
		var err error
		id, err = st.Insert(ctx, c, at)
		return err
	})
	if err != nil {
		t.Fatalf("Insert %q: %v", c.Name, err)
	}
	return id
}

// get reads project id, failing the test when it is missing.
func get(t *testing.T, st *Store, id int64) projects.Project {
	t.Helper()
	p, ok, err := st.Get(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("Get(%d) = %v, %v", id, ok, err)
	}
	return p
}

// execSQL runs one raw statement in its own Write.
func execSQL(t *testing.T, db *platformsqlite.DB, query string, args ...any) error {
	t.Helper()
	return write(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, query, args...)
		return err
	})
}

// count returns the number of rows of table.
func count(t *testing.T, db *platformsqlite.DB, table string) int {
	t.Helper()
	var n int
	if err := db.Reader().QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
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

func TestMigrationSeedsUnassigned(t *testing.T) {
	_, st := openStore(t)
	p := get(t, st, projects.UnassignedID)
	if p.Name != projects.UnassignedName || !p.Builtin {
		t.Errorf("project 1 = %q builtin %v, want Unassigned builtin", p.Name, p.Builtin)
	}
	if !p.CreatedAt.Equal(time.UnixMilli(0)) || !p.UpdatedAt.Equal(time.UnixMilli(0)) {
		t.Errorf("times = %v, %v, want Unix 0", p.CreatedAt, p.UpdatedAt)
	}
	for name, l := range map[string][]string{
		"apps": p.NewRelicApps, "groups": p.ResourceGroups, "repos": p.Repositories, "recipients": p.Recipients,
	} {
		if l == nil || len(l) != 0 {
			t.Errorf("%s = %#v, want empty and not nil", name, l)
		}
	}
	if _, ok, err := st.Get(t.Context(), 999); ok || err != nil {
		t.Errorf("Get(999) = %v, %v, want false, nil", ok, err)
	}
}

func TestInsertGetAndUpdate(t *testing.T) {
	db, st := openStore(t)
	id := insert(t, db, st, projects.Core{
		Name:           "Orders",
		NewRelicApps:   []string{"orders-api", "Billing Worker", "äpp"},
		ResourceGroups: []string{"rg-orders", "RG-Shared"},
	}, testNow)
	if id <= projects.UnassignedID {
		t.Fatalf("id = %d, want above %d", id, projects.UnassignedID)
	}
	p := get(t, st, id)
	if p.Name != "Orders" || p.Builtin {
		t.Errorf("project = %q builtin %v", p.Name, p.Builtin)
	}
	if want := []string{"orders-api", "Billing Worker", "äpp"}; !slices.Equal(p.NewRelicApps, want) {
		t.Errorf("NewRelicApps = %#v, want %#v (saved order)", p.NewRelicApps, want)
	}
	if want := []string{"rg-orders", "RG-Shared"}; !slices.Equal(p.ResourceGroups, want) {
		t.Errorf("ResourceGroups = %#v, want %#v", p.ResourceGroups, want)
	}
	if !p.CreatedAt.Equal(testNow) || !p.UpdatedAt.Equal(testNow) {
		t.Errorf("times = %v, %v, want %v", p.CreatedAt, p.UpdatedAt, testNow)
	}

	// Each write replaces its section and moves UpdatedAt only.
	later := testNow.Add(time.Hour)
	err := write(t, db, func(ctx context.Context) error {
		return st.UpdateCore(ctx, id, projects.Core{Name: "Orders EU", NewRelicApps: []string{"ORDERS-API"}}, later)
	})
	if err != nil {
		t.Fatalf("UpdateCore: %v", err)
	}
	p = get(t, st, id)
	if p.Name != "Orders EU" || !slices.Equal(p.NewRelicApps, []string{"ORDERS-API"}) || len(p.ResourceGroups) != 0 {
		t.Errorf("after UpdateCore = %+v", p)
	}
	if !p.CreatedAt.Equal(testNow) || !p.UpdatedAt.Equal(later) {
		t.Errorf("times = %v, %v, want %v, %v", p.CreatedAt, p.UpdatedAt, testNow, later)
	}

	evenLater := later.Add(time.Minute)
	err = write(t, db, func(ctx context.Context) error {
		if err := st.SetRepositories(ctx, id, []string{"acme/orders", "acme/billing"}, later); err != nil {
			return err
		}
		return st.SetRecipients(ctx, id, []string{"ops@example.com"}, evenLater)
	})
	if err != nil {
		t.Fatalf("Set: %v", err)
	}
	p = get(t, st, id)
	if !slices.Equal(p.Repositories, []string{"acme/orders", "acme/billing"}) ||
		!slices.Equal(p.Recipients, []string{"ops@example.com"}) {
		t.Errorf("lists = %#v, %#v", p.Repositories, p.Recipients)
	}
	if !p.UpdatedAt.Equal(evenLater) || p.Name != "Orders EU" || len(p.NewRelicApps) != 1 {
		t.Errorf("after Set = %+v", p)
	}

	err = write(t, db, func(ctx context.Context) error {
		return st.SetRepositories(ctx, id, nil, evenLater)
	})
	if err != nil {
		t.Fatalf("SetRepositories(nil): %v", err)
	}
	if p := get(t, st, id); len(p.Repositories) != 0 || len(p.Recipients) != 1 {
		t.Errorf("after clearing repositories = %#v, %#v", p.Repositories, p.Recipients)
	}
}

func TestListOrderAndCounts(t *testing.T) {
	db, st := openStore(t)
	beta := insert(t, db, st, projects.Core{Name: "beta", NewRelicApps: []string{"b1", "b2"}}, testNow)
	alpha := insert(t, db, st, projects.Core{Name: "Alpha", ResourceGroups: []string{"rg-a"}}, testNow)
	gamma := insert(t, db, st, projects.Core{Name: "gamma"}, testNow)
	err := write(t, db, func(ctx context.Context) error {
		if err := st.SetRepositories(ctx, alpha, []string{"acme/a", "acme/b", "acme/c"}, testNow); err != nil {
			return err
		}
		if err := st.SetRecipients(ctx, projects.UnassignedID, []string{"ops@example.com"}, testNow); err != nil {
			return err
		}
		return st.SetRecipients(ctx, beta, []string{"ops@example.com", "dev@example.com"}, testNow)
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := st.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := []projects.Summary{
		{ID: projects.UnassignedID, Name: "Unassigned", Builtin: true, Recipients: 1},
		{ID: alpha, Name: "Alpha", ResourceGroups: 1, Repositories: 3},
		{ID: beta, Name: "beta", NewRelicApps: 2, Recipients: 2},
		{ID: gamma, Name: "gamma"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("List =\n%+v\nwant\n%+v", got, want)
	}
}

// insertInvestigation stores one investigation of project with raw SQL,
// as the investigations store of UC-13 would; n makes its dedupe key
// unique.
func insertInvestigation(t *testing.T, db *platformsqlite.DB, project int64, n int) {
	t.Helper()
	err := execSQL(t, db, `INSERT INTO investigations
		(project_id, source, dedupe_key, severity, title, incident_ref, opened_at, last_event_at)
		VALUES (?, 'newrelic', printf('%064d', ?), 'high', 'High error rate', 'ref', 0, 0)`, project, n)
	if err != nil {
		t.Fatalf("insert investigation of project %d: %v", project, err)
	}
}

func TestListAlertCount(t *testing.T) {
	db, st := openStore(t)
	shop := insert(t, db, st, projects.Core{Name: "Shop"}, testNow)
	quiet := insert(t, db, st, projects.Core{Name: "Quiet"}, testNow)
	insertInvestigation(t, db, projects.UnassignedID, 1)
	insertInvestigation(t, db, projects.UnassignedID, 2)
	insertInvestigation(t, db, shop, 3)

	got, err := st.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := []projects.Summary{
		{ID: projects.UnassignedID, Name: "Unassigned", Builtin: true, AlertCount: 2},
		{ID: quiet, Name: "Quiet"},
		{ID: shop, Name: "Shop", AlertCount: 1},
	}
	if !slices.Equal(got, want) {
		t.Errorf("List =\n%+v\nwant\n%+v", got, want)
	}
}

func TestFindOwner(t *testing.T) {
	db, st := openStore(t)
	shop := insert(t, db, st, projects.Core{
		Name: "Shop", NewRelicApps: []string{"checkout-api"}, ResourceGroups: []string{"rg-shop"},
	}, testNow)

	tests := []struct {
		name   string
		kind   projects.ResourceKind
		value  string
		wantID int64
		wantOK bool
	}{
		{name: "app in another ASCII case", kind: projects.KindNewRelicApp, value: "CHECKOUT-API", wantID: shop, wantOK: true},
		{name: "resource group", kind: projects.KindResourceGroup, value: "rg-shop", wantID: shop, wantOK: true},
		{name: "group name as an app", kind: projects.KindNewRelicApp, value: "rg-shop"},
		{name: "app name as a group", kind: projects.KindResourceGroup, value: "checkout-api"},
		{name: "unknown app", kind: projects.KindNewRelicApp, value: "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, ok, err := st.FindOwner(t.Context(), tt.kind, tt.value)
			if err != nil {
				t.Fatalf("FindOwner: %v", err)
			}
			if id != tt.wantID || ok != tt.wantOK {
				t.Errorf("FindOwner(%d, %q) = %d, %v, want %d, %v", tt.kind, tt.value, id, ok, tt.wantID, tt.wantOK)
			}
		})
	}

	t.Run("unknown kind", func(t *testing.T) {
		if _, ok, err := st.FindOwner(t.Context(), projects.ResourceKind(9), "x"); err == nil || ok {
			t.Errorf("FindOwner(9) = %v, %v, want an error", ok, err)
		}
	})

	t.Run("one lookup on the unique name index", func(t *testing.T) {
		for _, l := range []list{newRelicApps, resourceGroups} {
			rows, err := db.Reader().QueryContext(t.Context(),
				"EXPLAIN QUERY PLAN SELECT project_id FROM "+l.table+" WHERE "+l.column+" = ?", "x")
			if err != nil {
				t.Fatal(err)
			}
			var plan []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				plan = append(plan, detail)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				t.Fatal(err)
			}
			want := "SEARCH " + l.table + " USING INDEX " + l.table + "_name (name=?)"
			if !slices.Equal(plan, []string{want}) {
				t.Errorf("plan = %q, want %q", plan, want)
			}
		}
	})

	t.Run("inside a Write sees its uncommitted rows", func(t *testing.T) {
		var (
			newID, found int64
			ok           bool
		)
		err := write(t, db, func(ctx context.Context) error {
			var err error
			newID, err = st.Insert(ctx, projects.Core{Name: "Cart", NewRelicApps: []string{"cart-api"}}, testNow)
			if err != nil {
				return err
			}
			found, ok, err = st.FindOwner(ctx, projects.KindNewRelicApp, "cart-api")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if !ok || found != newID {
			t.Errorf("FindOwner in the Write = %d, %v, want %d, true", found, ok, newID)
		}
	})
}

func TestDuplicateAcrossProjects(t *testing.T) {
	db, st := openStore(t)
	a := insert(t, db, st, projects.Core{
		Name: "Orders", NewRelicApps: []string{"App", "Ä"}, ResourceGroups: []string{"RG-Orders"},
	}, testNow)

	// Another project's name in another ASCII case: refused, naming it.
	err := write(t, db, func(ctx context.Context) error {
		_, err := st.Insert(ctx, projects.Core{Name: "Billing", NewRelicApps: []string{"other", "app"}}, testNow)
		return err
	})
	wantDuplicate(t, err, projects.FieldNewRelicApps, "app", "Orders")
	err = write(t, db, func(ctx context.Context) error {
		_, err := st.Insert(ctx, projects.Core{Name: "Billing", ResourceGroups: []string{"rg-orders"}}, testNow)
		return err
	})
	wantDuplicate(t, err, projects.FieldResourceGroups, "rg-orders", "Orders")
	err = write(t, db, func(ctx context.Context) error {
		_, err := st.Insert(ctx, projects.Core{Name: "ORDERS"}, testNow)
		return err
	})
	wantDuplicate(t, err, projects.FieldName, "ORDERS", "Orders")
	if n := count(t, db, "projects"); n != 2 {
		t.Errorf("projects = %d, want 2 (failed inserts rolled back)", n)
	}

	// Non-ASCII case is a different name.
	b := insert(t, db, st, projects.Core{Name: "Billing", NewRelicApps: []string{"ä"}}, testNow)

	// UpdateCore: another project's names are refused, the project's own
	// in another case are not.
	err = write(t, db, func(ctx context.Context) error {
		return st.UpdateCore(ctx, b, projects.Core{Name: "Billing", NewRelicApps: []string{"APP"}}, testNow)
	})
	wantDuplicate(t, err, projects.FieldNewRelicApps, "APP", "Orders")
	err = write(t, db, func(ctx context.Context) error {
		return st.UpdateCore(ctx, b, projects.Core{Name: "orders"}, testNow)
	})
	wantDuplicate(t, err, projects.FieldName, "orders", "Orders")
	err = write(t, db, func(ctx context.Context) error {
		return st.UpdateCore(ctx, a, projects.Core{
			Name: "ORDERS", NewRelicApps: []string{"APP"}, ResourceGroups: []string{"rg-orders"},
		}, testNow)
	})
	if err != nil {
		t.Fatalf("UpdateCore of own names: %v", err)
	}

	// Repositories and recipients are unique per project only.
	err = write(t, db, func(ctx context.Context) error {
		for _, id := range []int64{a, b} {
			if err := st.SetRepositories(ctx, id, []string{"acme/shared"}, testNow); err != nil {
				return err
			}
			if err := st.SetRecipients(ctx, id, []string{"ops@example.com"}, testNow); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("shared repository and recipient: %v", err)
	}
}

func TestWritesToUnknownProject(t *testing.T) {
	db, st := openStore(t)
	writes := map[string]func(ctx context.Context) error{
		"UpdateCore": func(ctx context.Context) error {
			return st.UpdateCore(ctx, 999, projects.Core{Name: "X"}, testNow)
		},
		"SetRepositories": func(ctx context.Context) error {
			return st.SetRepositories(ctx, 999, []string{"acme/x"}, testNow)
		},
		"SetRecipients": func(ctx context.Context) error {
			return st.SetRecipients(ctx, 999, []string{"ops@example.com"}, testNow)
		},
	}
	for name, fn := range writes {
		if err := write(t, db, fn); !errors.Is(err, projects.ErrNotFound) {
			t.Errorf("%s = %v, want ErrNotFound", name, err)
		}
	}
}

func TestWritesNeedTxAndTime(t *testing.T) {
	db, st := openStore(t)
	if _, err := st.Insert(t.Context(), projects.Core{Name: "X"}, testNow); !errors.Is(err, store.ErrNoWriteTx) {
		t.Errorf("Insert outside Write = %v, want ErrNoWriteTx", err)
	}
	zero := map[string]func(ctx context.Context) error{
		"Insert": func(ctx context.Context) error {
			_, err := st.Insert(ctx, projects.Core{Name: "X"}, time.Time{})
			return err
		},
		"UpdateCore": func(ctx context.Context) error {
			return st.UpdateCore(ctx, projects.UnassignedID, projects.Core{Name: "X"}, time.Time{})
		},
		"SetRepositories": func(ctx context.Context) error {
			return st.SetRepositories(ctx, projects.UnassignedID, nil, time.Time{})
		},
		"SetRecipients": func(ctx context.Context) error {
			return st.SetRecipients(ctx, projects.UnassignedID, nil, time.Time{})
		},
	}
	for name, fn := range zero {
		if err := write(t, db, fn); err == nil {
			t.Errorf("%s with a zero time succeeded", name)
		}
	}
}

func TestSchema(t *testing.T) {
	db, st := openStore(t)
	id := insert(t, db, st, projects.Core{
		Name: "Orders", NewRelicApps: []string{"app"}, ResourceGroups: []string{"rg-orders"},
	}, testNow)
	err := write(t, db, func(ctx context.Context) error {
		if err := st.SetRepositories(ctx, id, []string{"acme/orders"}, testNow); err != nil {
			return err
		}
		return st.SetRecipients(ctx, id, []string{"ops@example.com"}, testNow)
	})
	if err != nil {
		t.Fatal(err)
	}

	refused := map[string]string{
		"second builtin":   "INSERT INTO projects (name, builtin, created_at, updated_at) VALUES ('X', 1, 0, 0)",
		"Unassigned unset": "UPDATE projects SET builtin = 0 WHERE id = 1",
		"empty name":       "INSERT INTO projects (name, builtin, created_at, updated_at) VALUES ('', 0, 0, 0)",
		"NUL in name":      "INSERT INTO projects (name, builtin, created_at, updated_at) VALUES ('a' || char(0) || 'b', 0, 0, 0)",
		"name case":        "INSERT INTO projects (name, builtin, created_at, updated_at) VALUES ('ORDERS', 0, 0, 0)",
		"app case":         "INSERT INTO project_newrelic_apps (project_id, name) VALUES (1, 'APP')",
		"group too long":   "INSERT INTO project_resource_groups (project_id, name) VALUES (1, printf('%.91c', 'a'))",
		"repo charset":     "INSERT INTO project_repositories (project_id, repo) VALUES (1, 'acme/or ders')",
		"repo twice":       "INSERT INTO project_repositories (project_id, repo) VALUES (2, 'acme/orders')",
		"recipient twice":  "INSERT INTO project_recipients (project_id, email) VALUES (2, 'ops@example.com')",
		"unknown project":  "INSERT INTO project_recipients (project_id, email) VALUES (999, 'ops@example.com')",
	}
	for name, q := range refused {
		if err := execSQL(t, db, q); err == nil {
			t.Errorf("%s: statement succeeded, want a constraint error", name)
		}
	}

	// Children cascade on delete.
	if err := execSQL(t, db, "DELETE FROM projects WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{
		"project_newrelic_apps", "project_resource_groups", "project_repositories", "project_recipients",
	} {
		if n := count(t, db, table); n != 0 {
			t.Errorf("%s has %d rows after the delete, want 0", table, n)
		}
	}
}
