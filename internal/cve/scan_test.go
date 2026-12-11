package cve_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/quotedprintable"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	cvesqlite "github.com/daniel-vuky/ops-copilot/internal/cve/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	notifysqlite "github.com/daniel-vuky/ops-copilot/internal/notify/adapters/sqlite"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// These tests run the scan handler and the finding changes on the real
// cve store and transactor, on one database with the embedded migrations,
// with fakes for OSV, the feed, the stacks, the projects and the notifier.

// The log messages of ADR 0020 decision 17 and ADR 0018 decision 12.
const (
	scanLine = "cve scan attempt"
	zwLine   = "zero wire fetch"
)

// The exact attribute keys of those lines.
var (
	scanKeys      = []string{"advisories", "duration_ms", "findings", "new", "notified", "outcome", "projects", "queries", "resolved"}
	zwKeys        = []string{"dropped", "duration_ms", "kept", "outcome", "pairs"}
	zwNetworkKeys = []string{"class", "dropped", "duration_ms", "kept", "outcome", "pairs"}
)

// recTx is the database's Transactor, recording each Write and its end.
type recTx struct {
	db     *platformsqlite.DB
	rec    *recorder
	writes atomic.Int32
}

func (r *recTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	r.writes.Add(1)
	r.rec.add("write")
	err := r.db.Write(ctx, fn)
	if err != nil {
		r.rec.add("write:err")
	} else {
		r.rec.add("write:ok")
	}
	return err
}

// recRepo is the real store, recording the scan's calls (with "(w)" when
// inside a Write) and failing ReplaceBriefings with replaceErr.
type recRepo struct {
	*cvesqlite.Store
	rec        *recorder
	replaceErr error
	scanRowErr error
}

func inW(ctx context.Context, name string) string {
	if store.InWrite(ctx) {
		return name + "(w)"
	}
	return name
}

func (r *recRepo) ScanRow(ctx context.Context, jobID int64) (cve.ScanRow, bool, error) {
	r.rec.add(inW(ctx, "ScanRow"))
	if r.scanRowErr != nil {
		return cve.ScanRow{}, false, r.scanRowErr
	}
	return r.Store.ScanRow(ctx, jobID)
}

func (r *recRepo) InsertScan(ctx context.Context, row cve.ScanRow) (int64, error) {
	r.rec.add(inW(ctx, "InsertScan"))
	return r.Store.InsertScan(ctx, row)
}

func (r *recRepo) StoredFindings(ctx context.Context) ([]cve.StoredFinding, error) {
	r.rec.add(inW(ctx, "StoredFindings"))
	return r.Store.StoredFindings(ctx)
}

func (r *recRepo) Apply(ctx context.Context, scanID int64, at time.Time, c cve.Changes) error {
	r.rec.add(inW(ctx, "Apply"))
	return r.Store.Apply(ctx, scanID, at, c)
}

func (r *recRepo) ReplaceBriefings(ctx context.Context, bs []cve.Briefing, fetchedAt time.Time) error {
	r.rec.add(inW(ctx, "ReplaceBriefings"))
	if r.replaceErr != nil {
		return r.replaceErr
	}
	return r.Store.ReplaceBriefings(ctx, bs, fetchedAt)
}

// env is a Service on a real database.
type env struct {
	t     *testing.T
	db    *platformsqlite.DB
	st    *cvesqlite.Store
	repo  *recRepo
	tx    *recTx
	clk   *fakeClock
	rec   *recorder
	adv   *fakeAdvisories
	feed  *fakeBriefings
	stk   *fakeStacks
	prj   *fakeProjects
	ntf   *fakeNotifier
	sched *jobs.Scheduler
	logs  *logSink
	svc   *cve.Service
}

// envOpts change newEnv's Service.
type envOpts struct {
	zeroWire bool
	// notifier, when set, replaces the fake notifier.
	notifier func(e *env) cve.Notifier
	// filter, when set, replaces the pass-through filter.
	filter func(string) (string, error)
}

func openDB(t *testing.T) *platformsqlite.DB {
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
	return db
}

