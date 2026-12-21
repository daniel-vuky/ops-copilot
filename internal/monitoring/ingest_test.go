package monitoring_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/newrelic"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// fakeRepo is an investigations.Repository that records its calls. Ingest
// calls it from one goroutine, so it needs no lock.
type fakeRepo struct {
	// found is what FindRecent returns, when hasFound is set.
	found    investigations.Investigation
	hasFound bool
	// err is returned by every method when set.
	err error
	// openErr and attachErr are returned by Open and Attach when set.
	openErr, attachErr error
	// nextID is the id Open returns; the first event id it returns is
	// nextID * 10.
	nextID int64

	finds    []findCall
	opened   []openCall
	attached []attachCall
}

type findCall struct {
	key   string
	since time.Time
}

type openCall struct {
	inv   investigations.Investigation
	first investigations.Event
}

type attachCall struct {
	id int64
	ev investigations.Event
}

func (r *fakeRepo) FindRecent(_ context.Context, key string, since time.Time) (investigations.Investigation, bool, error) {
	r.finds = append(r.finds, findCall{key: key, since: since})
	if r.err != nil {
		return investigations.Investigation{}, false, r.err
	}
	return r.found, r.hasFound, nil
}

func (r *fakeRepo) Open(_ context.Context, inv investigations.Investigation, first investigations.Event) (id, firstEventID int64, err error) {
	r.opened = append(r.opened, openCall{inv: inv, first: first})
	if err := cmp.Or(r.openErr, r.err); err != nil {
		return 0, 0, err
	}
	return r.nextID, r.nextID * 10, nil
}

func (r *fakeRepo) Attach(_ context.Context, id int64, ev investigations.Event) error {
	r.attached = append(r.attached, attachCall{id: id, ev: ev})
	return cmp.Or(r.attachErr, r.err)
}

func (r *fakeRepo) Get(context.Context, int64) (investigations.Investigation, bool, error) {
	return investigations.Investigation{}, false, errors.New("fakeRepo: Get not expected")
}

// writes counts the repository's write calls.
func (r *fakeRepo) writes() int {
	return len(r.opened) + len(r.attached)
}

// fakeMatcher is a monitoring.AlertMatcher that records its calls.
type fakeMatcher struct {
	id    int64
	err   error
	calls []matchCall
}

type matchCall struct {
	kind  projects.ResourceKind
	names []string
}

func (m *fakeMatcher) MatchAlert(_ context.Context, kind projects.ResourceKind, names []string) (int64, error) {
	m.calls = append(m.calls, matchCall{kind: kind, names: names})
	return m.id, m.err
}

// fakeTx is a store.Transactor that runs fn in place, after before. It
// records the Write's steps in log, and counts the Writes whose fn failed,
// which a real Transactor rolls back.
type fakeTx struct {
	before func()
	calls  int
	// active is set while fn runs.
	active bool
	// rollbacks counts the Writes whose fn returned an error.
	rollbacks int
	// log records "begin", "commit" and "rollback", shared with fakeRuns.
	log *[]string
}

func (tx *fakeTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	tx.calls++
	if tx.before != nil {
		tx.before()
	}
	tx.record("begin")
	tx.active = true
	err := fn(ctx)
	tx.active = false
	if err != nil {
		tx.rollbacks++
		tx.record("rollback")
		return err
	}
	tx.record("commit")
	return nil
}

func (tx *fakeTx) record(step string) {
	if tx.log != nil {
		*tx.log = append(*tx.log, step)
	}
}

// fakeRuns is a monitoring.RunQueuer that records its calls, and whether
// each ran inside the fake Write.
type fakeRuns struct {
	tx  *fakeTx
	err error

	queued  []queueCall
	created []investigations.Run
}

type queueCall struct {
	inv          investigations.Investigation
	firstEventID int64
	inWrite      bool
}

func (r *fakeRuns) QueueFirstRun(_ context.Context, inv investigations.Investigation, firstEventID int64) (investigations.Run, error) {
	r.queued = append(r.queued, queueCall{inv: inv, firstEventID: firstEventID, inWrite: r.tx.active})
	r.tx.record("queue")
	if r.err != nil {
		return investigations.Run{}, r.err
	}
	return investigations.Run{ID: 77, InvestigationID: inv.ID, Number: 1, AlertEventID: firstEventID,
		Origin: investigations.OriginAlert, State: investigations.RunQueued, JobID: 88}, nil
}

