package retention

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// startTime is the first time a fakeClock gives.
var startTime = time.Date(2026, 12, 25, 19, 0, 0, 0, time.UTC)

// fakeClock moves one hour on every reading, so a second reading shows.
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time {
	now := c.now
	c.now = c.now.Add(time.Hour)
	return now
}

// openTx is the state of a fakeTx write that has not ended.
type openTx struct{}

func (openTx) Done() bool { return false }

// fakeTx is a store.Transactor that counts its writes. Write number n runs
// its function and then fails with failAt[n], as a commit that fails does.
type fakeTx struct {
	failAt map[int]error
	writes int
	fnErrs []error // what the function of each write returned
}

func (f *fakeTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	f.writes++
	err := fn(store.WithTx(ctx, openTx{}))
	f.fnErrs = append(f.fnErrs, err)
	if err != nil {
		return err
	}
	return f.failAt[f.writes]
}

// deleteCall is what one Delete was given.
type deleteCall struct {
	before  time.Time
	limit   int
	inWrite bool
}

// fakeRule gives counts, one per call, and 0 once they are used up; then,
// when it is set, runs on every call and its error is the call's.
type fakeRule struct {
	counts []int
	then   func() error
	calls  []deleteCall
}

func (f *fakeRule) delete(ctx context.Context, before time.Time, limit int) (int, error) {
	f.calls = append(f.calls, deleteCall{before, limit, store.InWrite(ctx)})
	n := 0
	if i := len(f.calls) - 1; i < len(f.counts) {
		n = f.counts[i]
	}
	if f.then != nil {
		if err := f.then(); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// rule returns a Rule on f with a period of one day and a batch of 10.
func (f *fakeRule) rule(name string) Rule {
	return Rule{Name: name, Keep: 24 * time.Hour, Batch: 10, Delete: f.delete}
}

// testEnv is a Service on fakes, with its log.
type testEnv struct {
	svc  *Service
	tx   *fakeTx
	logs *bytes.Buffer
}

// newEnv returns a Service with rules on tx.
func newEnv(t *testing.T, tx *fakeTx, rules ...Rule) *testEnv {
	t.Helper()
	logs := &bytes.Buffer{}
	svc, err := New(Deps{
		Rules:    rules,
		Tx:       tx,
		Clock:    &fakeClock{now: startTime},
		Location: time.UTC,
		Logger:   slog.New(slog.NewJSONHandler(logs, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &testEnv{svc: svc, tx: tx, logs: logs}
}

// run runs one attempt of the job.
func (e *testEnv) run(ctx context.Context) error {
	return e.svc.Kind().Handler(ctx, jobs.Job{ID: 1, Kind: KindRetention, Attempt: 1, MaxAttempts: 3})
}

// wantLine fails unless the log is one info line "retention: deleted" that
// holds counts, given as `"name":n` in order, and duration_ms after them.
func (e *testEnv) wantLine(t *testing.T, counts string) {
	t.Helper()
	line := strings.TrimSpace(e.logs.String())
	var fields map[string]any
	if err := json.Unmarshal([]byte(line), &fields); err != nil {
		t.Fatalf("log = %q, want one JSON line: %v", line, err)
	}
	if fields["level"] != "INFO" || !strings.Contains(line, `"msg":"retention: deleted",`+counts+`,"duration_ms":`) {
		t.Errorf("log line = %s, want an info line with %s, then duration_ms", line, counts)
	}
	// time, level, msg and duration_ms, beside the counts.
	if want := 4 + strings.Count(counts, ":"); len(fields) != want {
		t.Errorf("log line = %s, want %d fields", line, want)
	}
}

// TestNewRefuses: a wiring mistake fails at start (ADR 0032 §1).
func TestNewRefuses(t *testing.T) {
	t.Parallel()

	full := func() Deps {
		return Deps{
			Rules: []Rule{(&fakeRule{}).rule("first"), (&fakeRule{}).rule("second")},
			Tx:    &fakeTx{}, Location: time.UTC,
		}
	}
	for name, mutate := range map[string]func(*Deps){
		"no rules":       func(d *Deps) { d.Rules = nil },
		"nil tx":         func(d *Deps) { d.Tx = nil },
		"nil location":   func(d *Deps) { d.Location = nil },
		"empty name":     func(d *Deps) { d.Rules[1].Name = "" },
		"repeated name":  func(d *Deps) { d.Rules[1].Name = d.Rules[0].Name },
		"zero keep":      func(d *Deps) { d.Rules[1].Keep = 0 },
		"negative keep":  func(d *Deps) { d.Rules[1].Keep = -time.Hour },
		"zero batch":     func(d *Deps) { d.Rules[1].Batch = 0 },
		"negative batch": func(d *Deps) { d.Rules[1].Batch = -1 },
		"nil delete":     func(d *Deps) { d.Rules[1].Delete = nil },
		// The keys the log line has beside the rules' names.
		"name duration_ms": func(d *Deps) { d.Rules[1].Name = "duration_ms" },
		"name time":        func(d *Deps) { d.Rules[1].Name = "time" },
		"name level":       func(d *Deps) { d.Rules[1].Name = "level" },
		"name msg":         func(d *Deps) { d.Rules[1].Name = "msg" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := full()
			mutate(&d)
			if _, err := New(d); err == nil {
				t.Error("New: no error")
			}
		})
	}
	if _, err := New(full()); err != nil {
		t.Errorf("New with the default clock and logger: %v", err)
	}
}

// TestKind: the job starts at 02:00 in the display zone every 24 h, one at
// a time, with the default attempts, delays and limit (ADR 0032 §2).
func TestKind(t *testing.T) {
	t.Parallel()

	hcm, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	for _, tt := range []struct {
		loc  *time.Location
		want time.Duration
	}{
		{hcm, 19 * time.Hour},
		{time.UTC, 2 * time.Hour},
		{time.FixedZone("minus5", -5*3600), 7 * time.Hour},
	} {
		t.Run(tt.loc.String(), func(t *testing.T) {
			t.Parallel()
			s, err := New(Deps{
				Rules: []Rule{(&fakeRule{}).rule("first")},
				Tx:    &fakeTx{}, Clock: &fakeClock{now: startTime}, Location: tt.loc,
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			got := s.Kind()
			if got.Handler == nil {
				t.Error("Kind has no handler")
			}
			got.Handler = nil // a func compares with nil only
			want := jobs.Kind{Name: "platform.retention", Concurrency: 1, Every: 24 * time.Hour, Offset: tt.want}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("Kind = %+v, want %+v", got, want)
			}
		})
	}
}

// TestRunBatches: a rule goes on, one Write per batch, until a batch
// deletes fewer rows than its limit, and every batch has the same before
// although the clock moves (ADR 0032 §4 and §7).
func TestRunBatches(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		counts []int
		writes int
		total  int
	}{
		{"a short last batch", []int{10, 10, 3}, 3, 23},
		{"an empty last batch", []int{10, 0}, 2, 10},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			first, second := &fakeRule{counts: tt.counts}, &fakeRule{counts: []int{1}}
			week := second.rule("second")
			week.Keep, week.Batch = 7*24*time.Hour, 500
			e := newEnv(t, &fakeTx{}, first.rule("first"), week)

			if err := e.run(t.Context()); err != nil {
				t.Fatalf("run: %v", err)
			}
			// New read the clock first, for the offset.
			now := startTime.Add(time.Hour)
			want := slices.Repeat([]deleteCall{{now.Add(-24 * time.Hour), 10, true}}, tt.writes)
			if !slices.Equal(first.calls, want) {
				t.Errorf("first rule's calls = %v, want %v", first.calls, want)
			}
			if want := []deleteCall{{now.Add(-7 * 24 * time.Hour), 500, true}}; !slices.Equal(second.calls, want) {
				t.Errorf("second rule's calls = %v, want %v", second.calls, want)
			}
			if e.tx.writes != tt.writes+1 {
				t.Errorf("%d writes, want %d", e.tx.writes, tt.writes+1)
			}
			e.wantLine(t, `"first":`+strconv.Itoa(tt.total)+`,"second":1`)
		})
	}
}

// TestFailedRuleDoesNotStopTheOthers: the later rules run, the error names
// the failed one, and the line holds what was committed only (ADR 0032 §8
// and §9).
func TestFailedRuleDoesNotStopTheOthers(t *testing.T) {
	t.Parallel()

	cause, cause3 := errors.New("synthetic commit failure"), errors.New("synthetic delete failure")
	first := &fakeRule{counts: []int{10, 10, 10}}
	second := &fakeRule{counts: []int{4}}
	third := &fakeRule{then: func() error { return cause3 }}
	fourth := &fakeRule{counts: []int{6}}
	e := newEnv(t, &fakeTx{failAt: map[int]error{2: cause}},
		first.rule("first"), second.rule("second"), third.rule("third"), fourth.rule("fourth"))

	err := e.run(t.Context())
	if !errors.Is(err, cause) || !errors.Is(err, cause3) {
		t.Fatalf("run = %v, want both causes", err)
	}
	if want := "retention: first: synthetic commit failure\nretention: third: synthetic delete failure"; err.Error() != want {
		t.Errorf("run = %q, want %q", err, want)
	}
	if len(first.calls) != 2 || len(second.calls) != 1 || len(third.calls) != 1 || len(fourth.calls) != 1 {
		t.Errorf("calls = %d, %d, %d, %d; want 2, 1, 1, 1",
			len(first.calls), len(second.calls), len(third.calls), len(fourth.calls))
	}
	e.wantLine(t, `"first":10,"second":4,"fourth":6`)
}

// TestStopsWhenTheContextEnds: no Write starts once the context has ended,
// its error is in the result, and what was deleted is logged (ADR 0032 §8).
func TestStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	cause := errors.New("synthetic commit failure")
	for _, tt := range []struct {
		name   string
		count  int // of the first rule's first batch, in which the context ends
		failAt map[int]error
		line   string
	}{
		{"between two batches", 10, nil, `"first":10`},
		{"between two rules", 3, nil, `"first":3`},
		{"in a write that fails", 10, map[int]error{1: cause}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			first := &fakeRule{counts: []int{tt.count, 10}, then: func() error { cancel(); return nil }}
			second := &fakeRule{counts: []int{1}}
			e := newEnv(t, &fakeTx{failAt: tt.failAt}, first.rule("first"), second.rule("second"))

			err := e.run(ctx)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("run = %v, want context.Canceled in it", err)
			}
			if tt.failAt != nil && !errors.Is(err, cause) {
				t.Errorf("run = %v, want the cause of the failed write in it", err)
			}
			if n := strings.Count(err.Error(), context.Canceled.Error()); n != 1 {
				t.Errorf("run = %q, want the context's error once", err)
			}
			if e.tx.writes != 1 {
				t.Errorf("%d writes, want 1", e.tx.writes)
			}
			if tt.line == "" {
				if e.logs.Len() != 0 {
					t.Errorf("log = %s, want none", e.logs)
				}
				return
			}
			e.wantLine(t, tt.line)
		})
	}
}