func newEnv(t *testing.T, o envOpts) *env {
	t.Helper()
	db := openDB(t)
	rec := &recorder{}
	clk := &fakeClock{now: testNow}
	st := cvesqlite.NewStore(db)
	e := &env{
		t:    t,
		db:   db,
		st:   st,
		repo: &recRepo{Store: st, rec: rec},
		tx:   &recTx{db: db, rec: rec},
		clk:  clk,
		rec:  rec,
		adv:  &fakeAdvisories{t: t, rec: rec, results: map[cve.Query][]string{}, advisories: map[string]cve.Advisory{}},
		feed: &fakeBriefings{t: t, rec: rec},
		stk:  &fakeStacks{rec: rec},
		prj:  &fakeProjects{projects: map[int64]project{}},
		ntf:  &fakeNotifier{rec: rec},
		logs: &logSink{},
	}
	e.sched = jobs.New(platformsqlite.NewJobStore(db), db, jobs.Options{Clock: clk, Logger: slog.New(slog.DiscardHandler)})
	var notifier cve.Notifier = e.ntf
	if o.notifier != nil {
		notifier = o.notifier(e)
	}
	filter := func(s string) (string, error) { return s, nil }
	if o.filter != nil {
		filter = o.filter
	}
	svc, err := cve.NewService(cve.ServiceDeps{
		Repo:       e.repo,
		Tx:         e.tx,
		Clock:      clk,
		Jobs:       e.sched,
		Advisories: e.adv,
		Scorer:     numberScorer{},
		Briefings:  e.feed,
		ZeroWire:   o.zeroWire,
		Stacks:     e.stk,
		Projects:   e.prj,
		Notifier:   notifier,
		Filter:     filter,
		Location:   time.UTC,
		Logger:     slog.New(e.logs),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := e.sched.Register(svc.ScanKind()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	e.svc = svc
	return e
}

// addProject inserts a project and gives the fake its name and recipients.
func (e *env) addProject(name string, rcpts ...string) int64 {
	e.t.Helper()
	var id int64
	err := e.db.Write(e.t.Context(), func(ctx context.Context) error {
		q, err := e.db.WriteTx(ctx)
		if err != nil {
			return err
		}
		res, err := q.ExecContext(ctx,
			"INSERT INTO projects (name, builtin, created_at, updated_at) VALUES (?, 0, ?, ?)", name, testNow, testNow)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		e.t.Fatalf("add project: %v", err)
	}
	e.prj.mu.Lock()
	e.prj.projects[id] = project{name: name, rcpts: rcpts}
	e.prj.mu.Unlock()
	return id
}

// pkg declares a package version in project's stack.
func (e *env) pkg(projectID int64, eco stacks.Ecosystem, name, version string) {
	e.stk.pkgs = append(e.stk.pkgs, stacks.ScanPackage{
		ProjectID: projectID, Ecosystem: eco, Name: name, Version: version, Source: stacks.SourceByHand,
	})
}

// returns makes OSV answer ids for one package version.
func (e *env) returns(eco stacks.Ecosystem, name, version string, ids ...string) {
	e.adv.mu.Lock()
	defer e.adv.mu.Unlock()
	e.adv.results[cve.Query{Ecosystem: eco, Name: name, Version: version}] = ids
}

// advisory makes OSV hold advisory id: its aliases, a score (a decimal
// string the fake scorer reads, "" for none) and fixed events for key.
func (e *env) advisory(id string, aliases []string, key cve.PackageKey, score string, fixed ...string) {
	var vs []cve.Vector
	if score != "" {
		vs = []cve.Vector{{Type: cve.VectorV3, Vector: score}}
	}
	e.adv.mu.Lock()
	defer e.adv.mu.Unlock()
	e.adv.advisories[id] = cve.Advisory{
		ID: id, Summary: "Invented summary of " + id, Aliases: aliases,
		Packages: map[cve.PackageKey]cve.PackageDetail{key: {Vectors: vs, Fixed: fixed}},
	}
}

// run runs one attempt of scan job jobID.
func (e *env) run(jobID int64) error {
	return e.svc.ScanKind().Handler(e.t.Context(), jobs.Job{ID: jobID, Kind: cve.KindScan, Attempt: 1, MaxAttempts: 3})
}

// mustRun runs scan job jobID and fails the test on error.
func (e *env) mustRun(jobID int64) {
	e.t.Helper()
	if err := e.run(jobID); err != nil {
		e.t.Fatalf("scan job %d: %v", jobID, err)
	}
}

// stored returns every finding row.
func (e *env) stored() []cve.StoredFinding {
	e.t.Helper()
	var out []cve.StoredFinding
	err := e.db.Write(e.t.Context(), func(ctx context.Context) error {
		var err error
		out, err = e.st.StoredFindings(ctx)
		return err
	})
	if err != nil {
		e.t.Fatalf("StoredFindings: %v", err)
	}
	return out
}

// count returns the rows of table.
func (e *env) count(table string) int {
	e.t.Helper()
	var n int
	if err := e.db.Reader().QueryRowContext(e.t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
		e.t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// scanRow returns job jobID's cve_scans row.
func (e *env) scanRow(jobID int64) (cve.ScanRow, bool) {
	e.t.Helper()
	r, ok, err := e.st.ScanRow(e.t.Context(), jobID)
	if err != nil {
		e.t.Fatalf("ScanRow: %v", err)
	}
	return r, ok
}

// finding returns finding id as the service answers it.
func (e *env) finding(id int64) cve.FindingView {
	e.t.Helper()
	f, err := e.svc.Finding(e.t.Context(), id)
	if err != nil {
		e.t.Fatalf("Finding %d: %v", id, err)
	}
	return f
}

// lastLine returns the last line with message msg, failing when none.
func (e *env) lastLine(msg string) logRecord {
	e.t.Helper()
	ls := e.logs.lines(msg)
	if len(ls) == 0 {
		e.t.Fatalf("no %q line; logs:\n%s", msg, e.logs.text())
	}
	return ls[len(ls)-1]
}

func npmKey(name string) cve.PackageKey { return cve.PackageKey{Ecosystem: stacks.Npm, Name: name} }

func intp(n int) *int { return &n }

// basicStack declares two projects: shop (left-pad 1.0.0, an Other entry
// and an unknown version) and blog (left-pad 1.0.0 and requests 2.0.0).
// left-pad has two advisories that list each other, requests one with no
// score.
func basicStack(e *env) (shop, blog int64) {
	shop = e.addProject("shop", "dev@example.com")
	blog = e.addProject("blog")
	e.pkg(shop, stacks.Npm, "left-pad", "1.0.0")
	e.pkg(shop, stacks.Other, "inhouse-lib", "1.0")
	e.pkg(shop, stacks.Npm, "right-pad", "")
	e.pkg(blog, stacks.Npm, "left-pad", "1.0.0")
	e.pkg(blog, stacks.PyPI, "requests", "2.0.0")
	e.returns(stacks.Npm, "left-pad", "1.0.0", "GHSA-aaaa-bbbb-cccc", "CVE-2026-10001")
	e.returns(stacks.PyPI, "requests", "2.0.0", "PYSEC-2026-1")
	e.advisory("GHSA-aaaa-bbbb-cccc", []string{"CVE-2026-10001"}, npmKey("left-pad"), "9.8", "1.0.1")
	e.advisory("CVE-2026-10001", []string{"GHSA-aaaa-bbbb-cccc"}, npmKey("left-pad"), "7.5")
	e.advisory("PYSEC-2026-1", nil, cve.PackageKey{Ecosystem: stacks.PyPI, Name: "requests"}, "")
	return shop, blog
}

// TestScanStoresFindingsAndNotifies checks ADR 0020 decisions 3 and 11:
// one Query of the distinct queries (Other and unknown versions left
// out), each advisory read once, then one Write holding the scan row,
// the findings and one Queue per project with New findings, with the
// project's name and recipients read inside it.
func TestScanStoresFindingsAndNotifies(t *testing.T) {
	e := newEnv(t, envOpts{})
	shop, blog := basicStack(e)
	e.adv.onQuery = func() { e.clk.Advance(time.Minute) }

	e.mustRun(1)

	wantQueries := [][]cve.Query{{
		{Ecosystem: stacks.Npm, Name: "left-pad", Version: "1.0.0"},
		{Ecosystem: stacks.PyPI, Name: "requests", Version: "2.0.0"},
	}}
	if !reflect.DeepEqual(e.adv.queries, wantQueries) {
		t.Errorf("queries = %+v, want %+v", e.adv.queries, wantQueries)
	}
	gets := slices.Clone(e.adv.gets)
	slices.Sort(gets)
	if want := []string{"CVE-2026-10001", "GHSA-aaaa-bbbb-cccc", "PYSEC-2026-1"}; !reflect.DeepEqual(gets, want) {
		t.Errorf("gets = %v, want %v", gets, want)
	}
	if got := e.adv.getPkgs["GHSA-aaaa-bbbb-cccc"]; !reflect.DeepEqual(got, []cve.PackageKey{npmKey("left-pad")}) {
		t.Errorf("Get packages = %+v", got)
	}

	wantCalls := []string{"ScanRow", "stacks", "query", "write", "InsertScan(w)", "StoredFindings(w)", "Apply(w)", "queue", "queue", "write:ok"}
	if got := e.rec.list(); !reflect.DeepEqual(got, wantCalls) {
		t.Errorf("calls = %v, want %v", got, wantCalls)
	}

	row, ok := e.scanRow(1)
	finished := testNow.Add(time.Minute)
	want := cve.ScanRow{
		ID: row.ID, JobID: 1, StartedAt: testNow, FinishedAt: finished, Outcome: cve.OutcomeOK,
		Projects: intp(2), Packages: intp(3), Advisories: intp(3), NewCount: intp(3), ResolvedCount: intp(0),
	}
	if !ok || !reflect.DeepEqual(row, want) {
		t.Errorf("scan row = %+v, want %+v", row, want)
	}

	fs := e.stored()
	type brief struct {
		project       int64
		pkg, advisory string
		sev           cve.Severity
		fixed         string
	}
	var got []brief
	for _, f := range fs {
		b := brief{f.ProjectID, f.Package, f.AdvisoryID, f.Severity, ""}
		if f.Fixed != nil {
			b.fixed = *f.Fixed
		}
		if f.State != cve.Open || f.NewScanID != row.ID || f.LastSeenScanID != row.ID {
			t.Errorf("finding %d: state %s new %d last %d", f.ID, f.State, f.NewScanID, f.LastSeenScanID)
		}
		got = append(got, b)
	}
	wantF := []brief{
		{shop, "left-pad", "GHSA-aaaa-bbbb-cccc", cve.Critical, "1.0.1"},
		{blog, "left-pad", "GHSA-aaaa-bbbb-cccc", cve.Critical, "1.0.1"},
		{blog, "requests", "PYSEC-2026-1", cve.Medium, ""},
	}
	if !reflect.DeepEqual(got, wantF) {
		t.Errorf("findings = %+v, want %+v", got, wantF)
	}
	if v := e.finding(fs[0].ID); !v.FirstSeenAt.Equal(finished) {
		t.Errorf("first_seen_at = %v, want the results Write's time %v", v.FirstSeenAt, finished)
	}

	qs := e.ntf.list()
	if len(qs) != 2 {
		t.Fatalf("Queue calls = %+v, want 2", qs)
	}
	if !qs[0].inWrite || !qs[1].inWrite {
		t.Errorf("Queue outside the results Write")
	}
	wantN := notify.Notification{
		Kind: notify.KindCVE, Title: "New CVE findings in shop", Severity: "critical", Project: "shop",
		Summary: "1 new finding: 1 critical.", LinkPath: fmt.Sprintf("/cve/projects/%d", shop),
	}
	if !reflect.DeepEqual(qs[0].n, wantN) || !reflect.DeepEqual(qs[0].recipients, []string{"dev@example.com"}) {
		t.Errorf("Queue[0] = %+v", qs[0])
	}
	if qs[1].n.Summary != "2 new findings: 1 critical, 1 medium." || qs[1].n.Project != "blog" || len(qs[1].recipients) != 0 {
		t.Errorf("Queue[1] = %+v", qs[1])
	}
	for i, w := range e.prj.inWrite {
		if !w {
			t.Errorf("NameAndRecipients call %d outside the Write", i)
		}
	}

	l := e.lastLine(scanLine)
	wantAttrs := map[string]string{
		"outcome": "ok", "projects": "2", "queries": "2", "advisories": "3", "findings": "3",
		"new": "3", "resolved": "0", "notified": "2", "duration_ms": "60000",
	}
	if !reflect.DeepEqual(l.attrs, wantAttrs) {
		t.Errorf("scan line = %v, want %v", l.attrs, wantAttrs)
	}
	if n := len(e.logs.lines(zwLine)); n != 0 {
		t.Errorf("Zero Wire off logged %d lines", n)
	}
	if e.feed.callCount() != 0 {
		t.Errorf("Zero Wire off fetched the feed")
	}
}

// TestScanResolvesAndNotifiesOnlyNew checks ADR 0020 decisions 11 and 12
// and ADR 0004 §5: a later scan touches what it finds again, resolves what
// it does not, and queues nothing for a project without New findings; an
// ignored finding is never counted, even when found again.
func TestScanResolvesAndNotifiesOnlyNew(t *testing.T) {
	e := newEnv(t, envOpts{})
	shop, blog := basicStack(e)
	e.mustRun(1)
	first := e.stored()

	// requests leaves blog's stack; the shop finding is ignored.
	e.stk.pkgs = slices.DeleteFunc(e.stk.pkgs, func(p stacks.ScanPackage) bool { return p.Name == "requests" })
	if _, err := e.svc.Ignore(t.Context(), first[0].ID, "dev@example.com", "accepted"); err != nil {
		t.Fatalf("Ignore: %v", err)
	}
	e.clk.Advance(24 * time.Hour)
	e.mustRun(2)

	if n := len(e.ntf.list()); n != 2 {
		t.Errorf("Queue calls after a scan with no New finding = %d, want still 2", n)
	}
	row, _ := e.scanRow(2)
	if *row.NewCount != 0 || *row.ResolvedCount != 1 {
		t.Errorf("scan 2 counts new %d resolved %d", *row.NewCount, *row.ResolvedCount)
	}
	byID := map[int64]cve.StoredFinding{}
	for _, f := range e.stored() {
		byID[f.ID] = f
	}
	if f := byID[first[0].ID]; f.State != cve.Ignored || f.LastSeenScanID != row.ID {
		t.Errorf("ignored finding = %+v", f)
	}
	if f := byID[first[1].ID]; f.State != cve.Open || f.LastSeenScanID != row.ID || f.NewScanID == row.ID {
		t.Errorf("touched finding = %+v", f)
	}
	if f := byID[first[2].ID]; f.State != cve.Resolved || f.ResolvedAt == nil || !f.ResolvedAt.Equal(e.clk.Now()) {
		t.Errorf("resolved finding = %+v", f)
	}
	if l := e.lastLine(scanLine); l.attrs["new"] != "0" || l.attrs["resolved"] != "1" || l.attrs["notified"] != "0" {
		t.Errorf("scan 2 line = %v", l.attrs)
	}

	// requests comes back: reopened and New, so blog is notified; a new
	// shop advisory makes shop's only New finding.
	e.pkg(blog, stacks.PyPI, "requests", "2.0.0")
	e.pkg(shop, stacks.Npm, "is-odd", "3.0.0")
	e.returns(stacks.Npm, "is-odd", "3.0.0", "GHSA-dddd-eeee-ffff")
	e.advisory("GHSA-dddd-eeee-ffff", nil, npmKey("is-odd"), "5.0")
	e.mustRun(3)
	qs := e.ntf.list()
	if len(qs) != 4 || qs[2].n.Summary != "1 new finding: 1 medium." || qs[2].n.Project != "shop" ||
		qs[3].n.Summary != "1 new finding: 1 medium." || qs[3].n.Project != "blog" {
		t.Errorf("Queue calls after scan 3 = %+v", qs)
	}
}

// TestScanQueueErrorRollsBack checks ADR 0020 decision 11.5: a Queue error
// returns from the Write, so neither the scan row nor any finding is kept,
// and the attempt fails (retryable) with outcome store.
func TestScanQueueErrorRollsBack(t *testing.T) {
	e := newEnv(t, envOpts{})
	basicStack(e)
	e.ntf.err = errors.New("notify: store notification: disk full")

	err := e.run(1)
	if err == nil || isPermanent(err) {
		t.Fatalf("scan with a Queue error = %v, want a retryable error", err)
	}
	if _, ok := e.scanRow(1); ok {
		t.Errorf("scan row kept after a Queue error")
	}
	if n := e.count("cve_findings"); n != 0 {
		t.Errorf("%d findings kept after a Queue error", n)
	}
	if n := e.count("cve_scans"); n != 0 {
		t.Errorf("%d scan rows kept after a Queue error", n)
	}
	if l := e.lastLine(scanLine); l.attrs["outcome"] != "store" {
		t.Errorf("outcome = %q, want store", l.attrs["outcome"])
	}
}

// TestScanRerunAfterLostFinish checks ADR 0020 decision 3.2: an attempt of
// a job whose results are already stored queries nothing, queues nothing,
// keeps the New marks, stores a good fetch's briefings and logs
// done_before.
func TestScanRerunAfterLostFinish(t *testing.T) {
	e := newEnv(t, envOpts{zeroWire: true})
	basicStack(e)
	e.feed.res = cve.FeedResult{
		Briefings: []cve.Briefing{{Slug: "invented-one", Title: "Invented briefing", ReviewedAt: testNow, CVEs: []string{"CVE-2026-10001"}}},
		Kept:      1, Pairs: 1,
	}
	e.mustRun(1)
	before := e.stored()
	newBefore, err := e.svc.List(t.Context(), cve.ListFilter{State: cve.FilterNew})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	queries, queued := e.adv.queryCount(), len(e.ntf.list())

	e.rec.mu.Lock()
	e.rec.calls = nil
	e.rec.mu.Unlock()
	e.feed.res.Briefings[0].Title = "Invented briefing, revised"
	e.clk.Advance(time.Hour)
	e.mustRun(1)

	wantCalls := []string{"fetch", "ScanRow", "write", "ReplaceBriefings(w)", "write:ok"}
	if got := e.rec.list(); !reflect.DeepEqual(got, wantCalls) {
		t.Errorf("calls = %v, want %v", got, wantCalls)
	}
	if e.adv.queryCount() != queries || len(e.ntf.list()) != queued {
		t.Errorf("rerun queried OSV or queued a notification")
	}
	if after := e.stored(); !reflect.DeepEqual(after, before) {
		t.Errorf("findings changed: %+v, want %+v", after, before)
	}
	newAfter, err := e.svc.List(t.Context(), cve.ListFilter{State: cve.FilterNew})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if newAfter.Total != newBefore.Total || newAfter.Total != 3 {
		t.Errorf("New findings %d, before %d", newAfter.Total, newBefore.Total)
	}
	if at, ok, _ := e.svc.LastFetched(t.Context()); !ok || !at.Equal(testNow.Add(time.Hour)) {
		t.Errorf("LastFetched = %v, %v; want the rerun's fetch", at, ok)
	}
	l := e.lastLine(scanLine)
	if l.attrs["outcome"] != "done_before" || !reflect.DeepEqual(keys(l), scanKeys) {
		t.Errorf("scan line = %v", l.attrs)
	}
	if z := e.lastLine(zwLine); z.attrs["outcome"] != "ok" {
		t.Errorf("Zero Wire line = %v", z.attrs)
	}
}

// TestScanOSVFailureWritesNothing checks ADR 0020 decision 3: an OSV
// failure (a bad answer, a failed read, a panic in the adapter) fails the
// attempt, retryably, before any Write, so no finding of an earlier scan
// is resolved by a scan that did not ask about it.
func TestScanOSVFailureWritesNothing(t *testing.T) {
	for name, setup := range map[string]func(e *env){
		"query": func(e *env) {
			e.adv.queryFn = func(context.Context, []cve.Query) ([][]string, error) {
				return nil, errors.New("osv: querybatch: bad answer")
			}
		},
		"get": func(e *env) {
			e.adv.getFn = func(context.Context, string, []cve.PackageKey) (cve.Advisory, bool, error) {
				return cve.Advisory{}, false, errors.New("osv: vuln: status 500")
			}
		},
		"panic": func(e *env) {
			e.adv.getFn = func(context.Context, string, []cve.PackageKey) (cve.Advisory, bool, error) {
				panic("adapter bug")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, envOpts{})
			basicStack(e)
			e.mustRun(1)
			before := e.stored()
			setup(e)
			e.clk.Advance(24 * time.Hour)

			err := e.run(2)
			if err == nil || isPermanent(err) {
				t.Fatalf("scan = %v, want a retryable error", err)
			}
			if _, ok := e.scanRow(2); ok {
				t.Errorf("failed attempt wrote a scan row")
			}
			if after := e.stored(); !reflect.DeepEqual(after, before) {
				t.Errorf("failed attempt changed findings")
			}
			if l := e.lastLine(scanLine); l.attrs["outcome"] != "osv" {
				t.Errorf("outcome = %q, want osv", l.attrs["outcome"])
			}
		})
	}
}

// TestScanAnswerTooLargeIsPermanent checks ADR 0020 decision 5: a size
// bound from the adapter fails the attempt permanently, outcome osv.
func TestScanAnswerTooLargeIsPermanent(t *testing.T) {
	for name, setup := range map[string]func(e *env){
		"query": func(e *env) {
			e.adv.queryFn = func(context.Context, []cve.Query) ([][]string, error) {
				return nil, fmt.Errorf("osv: querybatch: %w", cve.ErrAnswerTooLarge)
			}
		},
		"get": func(e *env) {
			e.adv.getFn = func(context.Context, string, []cve.PackageKey) (cve.Advisory, bool, error) {
				return cve.Advisory{}, false, fmt.Errorf("osv: vuln: %w", cve.ErrAnswerTooLarge)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, envOpts{})
			basicStack(e)
			setup(e)
			err := e.run(1)
			if !isPermanent(err) || !errors.Is(err, cve.ErrAnswerTooLarge) {
				t.Fatalf("scan = %v, want permanent ErrAnswerTooLarge", err)
			}
			if n := e.count("cve_scans"); n != 0 {
				t.Errorf("%d scan rows written", n)
			}
			if l := e.lastLine(scanLine); l.attrs["outcome"] != "osv" {
				t.Errorf("outcome = %q, want osv", l.attrs["outcome"])
			}
		})
	}
}

// TestScanWithNoQueries checks ADR 0020 decision 3.3: Other entries and
// unknown versions are never queried; a scan with nothing to ask calls no
// Advisories method and still stores an ok row with zero counts.
func TestScanWithNoQueries(t *testing.T) {
	e := newEnv(t, envOpts{})
	p := e.addProject("shop")
	e.pkg(p, stacks.Other, "inhouse-lib", "1.0")
	e.pkg(p, stacks.Npm, "left-pad", "")
	e.mustRun(1)
	if e.adv.queryCount() != 0 || e.adv.getCount() != 0 {
		t.Errorf("Advisories called with no query")
	}
	row, ok := e.scanRow(1)
	if !ok || *row.Projects != 0 || *row.Packages != 0 || *row.Advisories != 0 {
		t.Errorf("scan row = %+v", row)
	}
}

// TestScanDedupesAndSkipsWithdrawn checks ADR 0020 decisions 3 and 6:
// distinct queries across projects and sources, an advisory read once with
// every package that returned it, and a withdrawn one skipped.
func TestScanDedupesAndSkipsWithdrawn(t *testing.T) {
	e := newEnv(t, envOpts{})
	a, b := e.addProject("alpha"), e.addProject("beta")
	e.pkg(a, stacks.Npm, "left-pad", "1.0.0")
	e.pkg(a, stacks.Npm, "left-pad", "1.0.0") // a second source
	e.pkg(b, stacks.Npm, "left-pad", "1.0.0")
	e.pkg(b, stacks.Npm, "left-pad", "1.1.0")
	e.pkg(b, stacks.Npm, "pad-utils", "2.0.0")
	e.returns(stacks.Npm, "left-pad", "1.0.0", "GHSA-wwww-wwww-wwww", "GHSA-aaaa-bbbb-cccc")
	e.returns(stacks.Npm, "left-pad", "1.1.0", "GHSA-aaaa-bbbb-cccc")
	e.returns(stacks.Npm, "pad-utils", "2.0.0", "GHSA-aaaa-bbbb-cccc")
	e.advisory("GHSA-aaaa-bbbb-cccc", nil, npmKey("left-pad"), "8.0", "1.2.0")
	// GHSA-wwww-wwww-wwww is not held: withdrawn.

	e.mustRun(1)
	if len(e.adv.queries) != 1 || len(e.adv.queries[0]) != 3 {
		t.Errorf("queries = %+v, want 3 distinct", e.adv.queries)
	}
	gets := slices.Clone(e.adv.gets)
	slices.Sort(gets)
	if !reflect.DeepEqual(gets, []string{"GHSA-aaaa-bbbb-cccc", "GHSA-wwww-wwww-wwww"}) {
		t.Errorf("gets = %v", gets)
	}
	pkgs := e.adv.getPkgs["GHSA-aaaa-bbbb-cccc"]
	if want := []cve.PackageKey{npmKey("left-pad"), npmKey("pad-utils")}; !reflect.DeepEqual(pkgs, want) {
		t.Errorf("Get packages = %+v, want %+v", pkgs, want)
	}
	fs := e.stored()
	if len(fs) != 3 {
		t.Fatalf("findings = %+v, want 3", fs)
	}
	for _, f := range fs {
		if f.AdvisoryID != "GHSA-aaaa-bbbb-cccc" {
			t.Errorf("finding of %s", f.AdvisoryID)
		}
	}
	row, _ := e.scanRow(1)
	if *row.Projects != 2 || *row.Packages != 4 || *row.Advisories != 1 {
		t.Errorf("scan row counts = %d %d %d", *row.Projects, *row.Packages, *row.Advisories)
	}
}

// TestScanBounds checks ADR 0020 decision 4: past each bound the attempt
// fails permanently and writes nothing.
func TestScanBounds(t *testing.T) {
	ids := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("GHSA-%05d", i)
		}
		return out
	}
	for _, tc := range []struct {
		name  string
		setup func(e *env)
		want  error
	}{
		{"packages", func(e *env) {
			e.stk.each = func(fn func(stacks.ScanPackage) error) error {
				for i := range cve.MaxQueries + 1 {
					if err := fn(stacks.ScanPackage{ProjectID: 1 + int64(i%3), Ecosystem: stacks.Npm,
						Name: fmt.Sprintf("pkg-%d", i), Version: "1.0.0", Source: stacks.SourceByHand}); err != nil {
						return err
					}
				}
				return nil
			}
		}, cve.ErrTooManyPackages},
		{"advisories", func(e *env) {
			e.pkg(1, stacks.Npm, "left-pad", "1.0.0")
			e.returns(stacks.Npm, "left-pad", "1.0.0", ids(cve.MaxAdvisories+1)...)
		}, cve.ErrTooManyAdvisories},
		{"pairs", func(e *env) {
			// 50 x 10,000 + 1 = 500,001 pairs, 10,000 advisories.
			shared := ids(cve.MaxAdvisories)
			for i := range 50 {
				name := fmt.Sprintf("pkg-%d", i)
				e.pkg(1, stacks.Npm, name, "1.0.0")
				e.returns(stacks.Npm, name, "1.0.0", shared...)
			}
			e.pkg(1, stacks.Npm, "pkg-last", "1.0.0")
			e.returns(stacks.Npm, "pkg-last", "1.0.0", shared[0])
		}, cve.ErrTooManyAdvisories},
		{"fixed events", func(e *env) {
			e.pkg(1, stacks.Npm, "left-pad", "1.0.0")
			e.returns(stacks.Npm, "left-pad", "1.0.0", "GHSA-aaaa-bbbb-cccc")
			fixed := make([]string, cve.MaxFixedEvents+1)
			for i := range fixed {
				fixed[i] = "9.9.9"
			}
			e.advisory("GHSA-aaaa-bbbb-cccc", nil, npmKey("left-pad"), "5.0", fixed...)
		}, cve.ErrTooManyAdvisories},
		{"findings", func(e *env) {
			all := ids(cve.MaxAdvisories)
			for _, id := range all {
				e.advisory(id, nil, npmKey("left-pad"), "5.0")
			}
			e.advisory(all[0], nil, npmKey("pad-utils"), "5.0")
			e.returns(stacks.Npm, "left-pad", "1.0.0", all...)
			e.returns(stacks.Npm, "pad-utils", "1.0.0", all[0])
			for p := range int64(5) {
				e.pkg(p+1, stacks.Npm, "left-pad", "1.0.0")
			}
			e.pkg(6, stacks.Npm, "pad-utils", "1.0.0") // the 50,001st
		}, cve.ErrTooManyFindings},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, envOpts{})
			tc.setup(e)
			err := e.run(1)
			if !isPermanent(err) || !errors.Is(err, tc.want) {
				t.Fatalf("scan = %v, want permanent %v", err, tc.want)
			}
			if n := e.count("cve_scans") + e.count("cve_findings"); n != 0 {
				t.Errorf("%d rows written", n)
			}
			if e.rec.has("write") {
				t.Errorf("a Write was opened")
			}
			if l := e.lastLine(scanLine); l.attrs["outcome"] != "too_many" {
				t.Errorf("outcome = %q, want too_many", l.attrs["outcome"])
			}
		})
	}
}