func (r *fakeRuns) Created(_ context.Context, run investigations.Run) {
	r.created = append(r.created, run)
	r.tx.record("created")
}

// fakePayload is the payload fakeParse reads.
type fakePayload struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	State     string   `json:"state"`
	Severity  string   `json:"severity"`
	Resources []string `json:"resources,omitempty"`
}

// fakeParse is a monitoring.Parser of fakePayload. Like the real parsers,
// it reads the filtered bytes as well as the raw ones.
func fakeParse(raw []byte) (monitoring.Alert, error) {
	var p fakePayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return monitoring.Alert{}, &monitoring.InvalidPayloadError{Member: "body"}
	}
	return monitoring.Alert{
		IncidentID: p.ID,
		Severity:   monitoring.Severity(p.Severity),
		State:      monitoring.State(p.State),
		Title:      p.Title,
		Resources:  p.Resources,
	}, nil
}

// ingestEnv is a Service on fakes, with a fake clock at testNow and its
// log lines captured as JSON by logging.New.
type ingestEnv struct {
	svc   *monitoring.Service
	repo  *fakeRepo
	match *fakeMatcher
	tx    *fakeTx
	runs  *fakeRuns
	steps []string
	clock *fakeClock
	logs  *syncBuffer
}

// newIngestEnv builds an ingestEnv whose sources both parse with parse.
func newIngestEnv(t *testing.T, parse monitoring.Parser) *ingestEnv {
	t.Helper()
	e := &ingestEnv{
		repo:  &fakeRepo{nextID: 1001},
		match: &fakeMatcher{id: 7},
		clock: &fakeClock{now: testNow},
		logs:  &syncBuffer{},
	}
	e.tx = &fakeTx{log: &e.steps}
	e.runs = &fakeRuns{tx: e.tx}
	e.svc = monitoring.NewService(e.deps(parse))
	return e
}

// deps returns the ServiceDeps of e, both sources parsing with parse.
func (e *ingestEnv) deps(parse monitoring.Parser) monitoring.ServiceDeps {
	return monitoring.ServiceDeps{
		Tx:             e.tx,
		Clock:          e.clock,
		Logger:         logging.New(e.logs, slog.LevelDebug),
		Investigations: e.repo,
		Projects:       e.match,
		Runs:           e.runs,
		Parsers: map[monitoring.Source]monitoring.Parser{
			monitoring.SourceNewRelic: parse,
			monitoring.SourceAzure:    parse,
		},
	}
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

// opened returns the one Open call, failing the test unless there is
// exactly one.
func (e *ingestEnv) opened(t *testing.T) openCall {
	t.Helper()
	if len(e.repo.opened) != 1 {
		t.Fatalf("Open called %d times, want 1", len(e.repo.opened))
	}
	return e.repo.opened[0]
}

// logLines returns the captured log records, one decoded JSON object per
// line.
func (e *ingestEnv) logLines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(e.logs.String()) {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not one JSON object: %v", err)
		}
		out = append(out, rec)
	}
	return out
}

// oneLogLine returns the one captured record, failing the test unless
// there is exactly one.
func (e *ingestEnv) oneLogLine(t *testing.T) map[string]any {
	t.Helper()
	lines := e.logLines(t)
	if len(lines) != 1 {
		t.Fatalf("got %d log lines, want 1:\n%s", len(lines), e.logs.String())
	}
	return lines[0]
}

// fakeBody returns a fakePayload body of severity high.
func fakeBody(t *testing.T, id, title string, state monitoring.State, resources ...string) []byte {
	t.Helper()
	raw, err := json.Marshal(fakePayload{
		ID:        id,
		Title:     title,
		State:     string(state),
		Severity:  string(monitoring.SeverityHigh),
		Resources: resources,
	})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	return raw
}

// newRelicBody returns a New Relic payload with id, title and state, of
// priority HIGH and one impacted entity. Extra members are added from
// extra.
func newRelicBody(t *testing.T, id, title, state string, extra map[string]any) []byte {
	t.Helper()
	body := map[string]any{
		"id":               id,
		"title":            title,
		"priority":         "HIGH",
		"state":            state,
		"impactedEntities": []string{"checkout-api"},
	}
	for k, v := range extra {
		body[k] = v
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	return raw
}

// readFixture reads a New Relic fixture of Task 4.
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := fs.ReadFile(os.DirFS(filepath.Join("adapters", "newrelic", "testdata")), name)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	return raw
}

