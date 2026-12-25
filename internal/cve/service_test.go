package cve_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	_ "time/tzdata" // Asia/Ho_Chi_Minh without the host's zoneinfo

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// testNow is the fake clock's start, on a whole millisecond.
var testNow = time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)

// fakeClock is a clock.Clock that moves only when a test advances it.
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

// recorder keeps the order of the calls the fakes see.
type recorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *recorder) add(call string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *recorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// has reports whether call was recorded.
func (r *recorder) has(call string) bool { return slices.Contains(r.list(), call) }

// txState is the store.TxState of fakeTx.
type txState struct{ done atomic.Bool }

func (s *txState) Done() bool { return s.done.Load() }

// fakeTx is a store.Transactor that marks its fn's ctx as in a Write. It
// counts Writes and has no rollback: unit tests that need one use the
// real store.
type fakeTx struct {
	rec    *recorder
	writes atomic.Int32
}

func (f *fakeTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	f.writes.Add(1)
	f.rec.add("write")
	st := &txState{}
	err := fn(store.WithTx(ctx, st))
	st.done.Store(true)
	return err
}

// fakeAdvisories is OSV. A query's ids come from results; Get answers
// advisories[id] (a missing id is withdrawn), keeping only the requested
// packages, each with an entry. queryFn and getFn replace the defaults.
type fakeAdvisories struct {
	t   *testing.T
	rec *recorder

	mu         sync.Mutex
	results    map[cve.Query][]string
	advisories map[string]cve.Advisory
	queryFn    func(ctx context.Context, qs []cve.Query) ([][]string, error)
	getFn      func(ctx context.Context, id string, pkgs []cve.PackageKey) (cve.Advisory, bool, error)
	onQuery    func()
	queries    [][]cve.Query
	gets       []string
	getPkgs    map[string][]cve.PackageKey
	inflight   int
	maxFlight  int
}

func (f *fakeAdvisories) Query(ctx context.Context, qs []cve.Query) ([][]string, error) {
	if store.InWrite(ctx) {
		f.t.Errorf("Advisories.Query called inside a Write")
	}
	f.rec.add("query")
	f.mu.Lock()
	f.queries = append(f.queries, slices.Clone(qs))
	fn, hook := f.queryFn, f.onQuery
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if fn != nil {
		return fn(ctx, qs)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(qs))
	for i, q := range qs {
		out[i] = f.results[q]
	}
	return out, nil
}

func (f *fakeAdvisories) Get(ctx context.Context, id string, pkgs []cve.PackageKey) (cve.Advisory, bool, error) {
	if store.InWrite(ctx) {
		f.t.Errorf("Advisories.Get called inside a Write")
	}
	f.mu.Lock()
	f.gets = append(f.gets, id)
	if f.getPkgs == nil {
		f.getPkgs = map[string][]cve.PackageKey{}
	}
	f.getPkgs[id] = slices.Clone(pkgs)
	f.inflight++
	f.maxFlight = max(f.maxFlight, f.inflight)
	fn := f.getFn
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inflight--
		f.mu.Unlock()
	}()
	if fn != nil {
		return fn(ctx, id, pkgs)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.advisories[id]
	if !ok {
		return cve.Advisory{}, false, nil
	}
	out := a
	out.Packages = make(map[cve.PackageKey]cve.PackageDetail, len(pkgs))
	for _, k := range pkgs {
		out.Packages[k] = a.Packages[k]
	}
	return out, true, nil
}

func (f *fakeAdvisories) getCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.gets)
}

func (f *fakeAdvisories) queryCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queries)
}

// fakeBriefings is the Zero Wire feed.
type fakeBriefings struct {
	t   *testing.T
	rec *recorder

	mu    sync.Mutex
	res   cve.FeedResult
	err   error
	calls int
	// panics makes Fetch panic, as a buggy adapter would.
	panics bool
}

func (f *fakeBriefings) Fetch(ctx context.Context) (cve.FeedResult, error) {
	if store.InWrite(ctx) {
		f.t.Errorf("Briefings.Fetch called inside a Write")
	}
	f.rec.add("fetch")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.panics {
		panic("feed adapter bug: invented-slug")
	}
	if f.err != nil {
		return cve.FeedResult{}, f.err
	}
	return f.res, nil
}

