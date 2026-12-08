package sqlite

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	invsqlite "github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/azure"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/newrelic"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
	projsqlite "github.com/daniel-vuky/ops-copilot/internal/projects/adapters/sqlite"
)

// These tests run Ingest on the real stores and parsers: the
// investigations, projects and monitoring SQLite adapters on one database
// with the embedded migrations, and the New Relic and Azure parsers on the
// fixtures of their testdata.

// fixedClock is a clock.Clock that always answers testNow.
type fixedClock struct{}

func (fixedClock) Now() time.Time { return testNow }

// ingestEnv is a monitoring Service wired for Ingest on a real database.
type ingestEnv struct {
	db    *platformsqlite.DB
	svc   *monitoring.Service
	inv   *invsqlite.Store
	projs *projects.Service
}

func newIngestEnv(t *testing.T) *ingestEnv {
	t.Helper()
	db, store := openStore(t)
	e := &ingestEnv{
		db:  db,
		inv: invsqlite.NewStore(db),
		projs: projects.NewService(projects.ServiceDeps{
			Repo:  projsqlite.NewStore(db),
			Tx:    db,
			Clock: fixedClock{},
		}),
	}
	e.svc = monitoring.NewService(monitoring.ServiceDeps{
		Repo:           store,
		Tx:             db,
		Clock:          fixedClock{},
		Logger:         slog.New(slog.DiscardHandler),
		Investigations: e.inv,
		Projects:       e.projs,
		Parsers: map[monitoring.Source]monitoring.Parser{
			monitoring.SourceNewRelic: newrelic.Parse,
			monitoring.SourceAzure:    azure.Parse,
		},
	})
	return e
}

// ingest runs Ingest and fails the test on error.
func (e *ingestEnv) ingest(t *testing.T, src monitoring.Source, raw []byte) monitoring.Result {
	t.Helper()
	res, err := e.svc.Ingest(t.Context(), src, raw)
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	return res
}

// get returns investigation id, failing the test when there is none.
func (e *ingestEnv) get(t *testing.T, id int64) investigations.Investigation {
	t.Helper()
	inv, ok, err := e.inv.Get(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("Get(%d) = %v, %v", id, ok, err)
	}
	return inv
}

// count runs a count query on the reader pool.
func (e *ingestEnv) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.Reader().QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// fixture reads a payload fixture of src's parser.
func fixture(t *testing.T, src monitoring.Source, name string) []byte {
	t.Helper()
	raw, err := fs.ReadFile(os.DirFS(filepath.Join("..", string(src), "testdata")), name)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	return raw
}

// withMembers returns the New Relic fixture activated.json with members
// set from m.
func withMembers(t *testing.T, m map[string]any) []byte {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(fixture(t, monitoring.SourceNewRelic, "activated.json"), &body); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	for k, v := range m {
		body[k] = v
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	return raw
}

func TestIngestConcurrentSameKey(t *testing.T) {
	e := newIngestEnv(t)
	raw := fixture(t, monitoring.SourceNewRelic, "activated.json")

	const n = 8
	results := make([]monitoring.Result, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			results[i], errs[i] = e.svc.Ingest(context.WithoutCancel(t.Context()), monitoring.SourceNewRelic, raw)
		})
	}
	wg.Wait()

	outcomes := map[monitoring.Outcome]int{}
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("Ingest %d: %v", i, errs[i])
		}
		outcomes[results[i].Outcome]++
	}
	if outcomes[monitoring.OutcomeOpened] != 1 || outcomes[monitoring.OutcomeAttached] != n-1 {
		t.Errorf("outcomes = %v, want 1 opened and %d attached", outcomes, n-1)
	}
	if got := e.count(t, "SELECT count(*) FROM investigations"); got != 1 {
		t.Errorf("investigations = %d, want 1", got)
	}
	if got := e.count(t, "SELECT count(*) FROM alert_events"); got != n {
		t.Errorf("alert_events = %d, want %d", got, n)
	}
}