// TestContextEndsAfterTheLastBatch: an attempt that cut nothing off does not
// report the end of its context: it succeeds, or returns the error of the
// rule that failed before.
func TestContextEndsAfterTheLastBatch(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		cause error // of the first rule
		want  string
	}{
		{"every rule succeeded", nil, ""},
		{"an earlier rule failed", errors.New("synthetic delete failure"), "retention: first: synthetic delete failure"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			first := &fakeRule{then: func() error { return tt.cause }}
			last := &fakeRule{counts: []int{3}, then: func() error { cancel(); return nil }}
			e := newEnv(t, &fakeTx{}, first.rule("first"), last.rule("last"))

			got := ""
			if err := e.run(ctx); err != nil {
				got = err.Error()
			}
			if got != tt.want {
				t.Errorf("run = %q, want %q", got, tt.want)
			}
			e.wantLine(t, `"last":3`)
		})
	}
}

// TestNewCopiesTheRules: a change of the caller's list after New does not
// reach the job.
func TestNewCopiesTheRules(t *testing.T) {
	t.Parallel()

	given, other := &fakeRule{}, &fakeRule{}
	rules := []Rule{given.rule("first")}
	e := newEnv(t, &fakeTx{}, rules...)
	rules[0] = other.rule("other")
	if err := e.run(t.Context()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(given.calls) != 1 || len(other.calls) != 0 {
		t.Errorf("calls = %d of the given rule, %d of the other; want 1 and 0", len(given.calls), len(other.calls))
	}
}

// TestDeleteErrorLeavesTheWrite: the function given to Tx.Write returns the
// rule's error, so the store rolls the batch back (ADR 0005 §2).
func TestDeleteErrorLeavesTheWrite(t *testing.T) {
	t.Parallel()

	cause := errors.New("synthetic delete failure")
	failing := &fakeRule{then: func() error { return cause }}
	e := newEnv(t, &fakeTx{}, failing.rule("first"), (&fakeRule{}).rule("second"))
	if err := e.run(t.Context()); !errors.Is(err, cause) {
		t.Errorf("run = %v, want the cause in it", err)
	}
	if len(e.tx.fnErrs) != 2 || !errors.Is(e.tx.fnErrs[0], cause) || e.tx.fnErrs[1] != nil {
		t.Errorf("the writes' functions returned %v, want the cause, then nil", e.tx.fnErrs)
	}
}

// TestNothingToDeleteLogsNothing: a run with nothing to delete is silent
// (ADR 0032 §9).
func TestNothingToDeleteLogsNothing(t *testing.T) {
	t.Parallel()

	e := newEnv(t, &fakeTx{}, (&fakeRule{}).rule("first"), (&fakeRule{}).rule("second"))
	if err := e.run(t.Context()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if e.tx.writes != 2 {
		t.Errorf("%d writes, want 2", e.tx.writes)
	}
	if e.logs.Len() != 0 {
		t.Errorf("log = %s, want none", e.logs)
	}
}

// TestImports: the package knows no domain and no adapter (ADR 0032 §1).
func TestImports(t *testing.T) {
	t.Parallel()

	const platform = "github.com/daniel-vuky/ops-copilot/internal/platform/"
	allowed := []string{platform + "clock", platform + "jobs", platform + "store"}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read the package: %v", err)
	}
	files := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("%s: import %s: %v", name, spec.Path.Value, err)
			}
			host, _, _ := strings.Cut(path, "/")
			if strings.Contains(host, ".") && !slices.Contains(allowed, path) {
				t.Errorf("%s imports %s; want the standard library and %v only", name, path, allowed)
			}
		}
	}
	if files == 0 {
		t.Error("no file checked")
	}
}