// keyOf is hex(SHA-256(src + "\x00" + id)) (ADR 0015 §8).
func keyOf(src monitoring.Source, id string) string {
	sum := sha256.Sum256([]byte(string(src) + "\x00" + id))
	return hex.EncodeToString(sum[:])
}

// filtered is secretfilter.JSON(raw) with zero Options.
func filtered(t *testing.T, raw []byte) []byte {
	t.Helper()
	out, err := secretfilter.JSON(raw, secretfilter.Options{})
	if err != nil {
		t.Fatalf("secretfilter.JSON: %v", err)
	}
	return out
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func TestIngestOpens(t *testing.T) {
	tests := []struct {
		name string
		src  monitoring.Source
		kind projects.ResourceKind
	}{
		{name: "new relic", src: monitoring.SourceNewRelic, kind: projects.KindNewRelicApp},
		{name: "azure", src: monitoring.SourceAzure, kind: projects.KindResourceGroup},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newIngestEnv(t, fakeParse)
			raw := fakeBody(t, "inc-1", "Disk full", monitoring.StateFiring, "app-x", "app-y")

			res := e.ingest(t, tt.src, raw)

			if want := (monitoring.Result{Outcome: monitoring.OutcomeOpened, InvestigationID: 1001}); res != want {
				t.Errorf("Result = %+v, want %+v", res, want)
			}
			if e.tx.calls != 1 {
				t.Errorf("Write called %d times, want 1", e.tx.calls)
			}
			if len(e.match.calls) != 1 {
				t.Fatalf("MatchAlert called %d times, want 1", len(e.match.calls))
			}
			if c := e.match.calls[0]; c.kind != tt.kind || !slices.Equal(c.names, []string{"app-x", "app-y"}) {
				t.Errorf("MatchAlert(%v, %q), want (%v, [app-x app-y])", c.kind, c.names, tt.kind)
			}
			key := keyOf(tt.src, "inc-1")
			if len(e.repo.finds) != 1 || e.repo.finds[0].key != key ||
				!e.repo.finds[0].since.Equal(testNow.Add(-24*time.Hour)) {
				t.Errorf("FindRecent calls = %+v, want one with key %s since now-24h", e.repo.finds, key)
			}
			got := e.opened(t)
			want := investigations.Investigation{
				ProjectID:   7,
				Source:      string(tt.src),
				DedupeKey:   key,
				Severity:    investigations.SeverityHigh,
				Title:       "Disk full",
				IncidentRef: "inc-1",
				OpenedAt:    testNow,
				LastEventAt: testNow,
			}
			if got.inv != want {
				t.Errorf("Open inv = %+v, want %+v", got.inv, want)
			}
			ev := got.first
			if ev.State != investigations.StateFiring || ev.Severity != investigations.SeverityHigh || !ev.At.Equal(testNow) {
				t.Errorf("first event = %s %s %v, want firing high %v", ev.State, ev.Severity, ev.At, testNow)
			}
			if !bytes.Equal(ev.Payload, filtered(t, raw)) {
				t.Errorf("first event payload = %s, want the filtered payload", ev.Payload)
			}
			if len(e.repo.attached) != 0 {
				t.Errorf("Attach called %d times, want 0", len(e.repo.attached))
			}

			rec := e.oneLogLine(t)
			if rec["msg"] != "monitoring: alert ingested" || rec["source"] != string(tt.src) ||
				rec["outcome"] != "opened" || rec["investigation_id"] != float64(1001) {
				t.Errorf("log line = %v, want ingested %s opened 1001", rec, tt.src)
			}
			for _, k := range []string{"dedupe_key", "incident_ref", "title"} {
				if _, ok := rec[k]; ok {
					t.Errorf("log line has %q", k)
				}
			}
		})
	}
}