func TestIngestTwoGUIDIDs(t *testing.T) {
	e := newIngestEnv(t)

	dashed := []string{"3a5c7e9b-1d2f-4a6b-8c0d-2e4f6a8b0c1d", "7b9d1f3a-5c6e-4b8d-9e1f-3a5b7c9d1e2f"}
	for _, id := range dashed {
		res := e.ingest(t, monitoring.SourceNewRelic, withMembers(t, map[string]any{"id": id}))
		if res.Outcome != monitoring.OutcomeOpened {
			t.Fatalf("dashed %s: outcome %s, want opened", id, res.Outcome)
		}
		if got := e.get(t, res.InvestigationID).IncidentRef; got != id {
			t.Errorf("incident_ref = %q, want %q", got, id)
		}
	}

	dashless := []string{"3a5c7e9b1d2f4a6b8c0d2e4f6a8b0c1d", "7b9d1f3a5c6e4b8d9e1f3a5b7c9d1e2f"}
	var refs []string
	for _, id := range dashless {
		res := e.ingest(t, monitoring.SourceNewRelic, withMembers(t, map[string]any{"id": id}))
		if res.Outcome != monitoring.OutcomeOpened {
			t.Fatalf("dashless %s: outcome %s, want opened", id, res.Outcome)
		}
		refs = append(refs, e.get(t, res.InvestigationID).IncidentRef)
	}
	if refs[0] != refs[1] || !strings.HasPrefix(refs[0], "[REDACTED:") {
		t.Errorf("incident_refs = %q, want the same redaction marker", refs)
	}
	if got := e.count(t, "SELECT count(*) FROM investigations"); got != 4 {
		t.Errorf("investigations = %d, want 4", got)
	}
}

func TestIngestMultiProject(t *testing.T) {
	e := newIngestEnv(t)
	for _, c := range []projects.Core{
		{Name: "A", NewRelicApps: []string{"app-a"}, ResourceGroups: []string{"rg-a"}},
		{Name: "B", NewRelicApps: []string{"app-b"}, ResourceGroups: []string{"rg-b"}},
	} {
		if _, err := e.projs.Create(t.Context(), c); err != nil {
			t.Fatalf("Create %s: %v", c.Name, err)
		}
	}
	list, err := e.projs.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var projectB int64
	for _, p := range list {
		if p.Name == "B" {
			projectB = p.ID
		}
	}

	tests := []struct {
		src     monitoring.Source
		fixture string
	}{
		{src: monitoring.SourceNewRelic, fixture: "multi_entity.json"},
		{src: monitoring.SourceAzure, fixture: "multi_target.json"},
	}
	for _, tt := range tests {
		t.Run(string(tt.src), func(t *testing.T) {
			res := e.ingest(t, tt.src, fixture(t, tt.src, tt.fixture))
			if res.Outcome != monitoring.OutcomeOpened {
				t.Fatalf("outcome %s, want opened", res.Outcome)
			}
			if got := e.get(t, res.InvestigationID).ProjectID; got != projectB {
				t.Errorf("project = %d, want B (%d)", got, projectB)
			}
		})
	}
}

func TestIngestUnassignedCount(t *testing.T) {
	e := newIngestEnv(t)

	res := e.ingest(t, monitoring.SourceNewRelic, fixture(t, monitoring.SourceNewRelic, "activated.json"))

	if got := e.get(t, res.InvestigationID).ProjectID; got != projects.UnassignedID {
		t.Errorf("project = %d, want Unassigned", got)
	}
	list, err := e.projs.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) == 0 || list[0].ID != projects.UnassignedID || list[0].AlertCount != 1 {
		t.Errorf("List = %+v, want Unassigned first with 1 alert", list)
	}
}

func TestIngestControlCharsStored(t *testing.T) {
	e := newIngestEnv(t)
	raw := withMembers(t, map[string]any{
		"id":    "inc\u0000\u0085\u20281",
		"title": "a\u0000b\u0085c\u2028d",
	})

	res := e.ingest(t, monitoring.SourceNewRelic, raw)

	inv := e.get(t, res.InvestigationID)
	if inv.Title != "a b c d" {
		t.Errorf("title = %q, want %q", inv.Title, "a b c d")
	}
	if inv.IncidentRef != "inc   1" {
		t.Errorf("incident_ref = %q, want %q", inv.IncidentRef, "inc   1")
	}
}

func TestIngestPayloadFiltered(t *testing.T) {
	e := newIngestEnv(t)
	raw := withMembers(t, map[string]any{"description": "password=hunter2"})

	res := e.ingest(t, monitoring.SourceNewRelic, raw)

	var payload string
	err := e.db.Reader().QueryRowContext(t.Context(),
		"SELECT payload FROM alert_events WHERE investigation_id = ?", res.InvestigationID).Scan(&payload)
	if err != nil {
		t.Fatalf("read payload: %v", err)
	}
	if strings.Contains(payload, "hunter2") || !strings.Contains(payload, "[REDACTED:secret]") {
		t.Errorf("payload = %s, want the secret redacted", payload)
	}
}