// TestScanReadsAtMostFourAdvisoriesAtOnce checks ADR 0020 decision 5:
// never more than 4 Gets in flight.
func TestScanReadsAtMostFourAdvisoriesAtOnce(t *testing.T) {
	e := newEnv(t, envOpts{})
	p := e.addProject("shop")
	e.pkg(p, stacks.Npm, "left-pad", "1.0.0")
	var ids []string
	for i := range 24 {
		id := fmt.Sprintf("GHSA-%04d", i)
		ids = append(ids, id)
		e.advisory(id, nil, npmKey("left-pad"), "5.0")
	}
	e.returns(stacks.Npm, "left-pad", "1.0.0", ids...)
	e.adv.getFn = func(_ context.Context, id string, pkgs []cve.PackageKey) (cve.Advisory, bool, error) {
		time.Sleep(2 * time.Millisecond)
		return cve.Advisory{ID: id, Packages: map[cve.PackageKey]cve.PackageDetail{pkgs[0]: {}}}, true, nil
	}
	e.mustRun(1)
	if e.adv.maxFlight > 4 || e.adv.maxFlight < 1 {
		t.Errorf("max Gets in flight = %d, want 1 to 4", e.adv.maxFlight)
	}
	if n := e.adv.getCount(); n != 24 {
		t.Errorf("Gets = %d, want 24", n)
	}
}