// testIngestMatch ingests an event of state for an alert that already has
// investigation 42 and checks it is attached with outcome want.
func testIngestMatch(t *testing.T, state monitoring.State, want monitoring.Outcome) {
	t.Helper()
	e := newIngestEnv(t, fakeParse)
	e.repo.found = investigations.Investigation{ID: 42}
	e.repo.hasFound = true
	raw := fakeBody(t, "inc-1", "Disk full", state, "app-x")

	res := e.ingest(t, monitoring.SourceNewRelic, raw)

	if w := (monitoring.Result{Outcome: want, InvestigationID: 42}); res != w {
		t.Errorf("Result = %+v, want %+v", res, w)
	}
	if len(e.match.calls) != 0 {
		t.Errorf("MatchAlert called %d times, want 0", len(e.match.calls))
	}
	if len(e.repo.opened) != 0 {
		t.Errorf("Open called %d times, want 0", len(e.repo.opened))
	}
	if len(e.repo.attached) != 1 {
		t.Fatalf("Attach called %d times, want 1", len(e.repo.attached))
	}
	got := e.repo.attached[0]
	if got.id != 42 || got.ev.State != state || got.ev.Severity != investigations.SeverityHigh || !got.ev.At.Equal(testNow) {
		t.Errorf("Attach(%d, %s %s %v), want (42, %s high %v)", got.id, got.ev.State, got.ev.Severity, got.ev.At, state, testNow)
	}
	if !bytes.Equal(got.ev.Payload, filtered(t, raw)) {
		t.Errorf("event payload = %s, want the filtered payload", got.ev.Payload)
	}
	rec := e.oneLogLine(t)
	if rec["outcome"] != string(want) || rec["investigation_id"] != float64(42) {
		t.Errorf("log line = %v, want outcome %s investigation 42", rec, want)
	}
}

func TestIngestAttaches(t *testing.T) {
	testIngestMatch(t, monitoring.StateFiring, monitoring.OutcomeAttached)
}

func TestIngestResolves(t *testing.T) {
	testIngestMatch(t, monitoring.StateResolved, monitoring.OutcomeResolved)
}

func TestIngestDropsUnmatchedResolve(t *testing.T) {
	t.Run("plain id", func(t *testing.T) {
		e := newIngestEnv(t, fakeParse)
		raw := fakeBody(t, "inc-1", "Disk full", monitoring.StateResolved, "app-x")

		res := e.ingest(t, monitoring.SourceAzure, raw)

		if want := (monitoring.Result{Outcome: monitoring.OutcomeDropped}); res != want {
			t.Errorf("Result = %+v, want %+v", res, want)
		}
		if e.repo.writes() != 0 || len(e.match.calls) != 0 {
			t.Errorf("writes %d, matches %d; want none", e.repo.writes(), len(e.match.calls))
		}
		rec := e.oneLogLine(t)
		if rec["level"] != "INFO" || rec["source"] != "azure" || rec["outcome"] != "dropped" {
			t.Errorf("log line = %v, want info azure dropped", rec)
		}
		if key, _ := rec["dedupe_key"].(string); !hex64.MatchString(key) || key != keyOf(monitoring.SourceAzure, "inc-1") {
			t.Errorf("dedupe_key = %v, want the 64-hex key", rec["dedupe_key"])
		}
		if rec["incident_ref"] != "inc-1" {
			t.Errorf("incident_ref = %v, want inc-1", rec["incident_ref"])
		}
		for _, k := range []string{"title", "investigation_id"} {
			if _, ok := rec[k]; ok {
				t.Errorf("log line has %q", k)
			}
		}
	})

	t.Run("long multibyte id with line breaks", func(t *testing.T) {
		e := newIngestEnv(t, fakeParse)
		id := "a\nb\u0085cd" + strings.Repeat("\u65e5", 98)
		if len(id) < 300 {
			t.Fatalf("id is %d bytes, want at least 300", len(id))
		}
		raw := fakeBody(t, id, "Disk full", monitoring.StateResolved)

		e.ingest(t, monitoring.SourceNewRelic, raw)

		out := e.logs.String()
		if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
			t.Fatalf("log output is not one line:\n%s", out)
		}
		rec := e.oneLogLine(t)
		ref, _ := rec["incident_ref"].(string)
		if len(ref) != 126 || !utf8.ValidString(ref) {
			t.Errorf("incident_ref is %d bytes, valid %v; want 126 and valid UTF-8", len(ref), utf8.ValidString(ref))
		}
		if !strings.HasPrefix(ref, "a b cd\u65e5") || strings.ContainsAny(ref, "\n\u0085") {
			t.Errorf("incident_ref = %q, want the sanitised id", ref)
		}
	})
}