func (f *fakeBriefings) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// fakeStacks streams pkgs, or what each yields.
type fakeStacks struct {
	rec  *recorder
	pkgs []stacks.ScanPackage
	each func(fn func(stacks.ScanPackage) error) error
	err  error
}

func (f *fakeStacks) ScanPackages(_ context.Context, fn func(stacks.ScanPackage) error) error {
	f.rec.add("stacks")
	if f.err != nil {
		return f.err
	}
	if f.each != nil {
		return f.each(fn)
	}
	for _, p := range f.pkgs {
		if err := fn(p); err != nil {
			return err
		}
	}
	return nil
}

// project is a fake project's name and recipients.
type project struct {
	name  string
	rcpts []string
}

// fakeProjects answers from a map; a missing id is cve.ErrNotFound.
type fakeProjects struct {
	mu       sync.Mutex
	projects map[int64]project
	inWrite  []bool
}

func (f *fakeProjects) NameAndRecipients(ctx context.Context, id int64) (string, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inWrite = append(f.inWrite, store.InWrite(ctx))
	p, ok := f.projects[id]
	if !ok {
		return "", nil, fmt.Errorf("projects: %w", cve.ErrNotFound)
	}
	return p.name, slices.Clone(p.rcpts), nil
}

// queued is one Queue call.
type queued struct {
	n          notify.Notification
	recipients []string
	inWrite    bool
}

// fakeNotifier records Queue calls and returns err.
type fakeNotifier struct {
	rec *recorder

	mu    sync.Mutex
	calls []queued
	err   error
}

func (f *fakeNotifier) Queue(ctx context.Context, n notify.Notification, recipients []string) (int64, error) {
	f.rec.add("queue")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, queued{n: n, recipients: slices.Clone(recipients), inWrite: store.InWrite(ctx)})
	if f.err != nil {
		return 0, f.err
	}
	return int64(len(f.calls)), nil
}

func (f *fakeNotifier) list() []queued {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// fakeJobs is the scheduler as the Service uses it.
type fakeJobs struct {
	mu        sync.Mutex
	enqueued  []bool // inWrite of each Enqueue
	opts      []int
	enqErr    error
	active    bool
	activeErr error
	next      time.Time
	nextAsked []time.Time
}

func (f *fakeJobs) Enqueue(ctx context.Context, kind string, _ []byte, opts ...jobs.EnqueueOption) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if kind != cve.KindScan {
		return 0, fmt.Errorf("unexpected kind %q", kind)
	}
	f.enqueued = append(f.enqueued, store.InWrite(ctx))
	f.opts = append(f.opts, len(opts))
	if f.enqErr != nil {
		return 0, f.enqErr
	}
	return 42, nil
}

func (f *fakeJobs) Active(_ context.Context, kind, key string) (bool, error) {
	if kind != cve.KindScan || key != cve.ScanKey {
		return false, fmt.Errorf("unexpected active %q %q", kind, key)
	}
	return f.active, f.activeErr
}

func (f *fakeJobs) NextRun(kind string, now time.Time) (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextAsked = append(f.nextAsked, now)
	return f.next, kind == cve.KindScan
}

// numberScorer scores a vector that is a decimal number as that number.
type numberScorer struct{}

func (numberScorer) Score(v string) (float64, bool) {
	f, err := strconv.ParseFloat(v, 64)
	return f, err == nil
}

// fakeRepo is a Repository for the unit tests. Methods a test does not
// set panic through the nil embedded interface.
type fakeRepo struct {
	cve.Repository

	mu          sync.Mutex
	scanRow     *cve.ScanRow
	inserted    []cve.ScanRow
	insertWrite []bool
	list        cve.ListPage
	listArgs    []listArgs
	status      cve.ScanStatus
	counts      []cve.ProjectCount
	fetched     time.Time
	fetchedOK   bool
	fetchCalls  int
	finding     *cve.FindingView
	findingArgs []bool

	statusErr      error
	newCounts      cve.NewCounts
	recent         []cve.RecentFinding
	urgent         int64
	overviewErr    error // of Overview and NewUrgentCount
	overviewLimits []int
}