// TestScanFirstGetErrorStopsEveryWorker checks the pool: the first error
// cancels the Gets in flight and stops the rest, and every Get has
// returned when the handler returns.
func TestScanFirstGetErrorStopsEveryWorker(t *testing.T) {
	e := newEnv(t, envOpts{})
	p := e.addProject("shop")
	e.pkg(p, stacks.Npm, "left-pad", "1.0.0")
	var ids []string
	for i := range 20 {
		ids = append(ids, fmt.Sprintf("GHSA-%04d", i))
	}
	e.returns(stacks.Npm, "left-pad", "1.0.0", ids...)
	var entered, exited atomic.Int32
	e.adv.getFn = func(ctx context.Context, id string, _ []cve.PackageKey) (cve.Advisory, bool, error) {
		entered.Add(1)
		defer exited.Add(1)
		if id == "GHSA-0002" {
			return cve.Advisory{}, false, errors.New("osv: vuln: status 500")
		}
		select {
		case <-ctx.Done():
			return cve.Advisory{}, false, fmt.Errorf("osv: vuln: %w", ctx.Err())
		case <-time.After(5 * time.Second):
			return cve.Advisory{}, false, errors.New("not cancelled")
		}
	}
	start := time.Now()
	err := e.run(1)
	if err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Errorf("scan = %v, want the first error", err)
	}
	if entered.Load() != exited.Load() {
		t.Errorf("Gets still running after the handler returned: %d entered, %d exited", entered.Load(), exited.Load())
	}
	if n := entered.Load(); n >= 20 {
		t.Errorf("%d Gets ran after the first error", n)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("handler took %v; the error did not cancel the rest", d)
	}
}