func TestIngestWindow(t *testing.T) {
	e := newIngestEnv(t, fakeParse)
	e.tx.before = func() { e.clock.Advance(time.Hour) }

	e.ingest(t, monitoring.SourceNewRelic, fakeBody(t, "inc-1", "", monitoring.StateFiring))

	now := testNow.Add(time.Hour)
	if len(e.repo.finds) != 1 || !e.repo.finds[0].since.Equal(now.Add(-24*time.Hour)) {
		t.Errorf("FindRecent calls = %+v, want one since %v", e.repo.finds, now.Add(-24*time.Hour))
	}
	if got := e.opened(t); !got.inv.OpenedAt.Equal(now) || !got.first.At.Equal(now) {
		t.Errorf("opened at %v, event at %v; want both %v", got.inv.OpenedAt, got.first.At, now)
	}
}

func TestIngestDisplayFromFilteredPayload(t *testing.T) {
	e := newIngestEnv(t, newrelic.Parse)
	const id = "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7"
	raw := newRelicBody(t, id, "Deploy failed password=hunter2", "ACTIVATED", nil)

	e.ingest(t, monitoring.SourceNewRelic, raw)

	inv := e.opened(t).inv
	if !strings.Contains(inv.Title, "[REDACTED:secret]") || strings.Contains(inv.Title, "hunter2") {
		t.Errorf("Title = %q, want the secret redacted", inv.Title)
	}
	if !strings.Contains(inv.IncidentRef, "[REDACTED:") || strings.Contains(inv.IncidentRef, id) {
		t.Errorf("IncidentRef = %q, want the redaction marker", inv.IncidentRef)
	}
	if inv.DedupeKey != keyOf(monitoring.SourceNewRelic, id) {
		t.Errorf("DedupeKey = %s, want the hash of the raw id", inv.DedupeKey)
	}
}

func TestIngestSanitisesDisplay(t *testing.T) {
	tests := []struct {
		name      string
		id, title string
		wantTitle string
		wantRef   string
	}{
		{
			name:      "control, format and separator characters",
			id:        "inc\u2028\u0000\u200b1",
			title:     "a\u0000b\u0085c\u2028d\u2029e\u200bf",
			wantTitle: "a b c d e f",
			wantRef:   "inc   1",
		},
		{
			name:      "title of 300 characters",
			id:        "inc-1",
			title:     strings.Repeat("\u00e9", 300),
			wantTitle: strings.Repeat("\u00e9", 200),
			wantRef:   "inc-1",
		},
		{
			name:      "id of 300 bytes",
			id:        strings.Repeat("\u65e5", 100),
			title:     "t",
			wantTitle: "t",
			wantRef:   strings.Repeat("\u65e5", 85),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newIngestEnv(t, newrelic.Parse)

			e.ingest(t, monitoring.SourceNewRelic, newRelicBody(t, tt.id, tt.title, "ACTIVATED", nil))

			inv := e.opened(t).inv
			if inv.Title != tt.wantTitle {
				t.Errorf("Title = %q, want %q", inv.Title, tt.wantTitle)
			}
			if inv.IncidentRef != tt.wantRef {
				t.Errorf("IncidentRef = %q, want %q", inv.IncidentRef, tt.wantRef)
			}
			if len(inv.IncidentRef) > 256 || !utf8.ValidString(inv.IncidentRef) {
				t.Errorf("IncidentRef is %d bytes, valid %v", len(inv.IncidentRef), utf8.ValidString(inv.IncidentRef))
			}
			if inv.DedupeKey != keyOf(monitoring.SourceNewRelic, tt.id) {
				t.Errorf("DedupeKey = %s, want the hash of the raw id", inv.DedupeKey)
			}
		})
	}
}

func TestIngestFilterInternal(t *testing.T) {
	e := newIngestEnv(t, newrelic.Parse)
	monitoring.SetFilter(e.svc, func([]byte) ([]byte, error) { return nil, secretfilter.ErrInternal })

	_, err := e.svc.Ingest(t.Context(), monitoring.SourceNewRelic, readFixture(t, "activated.json"))

	if err == nil || errors.Is(err, monitoring.ErrInvalidPayload) || !errors.Is(err, secretfilter.ErrInternal) {
		t.Errorf("err = %v, want one matching secretfilter.ErrInternal and not ErrInvalidPayload", err)
	}
	if e.tx.calls != 0 || len(e.repo.finds) != 0 || e.repo.writes() != 0 || len(e.match.calls) != 0 {
		t.Errorf("Write %d, finds %d, writes %d, matches %d; want none",
			e.tx.calls, len(e.repo.finds), e.repo.writes(), len(e.match.calls))
	}
}