type listArgs struct {
	f        cve.ListFilter
	zeroWire bool
}

func (r *fakeRepo) ScanRow(context.Context, int64) (cve.ScanRow, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.scanRow == nil {
		return cve.ScanRow{}, false, nil
	}
	return *r.scanRow, true, nil
}

func (r *fakeRepo) InsertScan(ctx context.Context, row cve.ScanRow) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inserted = append(r.inserted, row)
	r.insertWrite = append(r.insertWrite, store.InWrite(ctx))
	return int64(len(r.inserted)), nil
}

func (r *fakeRepo) List(_ context.Context, f cve.ListFilter, zeroWire bool) (cve.ListPage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listArgs = append(r.listArgs, listArgs{f, zeroWire})
	return r.list, nil
}

func (r *fakeRepo) ScanStatus(context.Context) (cve.ScanStatus, error) {
	return r.status, r.statusErr
}

func (r *fakeRepo) Overview(_ context.Context, limit int) (cve.NewCounts, []cve.RecentFinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.overviewLimits = append(r.overviewLimits, limit)
	return r.newCounts, r.recent, r.overviewErr
}

func (r *fakeRepo) NewUrgentCount(context.Context) (int64, error) { return r.urgent, r.overviewErr }

func (r *fakeRepo) ProjectCounts(context.Context) ([]cve.ProjectCount, error) { return r.counts, nil }

func (r *fakeRepo) LastFetched(context.Context) (time.Time, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fetchCalls++
	return r.fetched, r.fetchedOK, nil
}

func (r *fakeRepo) FindingByID(_ context.Context, _ int64, zeroWire bool) (cve.FindingView, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.findingArgs = append(r.findingArgs, zeroWire)
	if r.finding == nil {
		return cve.FindingView{}, false, nil
	}
	return *r.finding, true, nil
}

// logRecord is one captured log line: its message and attributes.
type logRecord struct {
	msg   string
	attrs map[string]string
}

// logSink is a slog.Handler that keeps every record.
type logSink struct {
	mu   sync.Mutex
	recs []logRecord
}

func (s *logSink) Enabled(context.Context, slog.Level) bool { return true }

func (s *logSink) Handle(_ context.Context, r slog.Record) error {
	rec := logRecord{msg: r.Message, attrs: map[string]string{}}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs[a.Key] = a.Value.String()
		return true
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs = append(s.recs, rec)
	return nil
}

func (s *logSink) WithAttrs([]slog.Attr) slog.Handler { return s }

func (s *logSink) WithGroup(string) slog.Handler { return s }

// lines returns the records whose message is msg.
func (s *logSink) lines(msg string) []logRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []logRecord
	for _, r := range s.recs {
		if r.msg == msg {
			out = append(out, r)
		}
	}
	return out
}