// TestIgnoreDuringScanStaysIgnored checks ADR 0020 decisions 11.2 and 12:
// a finding ignored while a scan waits on OSV stays ignored, because the
// results Write reads the stored rows inside it.
func TestIgnoreDuringScanStaysIgnored(t *testing.T) {
	e := newEnv(t, envOpts{})
	basicStack(e)
	e.mustRun(1)
	target := e.stored()[0]

	entered, release := make(chan struct{}), make(chan struct{})
	e.adv.queryFn = func(_ context.Context, qs []cve.Query) ([][]string, error) {
		close(entered)
		<-release
		e.adv.mu.Lock()
		defer e.adv.mu.Unlock()
		out := make([][]string, len(qs))
		for i, q := range qs {
			out[i] = e.adv.results[q]
		}
		return out, nil
	}
	done := make(chan error, 1)
	go func() { done <- e.run(2) }()
	<-entered
	if _, err := e.svc.Ignore(t.Context(), target.ID, "dev@example.com", "accepted risk"); err != nil {
		t.Fatalf("Ignore during the scan: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("scan: %v", err)
	}
	row, _ := e.scanRow(2)
	f := e.finding(target.ID)
	if f.State != cve.Ignored || f.LastSeenScanID != row.ID || f.IgnoreReason != "accepted risk" {
		t.Errorf("finding after the scan = %+v", f)
	}
}

// TestScanKeepsIdentityAcrossNewRecord checks ADR 0020 decision 9: when
// OSV adds a GHSA record listing a stored finding's id as an alias, the
// row continues with its id, state, ignore and first-seen date, and
// nobody is notified again.
func TestScanKeepsIdentityAcrossNewRecord(t *testing.T) {
	e := newEnv(t, envOpts{})
	p := e.addProject("shop", "dev@example.com")
	key := cve.PackageKey{Ecosystem: stacks.PyPI, Name: "requests"}
	e.pkg(p, stacks.PyPI, "requests", "2.0.0")
	e.returns(stacks.PyPI, "requests", "2.0.0", "PYSEC-2026-1")
	e.advisory("PYSEC-2026-1", []string{"CVE-2026-20002"}, key, "6.0")
	e.mustRun(1)
	before := e.stored()[0]
	if _, err := e.svc.Ignore(t.Context(), before.ID, "dev@example.com", "accepted"); err != nil {
		t.Fatalf("Ignore: %v", err)
	}

	e.returns(stacks.PyPI, "requests", "2.0.0", "GHSA-gggg-hhhh-iiii", "PYSEC-2026-1")
	e.advisory("GHSA-gggg-hhhh-iiii", []string{"PYSEC-2026-1", "CVE-2026-20002"}, key, "9.1")
	e.clk.Advance(24 * time.Hour)
	e.mustRun(2)

	fs := e.stored()
	if len(fs) != 1 || fs[0].ID != before.ID || fs[0].AdvisoryID != "PYSEC-2026-1" || fs[0].State != cve.Ignored ||
		fs[0].Severity != cve.Critical {
		t.Errorf("findings = %+v", fs)
	}
	if v := e.finding(before.ID); !v.FirstSeenAt.Equal(testNow) {
		t.Errorf("first_seen_at = %v, want %v", v.FirstSeenAt, testNow)
	}
	if n := len(e.ntf.list()); n != 1 {
		t.Errorf("Queue calls = %d, want 1", n)
	}
}

// zwFeed is a good feed result naming the basic stack's CVE.
func zwFeed() cve.FeedResult {
	return cve.FeedResult{
		Briefings: []cve.Briefing{{Slug: "invented-slug", Title: "Invented title", ReviewedAt: testNow, CVEs: []string{"CVE-2026-10001"}}},
		Kept:      1, Dropped: 2, Pairs: 1,
	}
}

// TestScanBriefings checks ADR 0018 decisions 4, 8 and 12: the feed is
// fetched first and stored after the results; a failed fetch or a failed
// briefings Write never fails the scan and keeps the stored briefings;
// a good fetch whose results were not stored logs not_stored; off never
// fetches and logs no Zero Wire line.
func TestScanBriefings(t *testing.T) {
	t.Run("stored after results", func(t *testing.T) {
		e := newEnv(t, envOpts{zeroWire: true})
		basicStack(e)
		e.feed.res = zwFeed()
		e.mustRun(1)
		calls := e.rec.list()
		want := []string{"fetch", "ScanRow", "stacks", "query", "write", "InsertScan(w)", "StoredFindings(w)", "Apply(w)",
			"queue", "queue", "write:ok", "write", "ReplaceBriefings(w)", "write:ok"}
		if !reflect.DeepEqual(calls, want) {
			t.Errorf("calls = %v, want %v", calls, want)
		}
		at, ok, err := e.svc.LastFetched(t.Context())
		if err != nil || !ok || !at.Equal(testNow) {
			t.Errorf("LastFetched = %v, %v, %v", at, ok, err)
		}
		z := e.lastLine(zwLine)
		wantZ := map[string]string{"outcome": "ok", "kept": "1", "dropped": "2", "pairs": "1", "duration_ms": "0"}
		if !reflect.DeepEqual(z.attrs, wantZ) {
			t.Errorf("Zero Wire line = %v, want %v", z.attrs, wantZ)
		}
		if fs := e.stored(); e.finding(fs[0].ID).ZeroWire == nil {
			t.Errorf("finding has no Zero Wire mark")
		}
	})

	t.Run("fetch failure", func(t *testing.T) {
		e := newEnv(t, envOpts{zeroWire: true})
		basicStack(e)
		e.feed.res = zwFeed()
		e.mustRun(1)
		e.feed.err = &cve.FeedError{Outcome: "network", Class: "timeout", Kept: 3}
		e.clk.Advance(24 * time.Hour)
		e.mustRun(2)
		if row, ok := e.scanRow(2); !ok || row.Outcome != cve.OutcomeOK {
			t.Errorf("scan after a failed fetch = %+v, %v", row, ok)
		}
		if e.rec.has("ReplaceBriefings(w)") && strings.Count(strings.Join(e.rec.list(), ","), "ReplaceBriefings") != 1 {
			t.Errorf("briefings replaced after a failed fetch")
		}
		if at, ok, _ := e.svc.LastFetched(t.Context()); !ok || !at.Equal(testNow) {
			t.Errorf("stored briefings not kept: %v, %v", at, ok)
		}
		z := e.lastLine(zwLine)
		wantZ := map[string]string{"outcome": "network", "class": "timeout", "kept": "3", "dropped": "0", "pairs": "0", "duration_ms": "0"}
		if !reflect.DeepEqual(z.attrs, wantZ) {
			t.Errorf("Zero Wire line = %v, want %v", z.attrs, wantZ)
		}
		if n := len(e.logs.lines(zwLine)); n != 2 {
			t.Errorf("Zero Wire lines = %d, want one per attempt", n)
		}
	})

	t.Run("briefings write failure", func(t *testing.T) {
		e := newEnv(t, envOpts{zeroWire: true})
		basicStack(e)
		e.feed.res = zwFeed()
		e.repo.replaceErr = errors.New("cve: replace briefings: disk full")
		e.mustRun(1)
		if _, ok := e.scanRow(1); !ok {
			t.Errorf("scan results not kept")
		}
		if z := e.lastLine(zwLine); z.attrs["outcome"] != "store" || !reflect.DeepEqual(keys(z), zwKeys) {
			t.Errorf("Zero Wire line = %v", z.attrs)
		}
		if l := e.lastLine(scanLine); l.attrs["outcome"] != "ok" {
			t.Errorf("scan line = %v", l.attrs)
		}
	})

	t.Run("results not stored", func(t *testing.T) {
		e := newEnv(t, envOpts{zeroWire: true})
		basicStack(e)
		e.feed.res = zwFeed()
		e.ntf.err = errors.New("notify: store notification: disk full")
		if err := e.run(1); err == nil {
			t.Fatalf("scan with a Queue error succeeded")
		}
		if e.rec.has("ReplaceBriefings(w)") {
			t.Errorf("briefings stored without results")
		}
		if z := e.lastLine(zwLine); z.attrs["outcome"] != "not_stored" || !reflect.DeepEqual(keys(z), zwKeys) {
			t.Errorf("Zero Wire line = %v", z.attrs)
		}
		if _, ok, _ := e.st.LastFetched(t.Context()); ok {
			t.Errorf("briefings stored")
		}
	})

	t.Run("off", func(t *testing.T) {
		e := newEnv(t, envOpts{})
		basicStack(e)
		e.feed.res = zwFeed()
		e.mustRun(1)
		if e.feed.callCount() != 0 || e.rec.has("ReplaceBriefings(w)") {
			t.Errorf("Zero Wire off fetched or stored")
		}
		if n := len(e.logs.lines(zwLine)); n != 0 {
			t.Errorf("Zero Wire off logged %d lines", n)
		}
	})
}

// TestScanLogsNoData checks ADR 0020 decision 17 and ADR 0018 decision 12:
// the lines have exactly their attributes, and no package name, version,
// advisory id, summary, project name, slug, title or CVE id appears in
// any line, nor in the job error.
func TestScanLogsNoData(t *testing.T) {
	e := newEnv(t, envOpts{zeroWire: true})
	shop, _ := basicStack(e)
	e.feed.res = zwFeed()
	e.mustRun(1)
	stored := e.stored()
	if _, err := e.svc.Ignore(t.Context(), stored[0].ID, "dev@example.com", "secret reason text"); err != nil {
		t.Fatalf("Ignore: %v", err)
	}
	if _, err := e.svc.Reopen(t.Context(), stored[0].ID); err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	if err := e.svc.ScanNow(t.Context()); err != nil {
		t.Fatalf("ScanNow: %v", err)
	}
	e.ntf.err = errors.New("notify: store notification: disk full")
	e.feed.err = &cve.FeedError{Outcome: "network", Class: "dns"}
	e.pkg(shop, stacks.Npm, "is-odd", "3.0.0")
	e.returns(stacks.Npm, "is-odd", "3.0.0", "GHSA-dddd-eeee-ffff")
	e.advisory("GHSA-dddd-eeee-ffff", nil, npmKey("is-odd"), "5.0")
	jobErr := e.run(2)
	if jobErr == nil {
		t.Fatalf("scan 2 succeeded")
	}

	for _, l := range e.logs.lines(scanLine) {
		if !reflect.DeepEqual(keys(l), scanKeys) {
			t.Errorf("scan line keys = %v, want %v", keys(l), scanKeys)
		}
	}
	for _, l := range e.logs.lines(zwLine) {
		want := zwKeys
		if l.attrs["outcome"] == "network" {
			want = zwNetworkKeys
		}
		if !reflect.DeepEqual(keys(l), want) {
			t.Errorf("Zero Wire line keys = %v, want %v", keys(l), want)
		}
	}
	for _, l := range e.logs.lines("cve finding changed") {
		if !reflect.DeepEqual(keys(l), []string{"action", "finding_id"}) {
			t.Errorf("finding line keys = %v", keys(l))
		}
	}
	text := e.logs.text() + "\n" + jobErr.Error()
	for _, secret := range []string{
		"left-pad", "requests", "is-odd", "1.0.0", "2.0.0", "GHSA-", "PYSEC-", "CVE-", "Invented", "summary",
		"shop", "blog", "invented-slug", "secret reason", "dev@example.com",
	} {
		if strings.Contains(text, secret) {
			t.Errorf("logs or job error hold %q:\n%s", secret, text)
		}
	}
}

// TestScanNowOnTheScheduler checks ADR 0020 decisions 2 and 16 on the real
// scheduler: "Scan now" takes the period key, so a second one is
// ErrScanActive, and List reports the scan active and the next 06:00.
func TestScanNowOnTheScheduler(t *testing.T) {
	e := newEnv(t, envOpts{})
	if err := e.svc.ScanNow(t.Context()); err != nil {
		t.Fatalf("ScanNow: %v", err)
	}
	if err := e.svc.ScanNow(t.Context()); !errors.Is(err, cve.ErrScanActive) {
		t.Errorf("second ScanNow = %v, want ErrScanActive", err)
	}
	if ok, err := e.sched.Active(t.Context(), cve.KindScan, cve.ScanKey); err != nil || !ok {
		t.Errorf("Active(scan) = %v, %v", ok, err)
	}
	res, err := e.svc.List(t.Context(), cve.ListFilter{State: cve.FilterOpen})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	wantNext := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)
	if !res.Scan.Active || !res.Scan.NextAt.Equal(wantNext) || res.Scan.LastAt != nil || res.Scan.FailedAt != nil {
		t.Errorf("Scan = %+v, want active, next %v", res.Scan, wantNext)
	}
	if n := len(e.logs.lines("cve scan requested")); n != 1 {
		t.Errorf("ScanNow lines = %d, want 1", n)
	}
}