func TestIngestFilteredIDOverBound(t *testing.T) {
	e := newIngestEnv(t, newrelic.Parse)
	id := strings.Repeat("password=a;", 90)
	if len(id) >= monitoring.MaxIncidentIDBytes {
		t.Fatalf("raw id is %d bytes, want under %d", len(id), monitoring.MaxIncidentIDBytes)
	}
	raw := newRelicBody(t, id, "t", "ACTIVATED", nil)
	if a, _ := newrelic.Parse(filtered(t, raw)); len(a.IncidentID) <= monitoring.MaxIncidentIDBytes {
		t.Fatalf("filtered id is %d bytes, want over %d", len(a.IncidentID), monitoring.MaxIncidentIDBytes)
	}

	res := e.ingest(t, monitoring.SourceNewRelic, raw)

	if res.Outcome != monitoring.OutcomeOpened {
		t.Errorf("Outcome = %s, want opened", res.Outcome)
	}
	inv := e.opened(t).inv
	if len(inv.IncidentRef) != 256 || !strings.HasPrefix(inv.IncidentRef, "password=[REDACTED:") {
		t.Errorf("IncidentRef = %q (%d bytes), want the filtered id cut to 256 bytes", inv.IncidentRef, len(inv.IncidentRef))
	}
	if inv.DedupeKey != keyOf(monitoring.SourceNewRelic, id) {
		t.Errorf("DedupeKey = %s, want the hash of the raw id", inv.DedupeKey)
	}
}

func TestIngestErrors(t *testing.T) {
	storeErr := errors.New("store failed")
	tests := []struct {
		name string
		// src is the source ingested; "" means SourceNewRelic.
		src monitoring.Source
		// deps changes the ServiceDeps before NewService.
		deps func(d *monitoring.ServiceDeps)
		// setup changes the fakes.
		setup       func(e *ingestEnv)
		raw         func(t *testing.T) []byte
		wantInvalid bool
		wantMember  string
		wantIs      error
	}{
		{
			name:        "parser refuses the payload",
			raw:         func(*testing.T) []byte { return []byte(`{"title":"no id"}`) },
			wantInvalid: true,
			wantMember:  "id",
		},
		{
			name: "filter refuses a body over 4 MiB",
			raw: func(t *testing.T) []byte {
				pad := strings.Repeat("x", secretfilter.MaxInput)
				return newRelicBody(t, "inc-1", "t", "ACTIVATED", map[string]any{"pad": pad})
			},
			wantInvalid: true,
			wantMember:  "body",
			wantIs:      secretfilter.ErrInput,
		},
		{
			name:   "repository fails",
			setup:  func(e *ingestEnv) { e.repo.err = storeErr },
			raw:    func(t *testing.T) []byte { return readFixture(t, "activated.json") },
			wantIs: storeErr,
		},
		{
			name:   "matcher fails",
			setup:  func(e *ingestEnv) { e.match.err = storeErr },
			raw:    func(t *testing.T) []byte { return readFixture(t, "activated.json") },
			wantIs: storeErr,
		},
		{
			name:   "open fails",
			setup:  func(e *ingestEnv) { e.repo.openErr = storeErr },
			raw:    func(t *testing.T) []byte { return readFixture(t, "activated.json") },
			wantIs: storeErr,
		},
		{
			name: "attach fails",
			setup: func(e *ingestEnv) {
				e.repo.found = investigations.Investigation{ID: 42}
				e.repo.hasFound = true
				e.repo.attachErr = storeErr
			},
			raw:    func(t *testing.T) []byte { return readFixture(t, "activated.json") },
			wantIs: storeErr,
		},
		{
			name: "unknown source with a parser",
			src:  monitoring.Source("other"),
			deps: func(d *monitoring.ServiceDeps) { d.Parsers[monitoring.Source("other")] = newrelic.Parse },
			raw:  func(t *testing.T) []byte { return readFixture(t, "activated.json") },
		},
		{
			name: "no investigations repository",
			deps: func(d *monitoring.ServiceDeps) { d.Investigations = nil },
			raw:  func(t *testing.T) []byte { return readFixture(t, "activated.json") },
		},
		{
			name: "no matcher",
			deps: func(d *monitoring.ServiceDeps) { d.Projects = nil },
			raw:  func(t *testing.T) []byte { return readFixture(t, "activated.json") },
		},
		{
			name: "no parser for the source",
			deps: func(d *monitoring.ServiceDeps) { delete(d.Parsers, monitoring.SourceNewRelic) },
			raw:  func(t *testing.T) []byte { return readFixture(t, "activated.json") },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newIngestEnv(t, newrelic.Parse)
			if tt.deps != nil {
				d := monitoring.ServiceDeps{
					Tx:             e.tx,
					Clock:          e.clock,
					Logger:         logging.New(e.logs, slog.LevelDebug),
					Investigations: e.repo,
					Projects:       e.match,
					Parsers: map[monitoring.Source]monitoring.Parser{
						monitoring.SourceNewRelic: newrelic.Parse,
					},
				}
				tt.deps(&d)
				e.svc = monitoring.NewService(d)
			}
			if tt.setup != nil {
				tt.setup(e)
			}

			src := cmp.Or(tt.src, monitoring.SourceNewRelic)
			res, err := e.svc.Ingest(t.Context(), src, tt.raw(t))

			if err == nil {
				t.Fatalf("Ingest = %+v, nil; want an error", res)
			}
			if res != (monitoring.Result{}) {
				t.Errorf("Result = %+v, want zero", res)
			}
			if got := errors.Is(err, monitoring.ErrInvalidPayload); got != tt.wantInvalid {
				t.Errorf("errors.Is(%v, ErrInvalidPayload) = %v, want %v", err, got, tt.wantInvalid)
			}
			if tt.wantMember != "" {
				var p *monitoring.InvalidPayloadError
				if !errors.As(err, &p) || p.Member != tt.wantMember {
					t.Errorf("err = %v, want an *InvalidPayloadError for %q", err, tt.wantMember)
				}
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("err = %v, want one matching %v", err, tt.wantIs)
			}
			if tt.wantInvalid && (e.tx.calls != 0 || e.repo.writes() != 0) {
				t.Errorf("Write %d, writes %d; want none", e.tx.calls, e.repo.writes())
			}
			if tt.wantIs == nil && !tt.wantInvalid && (e.tx.calls != 0 || len(e.repo.finds) != 0) {
				t.Errorf("Write %d, finds %d; want none", e.tx.calls, len(e.repo.finds))
			}
			if out := e.logs.String(); out != "" {
				t.Errorf("Ingest logged on error:\n%s", out)
			}
		})
	}
}