// text returns every record as one string, for the leak checks.
func (s *logSink) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	for _, r := range s.recs {
		b.WriteString(r.msg)
		for k, v := range r.attrs {
			b.WriteString(" " + k + "=" + v)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// keys returns the sorted attribute keys of r.
func keys(r logRecord) []string {
	out := make([]string, 0, len(r.attrs))
	for k := range r.attrs {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// isPermanent reports whether err is, or wraps, an error made by
// jobs.Permanent.
func isPermanent(err error) bool {
	want := reflect.TypeOf(jobs.Permanent(errors.New("x")))
	for e := err; e != nil; e = errors.Unwrap(e) {
		if reflect.TypeOf(e) == want {
			return true
		}
	}
	return false
}

// unitDeps returns ServiceDeps on fakes, Zero Wire off.
func unitDeps(t *testing.T) (cve.ServiceDeps, *fakeRepo, *fakeJobs, *logSink) {
	t.Helper()
	repo := &fakeRepo{}
	fj := &fakeJobs{}
	sink := &logSink{}
	return cve.ServiceDeps{
		Repo:       repo,
		Tx:         &fakeTx{},
		Clock:      &fakeClock{now: testNow},
		Jobs:       fj,
		Advisories: &fakeAdvisories{t: t},
		Scorer:     numberScorer{},
		Stacks:     &fakeStacks{},
		Projects:   &fakeProjects{projects: map[int64]project{2: {name: "shop"}}},
		Notifier:   &fakeNotifier{},
		Filter:     func(s string) (string, error) { return s, nil },
		Location:   time.UTC,
		Logger:     slog.New(sink),
	}, repo, fj, sink
}

func newUnit(t *testing.T, d cve.ServiceDeps) *cve.Service {
	t.Helper()
	svc, err := cve.NewService(d)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc
}

// TestScanKind checks ADR 0020 decision 2: the kind's name, period,
// 06:00 offset in the display zone, key, timeout, concurrency, default
// attempts and hook.
func TestScanKind(t *testing.T) {
	hcm, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	for _, tc := range []struct {
		loc  *time.Location
		want time.Duration
	}{
		{hcm, 23 * time.Hour},
		{time.UTC, 6 * time.Hour},
		{time.FixedZone("minus5", -5*3600), 11 * time.Hour},
	} {
		t.Run(tc.loc.String(), func(t *testing.T) {
			d, _, _, _ := unitDeps(t)
			d.Location = tc.loc
			k := newUnit(t, d).ScanKind()
			if k.Name != "cve.scan" || k.Every != 24*time.Hour || k.Offset != tc.want || k.PeriodKey != "scan" ||
				k.Timeout != 15*time.Minute || k.Concurrency != 1 || k.Retry != nil || k.NoRetry ||
				k.MaxWaiting != 0 || k.OnFailed == nil || k.Handler == nil {
				t.Errorf("ScanKind = %+v, want offset %v", k, tc.want)
			}
		})
	}
}

// TestNewServiceRefusesMissingDeps checks that every required port is
// required, so a wiring mistake fails at start.
func TestNewServiceRefusesMissingDeps(t *testing.T) {
	for name, mutate := range map[string]func(*cve.ServiceDeps){
		"repo":       func(d *cve.ServiceDeps) { d.Repo = nil },
		"tx":         func(d *cve.ServiceDeps) { d.Tx = nil },
		"jobs":       func(d *cve.ServiceDeps) { d.Jobs = nil },
		"advisories": func(d *cve.ServiceDeps) { d.Advisories = nil },
		"scorer":     func(d *cve.ServiceDeps) { d.Scorer = nil },
		"stacks":     func(d *cve.ServiceDeps) { d.Stacks = nil },
		"projects":   func(d *cve.ServiceDeps) { d.Projects = nil },
		"notifier":   func(d *cve.ServiceDeps) { d.Notifier = nil },
		"filter":     func(d *cve.ServiceDeps) { d.Filter = nil },
		"location":   func(d *cve.ServiceDeps) { d.Location = nil },
		"briefings":  func(d *cve.ServiceDeps) { d.ZeroWire = true },
	} {
		t.Run(name, func(t *testing.T) {
			d, _, _, _ := unitDeps(t)
			mutate(&d)
			if _, err := cve.NewService(d); err == nil {
				t.Errorf("NewService without %s: no error", name)
			}
		})
	}
	d, _, _, _ := unitDeps(t)
	d.Clock, d.Logger = nil, nil
	if _, err := cve.NewService(d); err != nil {
		t.Errorf("NewService with default clock and logger: %v", err)
	}
}

// TestListFillsScan checks ADR 0020 decision 16: the page passes through,
// Scan comes from ScanStatus, Jobs.Active and Jobs.NextRun at the clock's
// time, and an unknown project is ErrNotFound.
func TestListFillsScan(t *testing.T) {
	d, repo, fj, _ := unitDeps(t)
	last := testNow.Add(-20 * time.Hour)
	failed := testNow.Add(-time.Hour)
	next := testNow.Add(21 * time.Hour)
	repo.list = cve.ListPage{Total: 7, Counts: cve.StateCounts{Open: 7}}
	repo.status = cve.ScanStatus{LastAt: &last, FailedAt: &failed}
	fj.active, fj.next = true, next
	svc := newUnit(t, d)

	got, err := svc.List(t.Context(), cve.ListFilter{State: cve.FilterOpen, ProjectID: 2, ZeroWire: true})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := cve.ListResult{
		ListPage: repo.list,
		Scan:     cve.ScanInfo{LastAt: &last, FailedAt: &failed, NextAt: next, Active: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("List = %+v, want %+v", got, want)
	}
	if len(fj.nextAsked) != 1 || !fj.nextAsked[0].Equal(testNow) {
		t.Errorf("NextRun asked at %v, want %v", fj.nextAsked, testNow)
	}
	// Zero Wire off: the filter is dropped and the repo does no join.
	if len(repo.listArgs) != 1 || repo.listArgs[0].zeroWire || repo.listArgs[0].f.ZeroWire ||
		repo.listArgs[0].f.ProjectID != 2 {
		t.Errorf("repo.List args = %+v", repo.listArgs)
	}

	if _, err := svc.List(t.Context(), cve.ListFilter{State: cve.FilterOpen, ProjectID: 9}); !errors.Is(err, cve.ErrNotFound) {
		t.Errorf("List of an unknown project: %v, want ErrNotFound", err)
	}
	if len(repo.listArgs) != 1 {
		t.Errorf("unknown project still listed")
	}
}

// TestPassThroughFollowsZeroWire checks that List, Finding, ProjectCounts
// and LastFetched follow the switch (ADR 0018 decision 3, ADR 0020
// decision 21).
func TestPassThroughFollowsZeroWire(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(strconv.FormatBool(on), func(t *testing.T) {
			d, repo, _, _ := unitDeps(t)
			d.ZeroWire = on
			d.Briefings = &fakeBriefings{t: t}
			repo.finding = &cve.FindingView{StoredFinding: cve.StoredFinding{ID: 5}}
			repo.counts = []cve.ProjectCount{{ProjectID: 2, Open: 3, New: 1}}
			repo.fetched, repo.fetchedOK = testNow, true
			svc := newUnit(t, d)

			if svc.ZeroWireEnabled() != on {
				t.Errorf("ZeroWireEnabled = %v", !on)
			}
			if _, err := svc.List(t.Context(), cve.ListFilter{State: cve.FilterOpen, ZeroWire: true}); err != nil {
				t.Fatalf("List: %v", err)
			}
			if a := repo.listArgs[0]; a.zeroWire != on || a.f.ZeroWire != on {
				t.Errorf("repo.List args = %+v", a)
			}
			f, err := svc.Finding(t.Context(), 5)
			if err != nil || f.ID != 5 || len(repo.findingArgs) != 1 || repo.findingArgs[0] != on {
				t.Errorf("Finding = %+v, %v; zeroWire args %v", f, err, repo.findingArgs)
			}
			pcs, err := svc.ProjectCounts(t.Context())
			if err != nil || !reflect.DeepEqual(pcs, repo.counts) {
				t.Errorf("ProjectCounts = %+v, %v", pcs, err)
			}
			at, ok, err := svc.LastFetched(t.Context())
			if err != nil {
				t.Fatalf("LastFetched: %v", err)
			}
			if on && (!ok || !at.Equal(testNow) || repo.fetchCalls != 1) {
				t.Errorf("LastFetched on = %v, %v (calls %d)", at, ok, repo.fetchCalls)
			}
			if !on && (ok || !at.IsZero() || repo.fetchCalls != 0) {
				t.Errorf("LastFetched off = %v, %v (calls %d), want no query", at, ok, repo.fetchCalls)
			}

			repo.finding = nil
			if _, err := svc.Finding(t.Context(), 6); !errors.Is(err, cve.ErrNotFound) {
				t.Errorf("Finding of an unknown id: %v", err)
			}
		})
	}
}

// TestScanNowWithFakeJobs checks ADR 0020 decision 2: Enqueue runs inside
// a Write with one option (the unique key; its value is checked on the
// real scheduler in scan_test.go), ErrAlreadyActive becomes ErrScanActive,
// and the one log line holds the job id and the action only.
func TestScanNowWithFakeJobs(t *testing.T) {
	d, _, fj, sink := unitDeps(t)
	svc := newUnit(t, d)
	if err := svc.ScanNow(t.Context()); err != nil {
		t.Fatalf("ScanNow: %v", err)
	}
	if !reflect.DeepEqual(fj.enqueued, []bool{true}) || !reflect.DeepEqual(fj.opts, []int{1}) {
		t.Errorf("Enqueue inWrite %v opts %v", fj.enqueued, fj.opts)
	}
	lines := sink.lines("cve scan requested")
	if len(lines) != 1 || !reflect.DeepEqual(keys(lines[0]), []string{"action", "job_id"}) ||
		lines[0].attrs["job_id"] != "42" || lines[0].attrs["action"] != "scan_now" {
		t.Errorf("log lines = %+v", lines)
	}

	fj.enqErr = fmt.Errorf("jobs: enqueue: %w", jobs.ErrAlreadyActive)
	if err := svc.ScanNow(t.Context()); !errors.Is(err, cve.ErrScanActive) {
		t.Errorf("ScanNow while active: %v, want ErrScanActive", err)
	}
	if n := len(sink.lines("cve scan requested")); n != 1 {
		t.Errorf("refused ScanNow logged: %d lines", n)
	}
}

// TestScanFailedHook checks ADR 0020 decision 14: the hook inserts a
// failed row timed by its clock, inside the scheduler's Write, and leaves
// a job that already has a row alone.
func TestScanFailedHook(t *testing.T) {
	d, repo, _, _ := unitDeps(t)
	clk := d.Clock.(*fakeClock)
	svc := newUnit(t, d)
	hook := svc.ScanKind().OnFailed
	clk.Advance(3 * time.Hour)
	at := testNow.Add(3 * time.Hour)

	err := (&fakeTx{}).Write(t.Context(), func(ctx context.Context) error {
		return hook(ctx, jobs.Job{ID: 7, Kind: cve.KindScan, Attempt: 3, MaxAttempts: 3}, jobs.ReasonFailed, "osv: vuln: status 500")
	})
	if err != nil {
		t.Fatalf("hook: %v", err)
	}
	want := cve.ScanRow{JobID: 7, StartedAt: at, FinishedAt: at, Outcome: cve.OutcomeFailed}
	if len(repo.inserted) != 1 || !reflect.DeepEqual(repo.inserted[0], want) || !repo.insertWrite[0] {
		t.Errorf("inserted = %+v (inWrite %v), want %+v", repo.inserted, repo.insertWrite, want)
	}

	repo.scanRow = &cve.ScanRow{ID: 1, JobID: 7, Outcome: cve.OutcomeOK}
	if err := hook(t.Context(), jobs.Job{ID: 7}, jobs.ReasonCancelled, ""); err != nil {
		t.Fatalf("hook with a row: %v", err)
	}
	if len(repo.inserted) != 1 {
		t.Errorf("hook inserted a second row: %+v", repo.inserted)
	}
}

// TestIgnoreRefusesBadInput checks ADR 0020 decision 12: the reason is
// trimmed, then must be 1-500 bytes without Cc, Cf, Zl or Zp characters;
// a refused reason opens no Write.
func TestIgnoreRefusesBadInput(t *testing.T) {
	d, _, _, _ := unitDeps(t)
	tx := &fakeTx{}
	d.Tx = tx
	svc := newUnit(t, d)
	for name, reason := range map[string]string{
		"empty":       "",
		"blank":       " \t\n ",
		"501 bytes":   strings.Repeat("a", 501),
		"control":     "accepted\x07risk",
		"format":      "accepted\u200brisk",
		"line sep":    "accepted\u2028risk",
		"para sep":    "accepted\u2029risk",
		"invalid utf": "accepted \xff risk",
	} {
		if _, err := svc.Ignore(t.Context(), 1, "dev@example.com", reason); !errors.Is(err, cve.ErrBadReason) {
			t.Errorf("%s: Ignore = %v, want ErrBadReason", name, err)
		}
	}
	if _, err := svc.Ignore(t.Context(), 1, "", "fine"); err == nil || errors.Is(err, cve.ErrBadReason) {
		t.Errorf("Ignore with no member: %v", err)
	}
	if n := tx.writes.Load(); n != 0 {
		t.Errorf("refused ignores opened %d Writes", n)
	}
}