// TestIgnoreAndReopen checks ADR 0020 decision 12 on the real store: each
// is one Write that reads the finding; ignore keeps resolved_at; reopen
// goes to open when last seen in the latest ok scan, else to resolved,
// keeping or setting resolved_at; a repeat changes nothing.
func TestIgnoreAndReopen(t *testing.T) {
	e := newEnv(t, envOpts{})
	basicStack(e)
	e.mustRun(1)
	fs := e.stored()
	open, other := fs[0], fs[2]

	writes := e.tx.writes.Load()
	e.clk.Advance(time.Hour)
	ignoredAt := e.clk.Now()
	v, err := e.svc.Ignore(t.Context(), open.ID, "dev@example.com", "  not reachable \n")
	if err != nil {
		t.Fatalf("Ignore: %v", err)
	}
	if v.State != cve.Ignored || v.IgnoreReason != "not reachable" || v.IgnoredBy != "dev@example.com" ||
		v.IgnoredAt == nil || !v.IgnoredAt.Equal(ignoredAt) {
		t.Errorf("ignored = %+v", v)
	}
	if n := e.tx.writes.Load() - writes; n != 1 {
		t.Errorf("Ignore used %d Writes", n)
	}

	// Ignoring again changes nothing.
	e.clk.Advance(time.Hour)
	v, err = e.svc.Ignore(t.Context(), open.ID, "other@example.com", "again")
	if err != nil || v.IgnoredBy != "dev@example.com" || !v.IgnoredAt.Equal(ignoredAt) {
		t.Errorf("second Ignore = %+v, %v", v, err)
	}

	// Reopen while last seen in the latest ok scan: open, New again.
	writes = e.tx.writes.Load()
	v, err = e.svc.Reopen(t.Context(), open.ID)
	if err != nil || v.State != cve.Open || v.ResolvedAt != nil || v.IgnoredAt != nil || v.IgnoredBy != "" || !v.New {
		t.Errorf("Reopen to open = %+v, %v", v, err)
	}
	if n := e.tx.writes.Load() - writes; n != 1 {
		t.Errorf("Reopen used %d Writes", n)
	}
	// Reopening an open finding changes nothing.
	if v, err = e.svc.Reopen(t.Context(), open.ID); err != nil || v.State != cve.Open {
		t.Errorf("Reopen of an open finding = %+v, %v", v, err)
	}

	// Ignore, then a scan that does not find it: reopen goes to resolved
	// with resolved_at now.
	if _, err := e.svc.Ignore(t.Context(), open.ID, "dev@example.com", "later"); err != nil {
		t.Fatalf("Ignore: %v", err)
	}
	e.stk.pkgs = slices.DeleteFunc(e.stk.pkgs, func(p stacks.ScanPackage) bool { return p.ProjectID == open.ProjectID })
	e.clk.Advance(24 * time.Hour)
	e.mustRun(2)
	e.clk.Advance(time.Hour)
	reopenAt := e.clk.Now()
	v, err = e.svc.Reopen(t.Context(), open.ID)
	if err != nil || v.State != cve.Resolved || v.ResolvedAt == nil || !v.ResolvedAt.Equal(reopenAt) || v.IgnoredAt != nil {
		t.Errorf("Reopen to resolved = %+v, %v", v, err)
	}

	// A resolved finding keeps its resolved_at through ignore and reopen.
	e.stk.pkgs = slices.DeleteFunc(e.stk.pkgs, func(p stacks.ScanPackage) bool { return p.Name == "requests" })
	e.clk.Advance(24 * time.Hour)
	e.mustRun(3)
	resolvedAt := e.clk.Now()
	if v := e.finding(other.ID); v.State != cve.Resolved || !v.ResolvedAt.Equal(resolvedAt) {
		t.Fatalf("finding not resolved by scan 3: %+v", v)
	}
	e.clk.Advance(time.Hour)
	v, err = e.svc.Ignore(t.Context(), other.ID, "dev@example.com", "gone")
	if err != nil || v.State != cve.Ignored || v.ResolvedAt == nil || !v.ResolvedAt.Equal(resolvedAt) {
		t.Errorf("Ignore of a resolved finding = %+v, %v", v, err)
	}
	e.clk.Advance(time.Hour)
	v, err = e.svc.Reopen(t.Context(), other.ID)
	if err != nil || v.State != cve.Resolved || !v.ResolvedAt.Equal(resolvedAt) {
		t.Errorf("Reopen keeping resolved_at = %+v, %v", v, err)
	}

	if _, err := e.svc.Ignore(t.Context(), 999, "dev@example.com", "x"); !errors.Is(err, cve.ErrNotFound) {
		t.Errorf("Ignore of an unknown finding = %v", err)
	}
	if _, err := e.svc.Reopen(t.Context(), 999); !errors.Is(err, cve.ErrNotFound) {
		t.Errorf("Reopen of an unknown finding = %v", err)
	}
	for _, l := range e.logs.lines("cve finding changed") {
		if a := l.attrs["action"]; a != "ignore" && a != "reopen" {
			t.Errorf("finding line action %q", a)
		}
	}
}