func TestIngestLogsNoPayloadText(t *testing.T) {
	const (
		fixtureID    = "9f1c2b7e-4d3a-4e8b-9c6d-1a2b3c4d5e6f"
		fixtureTitle = "High error rate on checkout"
		fixtureApp   = "checkout-api"
	)
	tests := []struct {
		name    string
		fixture string
		found   bool
		want    monitoring.Outcome
	}{
		{name: "opened", fixture: "activated.json", want: monitoring.OutcomeOpened},
		{name: "attached", fixture: "activated.json", found: true, want: monitoring.OutcomeAttached},
		{name: "dropped", fixture: "closed.json", want: monitoring.OutcomeDropped},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newIngestEnv(t, newrelic.Parse)
			e.repo.found = investigations.Investigation{ID: 42}
			e.repo.hasFound = tt.found

			if res := e.ingest(t, monitoring.SourceNewRelic, readFixture(t, tt.fixture)); res.Outcome != tt.want {
				t.Fatalf("Outcome = %s, want %s", res.Outcome, tt.want)
			}

			out := e.logs.String()
			for _, s := range []string{fixtureTitle, fixtureApp, "checkout"} {
				if strings.Contains(out, s) {
					t.Errorf("log output holds %q:\n%s", s, out)
				}
			}
			wantIDs := 0
			if tt.want == monitoring.OutcomeDropped {
				// The filtered id, here the raw one, is the dropped line's
				// incident_ref, and appears nowhere else.
				wantIDs = 1
				if rec := e.oneLogLine(t); rec["incident_ref"] != fixtureID {
					t.Errorf("incident_ref = %v, want the fixture's id", rec["incident_ref"])
				}
			}
			if n := strings.Count(out, fixtureID); n != wantIDs {
				t.Errorf("log output holds the raw id %d times, want %d:\n%s", n, wantIDs, out)
			}
		})
	}
}

func TestIngestQueuesFirstRun(t *testing.T) {
	e := newIngestEnv(t, fakeParse)
	raw := fakeBody(t, "inc-1", "Disk full", monitoring.StateFiring, "app-x")

	res := e.ingest(t, monitoring.SourceNewRelic, raw)

	if res.Outcome != monitoring.OutcomeOpened || res.InvestigationID != 1001 {
		t.Fatalf("Result = %+v, want opened 1001", res)
	}
	if len(e.runs.queued) != 1 {
		t.Fatalf("QueueFirstRun called %d times, want 1", len(e.runs.queued))
	}
	q := e.runs.queued[0]
	wantInv := e.opened(t).inv
	wantInv.ID = 1001
	if q.inv != wantInv || q.firstEventID != 10010 || !q.inWrite {
		t.Errorf("QueueFirstRun(%+v, %d) in write %v; want (%+v, 10010) inside the Write", q.inv, q.firstEventID, q.inWrite, wantInv)
	}
	if len(e.runs.created) != 1 || e.runs.created[0].ID != 77 || e.runs.created[0].InvestigationID != 1001 {
		t.Errorf("Created calls = %+v, want one with the queued run", e.runs.created)
	}
	if want := []string{"begin", "queue", "commit", "created"}; !slices.Equal(e.steps, want) {
		t.Errorf("steps = %q, want %q", e.steps, want)
	}
}

func TestIngestAttachQueuesNothing(t *testing.T) {
	for _, state := range []monitoring.State{monitoring.StateFiring, monitoring.StateResolved} {
		t.Run(string(state), func(t *testing.T) {
			e := newIngestEnv(t, fakeParse)
			e.repo.found = investigations.Investigation{ID: 42}
			e.repo.hasFound = true

			e.ingest(t, monitoring.SourceNewRelic, fakeBody(t, "inc-1", "Disk full", state, "app-x"))

			if len(e.runs.queued) != 0 || len(e.runs.created) != 0 {
				t.Errorf("QueueFirstRun %d, Created %d; want none", len(e.runs.queued), len(e.runs.created))
			}
		})
	}
	t.Run("dropped", func(t *testing.T) {
		e := newIngestEnv(t, fakeParse)
		e.ingest(t, monitoring.SourceNewRelic, fakeBody(t, "inc-1", "Disk full", monitoring.StateResolved, "app-x"))
		if len(e.runs.queued) != 0 || len(e.runs.created) != 0 {
			t.Errorf("QueueFirstRun %d, Created %d; want none", len(e.runs.queued), len(e.runs.created))
		}
	})
}

func TestIngestRunQueueErrorRollsBack(t *testing.T) {
	const (
		incident = "inc-sentinel-4c1d"
		title    = "SentinelTitle-8e2a"
		app      = "sentinel-app-x"
	)
	e := newIngestEnv(t, fakeParse)
	queueErr := errors.New("investigations: queue first run: store failed")
	e.runs.err = queueErr

	res, err := e.svc.Ingest(t.Context(), monitoring.SourceNewRelic, fakeBody(t, incident, title, monitoring.StateFiring, app))

	if err == nil || !errors.Is(err, queueErr) {
		t.Fatalf("Ingest = %+v, %v; want an error wrapping the queue error", res, err)
	}
	if res != (monitoring.Result{}) {
		t.Errorf("Result = %+v, want zero", res)
	}
	if e.tx.rollbacks != 1 {
		t.Errorf("rolled back Writes = %d, want 1: the investigation must not be stored", e.tx.rollbacks)
	}
	if len(e.runs.created) != 0 {
		t.Errorf("Created called %d times, want 0", len(e.runs.created))
	}
	if errors.Is(err, monitoring.ErrInvalidPayload) {
		t.Error("the queue error matches ErrInvalidPayload; it must be retryable")
	}
	for _, s := range []string{incident, title, app} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("error %q holds %q", err, s)
		}
	}
	if out := e.logs.String(); out != "" {
		t.Errorf("Ingest logged on error:\n%s", out)
	}
}

func TestIngestNilRuns(t *testing.T) {
	e := newIngestEnv(t, fakeParse)
	d := e.deps(fakeParse)
	d.Runs = nil
	e.svc = monitoring.NewService(d)

	res := e.ingest(t, monitoring.SourceNewRelic, fakeBody(t, "inc-1", "Disk full", monitoring.StateFiring, "app-x"))

	if res.Outcome != monitoring.OutcomeOpened {
		t.Fatalf("Outcome = %s, want opened", res.Outcome)
	}
	if len(e.runs.queued) != 0 || len(e.runs.created) != 0 {
		t.Errorf("QueueFirstRun %d, Created %d; want none", len(e.runs.queued), len(e.runs.created))
	}
}