// TestScanFailedHookOnTheStore checks ADR 0020 decision 14 on the real
// store: a failed row with no counts, and none for a job with a row.
func TestScanFailedHookOnTheStore(t *testing.T) {
	e := newEnv(t, envOpts{})
	basicStack(e)
	e.mustRun(1)
	hook := e.svc.ScanKind().OnFailed
	e.clk.Advance(time.Hour)
	for _, id := range []int64{1, 2} {
		if err := e.db.Write(t.Context(), func(ctx context.Context) error {
			return hook(ctx, jobs.Job{ID: id, Kind: cve.KindScan, Attempt: 3, MaxAttempts: 3}, jobs.ReasonFailed, "x")
		}); err != nil {
			t.Fatalf("hook for job %d: %v", id, err)
		}
	}
	if r, _ := e.scanRow(1); r.Outcome != cve.OutcomeOK {
		t.Errorf("hook changed job 1's ok row: %+v", r)
	}
	r, ok := e.scanRow(2)
	at := testNow.Add(time.Hour)
	if !ok || r.Outcome != cve.OutcomeFailed || !r.StartedAt.Equal(at) || !r.FinishedAt.Equal(at) || r.Projects != nil || r.NewCount != nil {
		t.Errorf("failed row = %+v", r)
	}
	if n := e.count("cve_scans"); n != 2 {
		t.Errorf("scan rows = %d, want 2", n)
	}
}

// captureNotifier is a notify.Notifier that keeps every body.
type captureNotifier struct {
	ch     notify.Channel
	mu     sync.Mutex
	bodies [][]byte
}

func (n *captureNotifier) Channel() notify.Channel { return n.ch }

func (n *captureNotifier) Target() string { return "test target" }

func (n *captureNotifier) Send(_ context.Context, d notify.Delivery) ([]notify.Refusal, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.bodies = append(n.bodies, slices.Clone(d.Body))
	return nil, nil
}

// payloadJobs keeps the payloads of the notify.send jobs.
type payloadJobs struct {
	mu       sync.Mutex
	payloads [][]byte
}

func (p *payloadJobs) Enqueue(ctx context.Context, kind string, payload []byte, _ ...jobs.EnqueueOption) (int64, error) {
	if !store.InWrite(ctx) || kind != notify.SendKindName {
		return 0, errors.New("unexpected enqueue")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.payloads = append(p.payloads, slices.Clone(payload))
	return int64(len(p.payloads)), nil
}

// TestScanNotificationThroughNotify checks ADR 0020 decision 13 with the
// real notify service: the project name passes the secret filter, the
// sanitiser removes its link in both bodies, and the Chat card escapes
// its HTML.
func TestScanNotificationThroughNotify(t *testing.T) {
	mail := &captureNotifier{ch: notify.Email}
	chat := &captureNotifier{ch: notify.Chat}
	pj := &payloadJobs{}
	var notifySvc *notify.Service
	e := newEnv(t, envOpts{
		filter: func(s string) (string, error) { return secretfilter.Text(s, secretfilter.Options{}) },
		notifier: func(e *env) cve.Notifier {
			svc, err := notify.NewService(notify.ServiceDeps{
				Repo:         notifysqlite.NewStore(e.db),
				Tx:           e.db,
				Clock:        e.clk,
				Jobs:         pj,
				Notifiers:    []notify.Notifier{mail, chat},
				ReceivesMail: func(string) bool { return true },
				PublicURL:    "https://ops.example.test",
				MailFrom:     "ops@example.com",
				Logger:       slog.New(slog.DiscardHandler),
			})
			if err != nil {
				t.Fatalf("notify.NewService: %v", err)
			}
			notifySvc = svc
			return svc
		},
	})
	p := e.addProject("shop <b>&</b> https://evil.example.com", "dev@example.com")
	e.pkg(p, stacks.Npm, "left-pad", "1.0.0")
	e.returns(stacks.Npm, "left-pad", "1.0.0", "GHSA-aaaa-bbbb-cccc")
	e.advisory("GHSA-aaaa-bbbb-cccc", nil, npmKey("left-pad"), "9.8")
	e.mustRun(1)

	if len(pj.payloads) != 2 {
		t.Fatalf("send jobs = %d, want email and chat", len(pj.payloads))
	}
	send := notifySvc.SendKind().Handler
	for i, payload := range pj.payloads {
		if err := send(t.Context(), jobs.Job{ID: int64(100 + i), Kind: notify.SendKindName, Payload: payload,
			Attempt: 1, MaxAttempts: 4}); err != nil {
			t.Fatalf("send %s: %v", payload, err)
		}
	}
	if len(mail.bodies) != 1 || len(chat.bodies) != 1 {
		t.Fatalf("bodies: %d email, %d chat", len(mail.bodies), len(chat.bodies))
	}
	_, rawBody, found := bytes.Cut(mail.bodies[0], []byte("\r\n\r\n"))
	if !found {
		t.Fatalf("email has no body")
	}
	body, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(rawBody)))
	if err != nil {
		t.Fatalf("decode email body: %v", err)
	}
	card := string(chat.bodies[0])
	for name, text := range map[string]string{"email": string(body), "chat": card} {
		if !strings.Contains(text, "[link removed]") || strings.Contains(text, "evil.example.com") {
			t.Errorf("%s body keeps the link:\n%s", name, text)
		}
		if !strings.Contains(text, "1 new finding: 1 critical.") {
			t.Errorf("%s body lacks the summary:\n%s", name, text)
		}
		if strings.Contains(text, "GHSA-") || strings.Contains(text, "left-pad") {
			t.Errorf("%s body holds OSV data:\n%s", name, text)
		}
	}
	if !strings.Contains(card, "&lt;b&gt;&amp;") {
		t.Errorf("chat card does not escape the name:\n%s", card)
	}
	if !strings.Contains(card, fmt.Sprintf("https://ops.example.test/cve/projects/%d", p)) {
		t.Errorf("chat card lacks the project link:\n%s", card)
	}
}

// TestScanAdapterPanics checks that a panic in a port never escapes the
// handler: a feed panic is a failed fetch (network/other) and the scan goes
// on (ADR 0018 decision 4); a Query panic fails the attempt, retryably,
// with a fixed phrase and outcome osv. Neither panic value is logged.
func TestScanAdapterPanics(t *testing.T) {
	t.Run("feed", func(t *testing.T) {
		e := newEnv(t, envOpts{zeroWire: true})
		basicStack(e)
		e.feed.panics = true
		e.mustRun(1)
		if row, ok := e.scanRow(1); !ok || row.Outcome != cve.OutcomeOK {
			t.Errorf("scan after a feed panic = %+v, %v", row, ok)
		}
		z := e.lastLine(zwLine)
		if z.attrs["outcome"] != "network" || z.attrs["class"] != "other" || !reflect.DeepEqual(keys(z), zwNetworkKeys) {
			t.Errorf("Zero Wire line = %v", z.attrs)
		}
		if e.rec.has("ReplaceBriefings(w)") {
			t.Errorf("briefings stored after a feed panic")
		}
		if strings.Contains(e.logs.text(), "adapter bug") {
			t.Errorf("panic value logged:\n%s", e.logs.text())
		}
	})
	t.Run("query", func(t *testing.T) {
		e := newEnv(t, envOpts{})
		basicStack(e)
		e.adv.queryFn = func(context.Context, []cve.Query) ([][]string, error) {
			panic("osv adapter bug: left-pad")
		}
		err := e.run(1)
		if err == nil || isPermanent(err) || strings.Contains(err.Error(), "adapter bug") {
			t.Fatalf("scan = %v, want a retryable fixed-phrase error", err)
		}
		if e.rec.has("write") || e.count("cve_scans") != 0 {
			t.Errorf("a Query panic wrote")
		}
		if l := e.lastLine(scanLine); l.attrs["outcome"] != "osv" {
			t.Errorf("outcome = %q, want osv", l.attrs["outcome"])
		}
	})
}

// TestScanCancelledDuringGets checks ADR 0006 §4 and §8: a job context
// that ends while Gets are in flight fails the attempt, retryably, with
// context.Canceled, writes nothing, and leaves no Get running, even when
// the port ignores the cancellation and answers a success.
func TestScanCancelledDuringGets(t *testing.T) {
	e := newEnv(t, envOpts{})
	p := e.addProject("shop")
	e.pkg(p, stacks.Npm, "left-pad", "1.0.0")
	var ids []string
	for i := range 12 {
		ids = append(ids, fmt.Sprintf("GHSA-%04d", i))
	}
	e.returns(stacks.Npm, "left-pad", "1.0.0", ids...)
	first := make(chan struct{})
	var once sync.Once
	var entered, exited atomic.Int32
	e.adv.getFn = func(ctx context.Context, id string, pkgs []cve.PackageKey) (cve.Advisory, bool, error) {
		entered.Add(1)
		defer exited.Add(1)
		once.Do(func() { close(first) })
		<-ctx.Done()
		return cve.Advisory{ID: id, Packages: map[cve.PackageKey]cve.PackageDetail{pkgs[0]: {}}}, true, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- e.svc.ScanKind().Handler(ctx, jobs.Job{ID: 1, Kind: cve.KindScan, Attempt: 1, MaxAttempts: 3})
	}()
	<-first
	cancel()
	err := <-done
	if !errors.Is(err, context.Canceled) || isPermanent(err) {
		t.Errorf("scan = %v, want a retryable context.Canceled", err)
	}
	if e.rec.has("write") {
		t.Errorf("a Write was opened")
	}
	if _, ok := e.scanRow(1); ok {
		t.Errorf("scan row written")
	}
	if l := e.lastLine(scanLine); l.attrs["outcome"] != "osv" {
		t.Errorf("outcome = %q, want osv", l.attrs["outcome"])
	}
	if entered.Load() != exited.Load() {
		t.Errorf("Gets still running: %d entered, %d exited", entered.Load(), exited.Load())
	}
}

// TestScanStoreReadFailures checks ADR 0020 decision 17: a failed read of
// the scan row or of the stacks fails the attempt, retryably, with
// outcome store, before any OSV call or Write; a good fetch is then logged
// not_stored (ADR 0018 decision 12).
func TestScanStoreReadFailures(t *testing.T) {
	for name, setup := range map[string]func(e *env){
		"scan row": func(e *env) { e.repo.scanRowErr = errors.New("sqlite: read failed") },
		"stacks":   func(e *env) { e.stk.err = errors.New("stacks: read failed") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, envOpts{zeroWire: true})
			basicStack(e)
			e.feed.res = zwFeed()
			setup(e)
			err := e.run(1)
			if err == nil || isPermanent(err) {
				t.Fatalf("scan = %v, want a retryable error", err)
			}
			if e.adv.queryCount() != 0 || e.adv.getCount() != 0 {
				t.Errorf("Advisories called")
			}
			if e.rec.has("write") {
				t.Errorf("a Write was opened")
			}
			if l := e.lastLine(scanLine); l.attrs["outcome"] != "store" {
				t.Errorf("outcome = %q, want store", l.attrs["outcome"])
			}
			if z := e.lastLine(zwLine); z.attrs["outcome"] != "not_stored" {
				t.Errorf("Zero Wire line = %v, want not_stored", z.attrs)
			}
		})
	}
}
