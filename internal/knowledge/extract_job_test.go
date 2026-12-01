package knowledge_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// extractCall is what fakeExtractor saw in one call.
type extractCall struct {
	typ     knowledge.Type
	body    []byte
	maxText int64
}

// fakeExtractor stands in for the child process. It fails the test when
// called inside a Write or while the service lock is held, records each
// call, signals it on called, then runs fn.
type fakeExtractor struct {
	t      *testing.T
	called chan struct{}

	mu    sync.Mutex
	svc   *knowledge.Service
	fn    func(ctx context.Context) ([]knowledge.Page, error)
	calls []extractCall
}

func newFakeExtractor(t *testing.T) *fakeExtractor {
	return &fakeExtractor{t: t, called: make(chan struct{}, 16)}
}

func (f *fakeExtractor) Extract(ctx context.Context, typ knowledge.Type, r io.Reader, maxText int64,
) ([]knowledge.Page, error) {
	if store.InWrite(ctx) {
		f.t.Error("Extract called inside a Write")
	}
	f.mu.Lock()
	svc, fn := f.svc, f.fn
	f.mu.Unlock()
	if svc != nil && svc.LockHeld() {
		f.t.Error("Extract called under the service lock")
	}
	body, err := io.ReadAll(r)
	if err != nil {
		f.t.Errorf("read file: %v", err)
	}
	f.mu.Lock()
	f.calls = append(f.calls, extractCall{typ: typ, body: body, maxText: maxText})
	f.mu.Unlock()
	f.called <- struct{}{}
	if fn == nil {
		return nil, nil
	}
	return fn(ctx)
}

func (f *fakeExtractor) set(fn func(ctx context.Context) ([]knowledge.Page, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fn = fn
}

func (f *fakeExtractor) returns(pages []knowledge.Page, err error) {
	f.set(func(context.Context) ([]knowledge.Page, error) { return pages, err })
}

func (f *fakeExtractor) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// newExtractEnv is an env whose scheduler runs the service's own
// doc.extract kind with f as the Extractor.
func newExtractEnv(t *testing.T, maxFile, maxTotal int64) (*env, *fakeExtractor) {
	t.Helper()
	f := newFakeExtractor(t)
	e := newEnvWith(t, maxFile, maxTotal, f)
	f.mu.Lock()
	f.svc = e.svc
	f.mu.Unlock()
	return e, f
}

// jobOf returns the job of id as the scheduler hands it to the handler.
func (e *env) jobOf(t *testing.T, id int64) jobs.Job {
	t.Helper()
	row, ok, err := e.sched.Get(t.Context(), knowledge.KindExtract, id)
	if err != nil || !ok {
		t.Fatalf("job %d: ok=%v err=%v", id, ok, err)
	}
	return jobs.Job{ID: row.ID, Kind: row.Kind, Payload: row.Payload, Attempt: 1, MaxAttempts: 3}
}

// handle runs the doc.extract handler on job, outside the scheduler.
func (e *env) handle(ctx context.Context, job jobs.Job) error {
	return e.svc.ExtractKind().Handler(ctx, job)
}

// runOnce runs the scheduler until the extractor has been called once,
// then shuts it down (see runUntil).
func (e *env) runOnce(t *testing.T, f *fakeExtractor) {
	t.Helper()
	// Forget the calls of earlier direct runs.
	for len(f.called) > 0 {
		<-f.called
	}
	e.runUntil(t, f.called)
}

// runUntil runs the scheduler until reached receives, then shuts it down.
// Run's drain waits for the handler and its finish, so the job row is
// final or requeued when runUntil returns.
func (e *env) runUntil(t *testing.T, reached <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.sched.Run(ctx) }()
	select {
	case <-reached:
	case err := <-done:
		t.Fatalf("Run returned before the handler got there: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

type storedPage struct {
	number int
	title  string
	text   string
}

func (e *env) pages(t *testing.T, hash string) []storedPage {
	t.Helper()
	rows, err := e.db.Reader().QueryContext(t.Context(),
		"SELECT page, coalesce(title, ''), text FROM document_pages WHERE hash = ? ORDER BY page", hash)
	if err != nil {
		t.Fatalf("query pages: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []storedPage
	for rows.Next() {
		var p storedPage
		if err := rows.Scan(&p.number, &p.title, &p.text); err != nil {
			t.Fatalf("scan page: %v", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("pages: %v", err)
	}
	return out
}

func TestExtractKind(t *testing.T) {
	t.Parallel()
	e, _ := newExtractEnv(t, 1000, 10000)
	k := e.svc.ExtractKind()
	if k.Name != "doc.extract" {
		t.Errorf("Name = %q", k.Name)
	}
	if k.Handler == nil || k.OnFailed == nil {
		t.Error("Handler or OnFailed is nil")
	}
	// One attempt extracts and indexes in at most 5 minutes (ADR 0010 §5).
	if k.Concurrency != 1 || k.Timeout != 5*time.Minute {
		t.Errorf("Concurrency = %d, Timeout = %v", k.Concurrency, k.Timeout)
	}
	if k.Retry != nil || k.NoRetry || k.MaxWaiting != 0 || k.Every != 0 || k.PeriodKey != "" {
		t.Errorf("kind = %+v, want the default attempts and no period", k)
	}
}

// The handler reads the payload Upload queues: {"document_id":N,"hash":"…"}.
func TestExtractStoresPagesKeepingNumbers(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 1000, 10000)
	body := []byte("# Runbook\n")
	d := e.upload(t, ana, "Runbook.md", body)
	if p := e.payload(t, d.JobID); len(p) != 2 || p["document_id"] != float64(d.ID) || p["hash"] != d.Hash {
		t.Fatalf("payload = %v", p)
	}
	f.returns([]knowledge.Page{
		{Number: 1, Text: "Intro"},
		{Number: 2, Title: "Blank", Text: " \n\t "},
		{Number: 3, Title: "Steps", Text: "Restart é"},
	}, nil)

	if err := e.handle(t.Context(), e.jobOf(t, d.JobID)); err != nil {
		t.Fatalf("handler: %v", err)
	}

	got := e.get(t, d.ID)
	wantBytes := int64(len("Intro") + len("Steps") + len("Restart é"))
	if got.State != knowledge.StateIndexed || got.TextBytes != wantBytes || got.FailureReason != "" ||
		got.ChunkCount != 2 {
		t.Errorf("doc = %+v, want indexed with %d text bytes and 2 chunks", got, wantBytes)
	}
	want := []storedPage{{1, "", "Intro"}, {3, "Steps", "Restart é"}}
	if p := e.pages(t, d.Hash); !slices.Equal(p, want) {
		t.Errorf("pages = %+v, want %+v", p, want)
	}
	if len(f.calls) != 1 {
		t.Fatalf("Extract calls = %d", len(f.calls))
	}
	c := f.calls[0]
	if c.typ != knowledge.TypeMarkdown || c.maxText != 1000 || !bytes.Equal(c.body, body) {
		t.Errorf("Extract got type %q, max %d, body %q", c.typ, c.maxText, c.body)
	}
}

func TestExtractNoText(t *testing.T) {
	t.Parallel()
	cases := map[string][]knowledge.Page{
		"no pages":    nil,
		"blank pages": {{Number: 1, Title: "Scan", Text: "  "}, {Number: 2, Text: "\n\r\t"}},
	}
	for name, pages := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, f := newExtractEnv(t, 1000, 10000)
			d := e.upload(t, ana, "scan.pdf", []byte("%PDF-1.7"))
			f.returns(pages, nil)
			if err := e.handle(t.Context(), e.jobOf(t, d.JobID)); err != nil {
				t.Fatalf("handler: %v", err)
			}
			got := e.get(t, d.ID)
			if got.State != knowledge.StateNoText || got.TextBytes != 0 || got.FailureReason != "" {
				t.Errorf("doc = %+v, want no_text", got)
			}
			if n := e.pageCount(t, d.Hash); n != 0 {
				t.Errorf("%d pages stored", n)
			}
			if f.calls[0].typ != knowledge.TypePDF {
				t.Errorf("type = %q", f.calls[0].typ)
			}
		})
	}
}

// Delivery is at least once: a second run of a job that did its work
// finds the document final and does nothing.
func TestExtractTwiceIsNoOp(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("A"))
	f.returns([]knowledge.Page{{Number: 1, Text: "first"}}, nil)
	job := e.jobOf(t, d.JobID)
	if err := e.handle(t.Context(), job); err != nil {
		t.Fatalf("first run: %v", err)
	}
	f.returns([]knowledge.Page{{Number: 1, Text: "second"}}, nil)
	if err := e.handle(t.Context(), job); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if n := f.callCount(); n != 1 {
		t.Errorf("Extract calls = %d, want 1", n)
	}
	if p := e.pages(t, d.Hash); len(p) != 1 || p[0].text != "first" {
		t.Errorf("pages = %+v", p)
	}
}

func TestExtractNoOps(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// setup prepares d and returns the job to run.
		setup func(t *testing.T, e *env, d knowledge.Document) jobs.Job
		want  knowledge.State
	}{
		{"stale job", func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			job := e.jobOf(t, d.JobID)
			job.ID = d.JobID + 100
			return job
		}, knowledge.StateExtracting},
		{"unknown document", func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			job := e.jobOf(t, d.JobID)
			job.Payload = fmt.Appendf(nil, `{"document_id":%d,"hash":%q}`, d.ID+100, d.Hash)
			return job
		}, knowledge.StateExtracting},
		{"deleted document", func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			job := e.jobOf(t, d.JobID)
			if err := e.svc.Delete(t.Context(), bob, d.ID); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			return job
		}, knowledge.StateExtracting},
		{"another hash", func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			job := e.jobOf(t, d.JobID)
			job.Payload = fmt.Appendf(nil, `{"document_id":%d,"hash":%q}`, d.ID, sha([]byte("other")))
			return job
		}, knowledge.StateExtracting},
		{"failed", func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			e.markFailed(t, d)
			return e.jobOf(t, d.JobID)
		}, knowledge.StateFailed},
		// An extracted document is indexed, not left alone: see
		// TestIndexFromExtracted. A redelivered job of a final document
		// does nothing.
		{"indexed", func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			e.addPages(t, d)
			job := e.jobOf(t, d.JobID)
			if err := e.handle(t.Context(), job); err != nil {
				t.Fatalf("first run: %v", err)
			}
			if got := e.get(t, d.ID); got.State != knowledge.StateIndexed || got.ChunkCount != 2 {
				t.Fatalf("doc = %+v, want indexed with 2 chunks", got)
			}
			return job
		}, knowledge.StateIndexed},
		{"no text", func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			err := e.db.Write(t.Context(), func(ctx context.Context) error {
				ok, err := e.repo.MarkExtracted(ctx, d.ID, d.JobID, d.Hash, nil, knowledge.StateNoText, 0)
				if err == nil && !ok {
					err = errors.New("not marked")
				}
				return err
			})
			if err != nil {
				t.Fatalf("MarkExtracted: %v", err)
			}
			return e.jobOf(t, d.JobID)
		}, knowledge.StateNoText},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, f := newExtractEnv(t, 1000, 10000)
			d := e.upload(t, ana, "a.md", []byte("A"))
			job := tc.setup(t, e, d)
			before := e.get(t, d.ID)
			pagesBefore := e.pages(t, d.Hash)
			chunksBefore := e.chunkBodies(t, d.Hash)

			if err := e.handle(t.Context(), job); err != nil {
				t.Errorf("handler: %v", err)
			}
			if n := f.callCount(); n != 0 {
				t.Errorf("Extract calls = %d", n)
			}
			after := e.get(t, d.ID)
			if after.State != tc.want || after.State != before.State ||
				after.TextBytes != before.TextBytes || after.FailureReason != before.FailureReason ||
				after.ChunkCount != before.ChunkCount {
				t.Errorf("doc = %+v, was %+v", after, before)
			}
			if p := e.pages(t, d.Hash); !slices.Equal(p, pagesBefore) {
				t.Errorf("pages = %+v, were %+v", p, pagesBefore)
			}
			if c := e.chunkBodies(t, d.Hash); !slices.Equal(c, chunksBefore) {
				t.Errorf("chunks = %q, were %q", c, chunksBefore)
			}
		})
	}
}

func TestExtractBadPayload(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 1000, 10000)
	for _, payload := range []string{`not json`, `{}`, `{"document_id":1}`, `{"hash":"ab"}`} {
		err := e.handle(t.Context(), jobs.Job{ID: 1, Kind: knowledge.KindExtract, Payload: []byte(payload)})
		if err == nil {
			t.Errorf("payload %s: no error", payload)
		}
	}
	if n := f.callCount(); n != 0 {
		t.Errorf("Extract calls = %d", n)
	}
}

// A replace or a delete while the file is being extracted wins: the
// extraction's result is not stored and the row keeps the state the
// replace or delete gave it.
func TestExtractLosesToReplaceOrDelete(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(t *testing.T, e *env, d knowledge.Document)
		check  func(t *testing.T, e *env, d knowledge.Document)
	}{
		{"delete", func(t *testing.T, e *env, d knowledge.Document) {
			if err := e.svc.Delete(t.Context(), bob, d.ID); err != nil {
				t.Fatalf("Delete: %v", err)
			}
		}, func(t *testing.T, e *env, d knowledge.Document) {
			got := e.get(t, d.ID)
			if got.DeletedAt == nil || got.State != knowledge.StateExtracting || got.TextBytes != 0 {
				t.Errorf("doc = %+v", got)
			}
			if s := e.jobState(t, d.JobID); s != jobs.StateCancelled {
				t.Errorf("job state = %s", s)
			}
		}},
		{"replace", func(t *testing.T, e *env, d knowledge.Document) {
			e.replace(t, bob, d.ID, "b.md", []byte("B"))
		}, func(t *testing.T, e *env, d knowledge.Document) {
			got := e.get(t, d.ID)
			if got.Hash != sha([]byte("B")) || got.JobID == d.JobID || got.State != knowledge.StateExtracting ||
				got.TextBytes != 0 || got.FailureReason != "" {
				t.Errorf("doc = %+v", got)
			}
			if n := e.pageCount(t, got.Hash); n != 0 {
				t.Errorf("%d pages of the new file", n)
			}
			if s := e.jobState(t, got.JobID); s != jobs.StateQueued {
				t.Errorf("new job state = %s", s)
			}
			if s := e.jobState(t, d.JobID); s != jobs.StateCancelled {
				t.Errorf("old job state = %s", s)
			}
		}},
	}
	// What the blocked extraction ends with, once the change has run: a
	// result to store, a permanent error, or text over the library limit.
	results := []struct {
		name  string
		pages []knowledge.Page
		err   error
	}{
		{"pages", []knowledge.Page{{Number: 1, Text: "late"}}, nil},
		{"unparseable", nil, fmt.Errorf("childproc: %w", knowledge.ErrUnparseable)},
		{"library text full", []knowledge.Page{{Number: 1, Text: strings.Repeat("x", 50)}}, nil},
	}
	for _, tc := range cases {
		for _, res := range results {
			t.Run(tc.name+"/"+res.name, func(t *testing.T) {
				t.Parallel()
				// The library holds 10 bytes of text: 50 is over it.
				e, f := newExtractEnv(t, 1000, 10)
				d := e.upload(t, ana, "a.md", []byte("A"))
				reached := make(chan struct{})
				release := make(chan struct{})
				f.set(func(context.Context) ([]knowledge.Page, error) {
					close(reached)
					<-release
					return res.pages, res.err
				})
				job := e.jobOf(t, d.JobID)
				done := make(chan error, 1)
				go func() { done <- e.handle(context.WithoutCancel(t.Context()), job) }()
				<-reached
				// The queued job is cancelled in the change's Write, which
				// runs the real failed hook under the service lock.
				tc.change(t, e, d)
				changed := e.get(t, d.ID)
				close(release)
				if err := <-done; err != nil {
					t.Errorf("handler: %v, want nil for a stale job", err)
				}

				got := e.get(t, d.ID)
				if got.State != changed.State || got.FailureReason != changed.FailureReason ||
					got.JobID != changed.JobID || got.Hash != changed.Hash || got.TextBytes != changed.TextBytes {
					t.Errorf("doc = %+v, the change left %+v", got, changed)
				}
				if n := e.pageCount(t, d.Hash); n != 0 {
					t.Errorf("%d pages of the old file", n)
				}
				tc.check(t, e, d)
				e.assertLiveBlobs(t)
			})
		}
	}
}

func TestExtractLibraryTextFull(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 1000, 100)
	a := e.upload(t, ana, "a.md", []byte("A"))
	f.returns([]knowledge.Page{{Number: 1, Title: "T", Text: strings.Repeat("a", 59)}}, nil)
	if err := e.handle(t.Context(), e.jobOf(t, a.JobID)); err != nil {
		t.Fatalf("doc a: %v", err)
	}
	if got := e.get(t, a.ID); got.State != knowledge.StateIndexed || got.TextBytes != 60 {
		t.Fatalf("doc a = %+v", got)
	}

	// 60 + 41 is over 100: the document fails, at once, with no pages.
	b := e.upload(t, ana, "b.md", []byte("B"))
	f.returns([]knowledge.Page{{Number: 1, Text: strings.Repeat("b", 41)}}, nil)
	e.runOnce(t, f)
	got := e.get(t, b.ID)
	if got.State != knowledge.StateFailed || got.FailureReason != knowledge.ReasonLibraryTextFull ||
		got.TextBytes != 0 {
		t.Errorf("doc b = %+v", got)
	}
	if n := e.pageCount(t, b.Hash); n != 0 {
		t.Errorf("%d pages of doc b", n)
	}
	e.assertJobFailedOnce(t, b.JobID)

	// A failed document's text does not count: 60 + 40 is exactly 100.
	c := e.upload(t, ana, "c.md", []byte("C"))
	f.returns([]knowledge.Page{{Number: 1, Text: strings.Repeat("c", 40)}}, nil)
	if err := e.handle(t.Context(), e.jobOf(t, c.JobID)); err != nil {
		t.Fatalf("doc c: %v", err)
	}
	if got := e.get(t, c.ID); got.State != knowledge.StateIndexed || got.TextBytes != 40 {
		t.Errorf("doc c = %+v", got)
	}
}

// assertJobFailedOnce checks that job id failed after one attempt: its
// handler error was permanent.
func (e *env) assertJobFailedOnce(t *testing.T, id int64) {
	t.Helper()
	row, ok, err := e.sched.Get(t.Context(), knowledge.KindExtract, id)
	if err != nil || !ok {
		t.Fatalf("job %d: ok=%v err=%v", id, ok, err)
	}
	if row.State != jobs.StateFailed || row.Attempts != 1 {
		t.Errorf("job = state %s after %d attempts, want failed after 1", row.State, row.Attempts)
	}
}

// Each permanent error fails the document at once with its fixed reason,
// and the job fails without another attempt.
func TestExtractPermanentErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err    error
		reason string
	}{
		{knowledge.ErrUnparseable, knowledge.ReasonUnparseable},
		{knowledge.ErrTextTooLarge, knowledge.ReasonTextTooLarge},
		{knowledge.ErrTooManyPages, knowledge.ReasonTooManyPages},
		{knowledge.ErrTimeLimit, knowledge.ReasonTimeLimit},
		{knowledge.ErrMemoryLimit, knowledge.ReasonMemoryLimit},
		{knowledge.ErrBadOutput, knowledge.ReasonFailed},
	}
	for _, tc := range cases {
		t.Run(tc.err.Error(), func(t *testing.T) {
			t.Parallel()
			e, f := newExtractEnv(t, 1000, 10000)
			d := e.upload(t, ana, "a.docx", []byte("PK"))
			f.returns(nil, fmt.Errorf("childproc: %w", tc.err))
			e.runOnce(t, f)

			got := e.get(t, d.ID)
			if got.State != knowledge.StateFailed || got.FailureReason != tc.reason {
				t.Errorf("doc = %+v, want failed %q", got, tc.reason)
			}
			if f.calls[0].typ != knowledge.TypeDOCX {
				t.Errorf("type = %q", f.calls[0].typ)
			}
			e.assertJobFailedOnce(t, d.JobID)
		})
	}
}

// Any other error leaves the document extracting and the job queued for
// its next attempt.
func TestExtractTransientErrorIsRetried(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("A"))
	f.returns(nil, errors.New("childproc: start: resource temporarily unavailable"))
	e.runOnce(t, f)
	e.assertRetried(t, d, "resource temporarily unavailable")
}

// assertRetried checks that d is still extracting and its job is queued
// for a later attempt after one, with lastErr in its last error.
func (e *env) assertRetried(t *testing.T, d knowledge.Document, lastErr string) {
	t.Helper()
	got := e.get(t, d.ID)
	if got.State != knowledge.StateExtracting || got.FailureReason != "" || got.JobID != d.JobID {
		t.Errorf("doc = %+v, want extracting", got)
	}
	row, ok, err := e.sched.Get(t.Context(), knowledge.KindExtract, d.JobID)
	if err != nil || !ok {
		t.Fatalf("job: ok=%v err=%v", ok, err)
	}
	if row.State != jobs.StateQueued || row.Attempts != 1 || !row.RunAfter.After(svcNow) ||
		!strings.Contains(row.LastError, lastErr) {
		t.Errorf("job = %+v, want queued for a later attempt", row)
	}
}

// A file that cannot be opened is a transient error.
func TestExtractOpenErrorIsRetried(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("A"))
	e.blobs.setOpenErr(errors.New("blobfs: open upload: input/output error"))
	opened := make(chan struct{})
	e.blobs.afterOpen.set(func() { close(opened) })
	e.runUntil(t, opened)

	if n := f.callCount(); n != 0 {
		t.Errorf("Extract calls = %d", n)
	}
	e.assertRetried(t, d, "input/output error")
}

// When the Write that records a permanent failure fails, the attempt is
// transient, so a later one records the file's own reason rather than the
// failed hook's.
func TestExtractFailureWriteErrorIsRetried(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("A"))
	f.set(func(context.Context) ([]knowledge.Page, error) {
		e.tx.setFailNext(errors.New("database is locked"))
		return nil, fmt.Errorf("childproc: %w", knowledge.ErrUnparseable)
	})
	e.runOnce(t, f)
	e.assertRetried(t, d, "record failure: database is locked")
}

// The handler checks the Extractor's pages against ADR 0008 §4 again: at
// most MaxPages pages and maxFile bytes of text, titles and blank pages
// included.
func TestExtractChecksLimits(t *testing.T) {
	t.Parallel()
	page := func(title, text string) knowledge.Page { return knowledge.Page{Title: title, Text: text} }
	blank := func(n int) []knowledge.Page { return make([]knowledge.Page, n) }
	cases := []struct {
		name      string
		pages     []knowledge.Page
		wantState knowledge.State
		reason    string
	}{
		{"text at the limit", []knowledge.Page{page("T", strings.Repeat("a", 49)), page("", strings.Repeat(" ", 50))},
			knowledge.StateIndexed, ""},
		{"text over the limit", []knowledge.Page{page("T", strings.Repeat("a", 49)), page("", strings.Repeat(" ", 51))},
			knowledge.StateFailed, knowledge.ReasonTextTooLarge},
		{"pages at the limit", blank(knowledge.MaxPages), knowledge.StateNoText, ""},
		{"pages over the limit", blank(knowledge.MaxPages + 1), knowledge.StateFailed, knowledge.ReasonTooManyPages},
	}
	if knowledge.MaxPages != 5000 {
		t.Fatalf("MaxPages = %d", knowledge.MaxPages)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, f := newExtractEnv(t, 100, 10000)
			d := e.upload(t, ana, "a.md", []byte("A"))
			for i := range tc.pages {
				tc.pages[i].Number = i + 1
			}
			f.returns(tc.pages, nil)
			e.runOnce(t, f)

			got := e.get(t, d.ID)
			if got.State != tc.wantState || got.FailureReason != tc.reason {
				t.Errorf("doc = %+v, want %s %q", got, tc.wantState, tc.reason)
			}
			if tc.wantState == knowledge.StateFailed {
				e.assertJobFailedOnce(t, d.JobID)
				if n := e.pageCount(t, d.Hash); n != 0 {
					t.Errorf("%d pages stored", n)
				}
				return
			}
			if s := e.jobState(t, d.JobID); s != jobs.StateSucceeded {
				t.Errorf("job state = %s", s)
			}
		})
	}
}

// A file with no text never fails as "library text full", even when the
// library's text is over its limit, as after DOCUMENT_MAX_TOTAL_MB was
// lowered.
func TestExtractNoTextIgnoresLibraryTextLimit(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 1000, 10)
	a := e.upload(t, ana, "a.md", []byte("A"))
	f.returns([]knowledge.Page{{Number: 1, Text: strings.Repeat("a", 10)}}, nil)
	if err := e.handle(t.Context(), e.jobOf(t, a.JobID)); err != nil {
		t.Fatalf("doc a: %v", err)
	}
	b := e.upload(t, ana, "b.md", []byte("B"))
	f.returns([]knowledge.Page{{Number: 1, Title: "Scan", Text: "  "}}, nil)
	lowered := e.service(1000, 5, e.blobs, e.tx)
	if err := lowered.ExtractKind().Handler(t.Context(), e.jobOf(t, b.JobID)); err != nil {
		t.Fatalf("doc b: %v", err)
	}
	if got := e.get(t, b.ID); got.State != knowledge.StateNoText || got.FailureReason != "" {
		t.Errorf("doc b = %+v, want no_text", got)
	}
}

// When the attempt's context ends, Extract returns its error: that is not
// a failure of the file, even if the error also wraps a permanent one.
func TestExtractContextEndIsNotPermanent(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("A"))
	ctx, cancel := context.WithCancel(t.Context())
	f.set(func(ctx context.Context) ([]knowledge.Page, error) {
		cancel()
		return nil, errors.Join(ctx.Err(), knowledge.ErrTimeLimit)
	})
	job := e.jobOf(t, d.JobID)
	// Nothing is recorded for the attempt, not even a failure.
	e.tx.afterWrite.set(func() { t.Error("the handler ran a Write") })
	err := e.handle(ctx, job)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("handler err = %v, want context.Canceled", err)
	}
	e.tx.afterWrite.take()
	if got := e.get(t, d.ID); got.State != knowledge.StateExtracting || got.FailureReason != "" {
		t.Errorf("doc = %+v, want extracting", got)
	}
}

func TestExtractFailedHook(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		reason jobs.Reason
		// setup prepares d and returns the job the hook sees.
		setup      func(t *testing.T, e *env, d knowledge.Document) jobs.Job
		wantFailed bool
	}{
		{"current job", jobs.ReasonFailed, func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			return e.jobOf(t, d.JobID)
		}, true},
		{"cancelled", jobs.ReasonCancelled, func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			return e.jobOf(t, d.JobID)
		}, false},
		{"stale job", jobs.ReasonFailed, func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			job := e.jobOf(t, d.JobID)
			job.ID = d.JobID + 100
			return job
		}, false},
		{"another hash", jobs.ReasonFailed, func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			job := e.jobOf(t, d.JobID)
			job.Payload = fmt.Appendf(nil, `{"document_id":%d,"hash":%q}`, d.ID, sha([]byte("other")))
			return job
		}, false},
		{"deleted", jobs.ReasonFailed, func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			job := e.jobOf(t, d.JobID)
			if err := e.svc.Delete(t.Context(), bob, d.ID); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			return job
		}, false},
		// extracted is no longer final: indexing runs next (ADR 0010 §5).
		{"extracted", jobs.ReasonFailed, func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			e.addPages(t, d)
			return e.jobOf(t, d.JobID)
		}, true},
		{"final", jobs.ReasonFailed, func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			err := e.db.Write(t.Context(), func(ctx context.Context) error {
				ok, err := e.repo.MarkExtracted(ctx, d.ID, d.JobID, d.Hash, nil, knowledge.StateNoText, 0)
				if err == nil && !ok {
					err = errors.New("not marked")
				}
				return err
			})
			if err != nil {
				t.Fatalf("MarkExtracted: %v", err)
			}
			return e.jobOf(t, d.JobID)
		}, false},
		{"bad payload", jobs.ReasonFailed, func(t *testing.T, e *env, d knowledge.Document) jobs.Job {
			job := e.jobOf(t, d.JobID)
			job.Payload = []byte(`{}`)
			return job
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, f := newExtractEnv(t, 1000, 10000)
			d := e.upload(t, ana, "a.md", []byte("A"))
			job := tc.setup(t, e, d)
			before := e.get(t, d.ID)

			hook := e.svc.ExtractKind().OnFailed
			err := e.db.Write(t.Context(), func(ctx context.Context) error {
				return hook(ctx, job, tc.reason, "panic: secret-ish detail")
			})
			if err != nil {
				t.Fatalf("hook: %v", err)
			}
			if n := f.callCount(); n != 0 {
				t.Errorf("Extract calls = %d", n)
			}
			after := e.get(t, d.ID)
			if tc.wantFailed {
				if after.State != knowledge.StateFailed || after.FailureReason != knowledge.ReasonFailed ||
					after.TextBytes != 0 {
					t.Errorf("doc = %+v, want failed %q with no text", after, knowledge.ReasonFailed)
				}
				if n := e.pageCount(t, d.Hash); n != 0 {
					t.Errorf("pages = %d, want none", n)
				}
				return
			}
			if after.State != before.State || after.FailureReason != before.FailureReason ||
				after.TextBytes != before.TextBytes {
				t.Errorf("doc = %+v, was %+v", after, before)
			}
		})
	}
}

// chunkBodies returns the folded bodies of the chunks of hash, in order.
func (e *env) chunkBodies(t *testing.T, hash string) []string {
	t.Helper()
	rows, err := e.db.Reader().QueryContext(t.Context(),
		"SELECT body FROM document_chunks WHERE hash = ? ORDER BY seq", hash)
	if err != nil {
		t.Fatalf("query chunks: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			t.Fatalf("scan chunk: %v", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("chunks: %v", err)
	}
	return out
}

// addChunks stores chunks of hash with the given bodies, as an earlier
// attempt would have.
func (e *env) addChunks(t *testing.T, hash string, bodies ...string) {
	t.Helper()
	chunks := make([]knowledge.Chunk, len(bodies))
	for i, b := range bodies {
		chunks[i] = knowledge.Chunk{Seq: i + 1, Page: 1, Start: 0, End: len(b), Body: b}
	}
	err := e.db.Write(t.Context(), func(ctx context.Context) error {
		return e.repo.InsertChunks(ctx, hash, chunks)
	})
	if err != nil {
		t.Fatalf("InsertChunks: %v", err)
	}
}

// search returns the ids of the documents of the hits for q.
func (e *env) search(t *testing.T, q string) []int64 {
	t.Helper()
	hits, err := e.repo.Search(t.Context(), knowledge.MatchExpr(knowledge.QueryPhrases(q)), 20)
	if err != nil {
		t.Fatalf("Search %q: %v", q, err)
	}
	ids := []int64{}
	for _, h := range hits {
		ids = append(ids, h.DocumentID)
	}
	return ids
}

// numberedPages returns n PDF pages, each its own chunk.
func numberedPages(n int) []knowledge.Page {
	pages := make([]knowledge.Page, n)
	for i := range pages {
		pages[i] = knowledge.Page{Number: i + 1, Text: fmt.Sprintf("page %d text", i+1)}
	}
	return pages
}

// Extraction goes on to indexing in the same attempt (ADR 0010 §5): the
// document ends indexed with as many chunks as were written, in batches of
// at most ChunkBatch, and its pages stay stored.
func TestExtractThenIndex(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 100000, 1000000)
	d := e.upload(t, ana, "a.pdf", []byte("%PDF-1.7"))
	const n = knowledge.ChunkBatch*2 + 50
	f.returns(numberedPages(n), nil)
	e.runOnce(t, f)

	got := e.get(t, d.ID)
	if got.State != knowledge.StateIndexed || got.ChunkCount != n || got.FailureReason != "" {
		t.Errorf("doc = %+v, want indexed with %d chunks", got, n)
	}
	bodies := e.chunkBodies(t, d.Hash)
	if len(bodies) != n || bodies[0] != "page 1 text" || bodies[n-1] != fmt.Sprintf("page %d text", n) {
		t.Errorf("%d chunks stored, want %d in page order", len(bodies), n)
	}
	if c := e.pageCount(t, d.Hash); c != n {
		t.Errorf("%d pages stored, want %d", c, n)
	}
	if s := e.jobState(t, d.JobID); s != jobs.StateSucceeded {
		t.Errorf("job state = %s", s)
	}
	if ids := e.search(t, "page 7 text"); !slices.Equal(ids, []int64{d.ID}) {
		t.Errorf("search hits = %v", ids)
	}
}

// A document already extracted, as after an attempt that stopped while
// indexing, is indexed from its stored pages without its file.
func TestIndexFromExtracted(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("A"))
	e.addPages(t, d)
	// The file is not read again.
	e.blobs.setOpenErr(errors.New("blobfs: file must not be opened"))

	if err := e.handle(t.Context(), e.jobOf(t, d.JobID)); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if n := f.callCount(); n != 0 {
		t.Errorf("Extract calls = %d", n)
	}
	got := e.get(t, d.ID)
	if got.State != knowledge.StateIndexed || got.ChunkCount != 2 || got.TextBytes != 6 {
		t.Errorf("doc = %+v, want indexed with 2 chunks", got)
	}
	if b := e.chunkBodies(t, d.Hash); !slices.Equal(b, []string{"one", "two"}) {
		t.Errorf("chunks = %q", b)
	}
	if p := e.pages(t, d.Hash); len(p) != 2 {
		t.Errorf("pages = %+v", p)
	}
}

// Chunks an earlier attempt left for the hash are replaced, also when the
// document turns out to have no chunk at all (ADR 0010 §5).
func TestIndexRetryDeletesOldChunks(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		pages []knowledge.Page
		want  []string
	}{
		{"pages", []knowledge.Page{{Number: 1, Text: "one"}, {Number: 2, Text: "two"}}, []string{"one", "two"}},
		{"no pages", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, _ := newExtractEnv(t, 1000, 10000)
			d := e.upload(t, ana, "a.md", []byte("A"))
			err := e.db.Write(t.Context(), func(ctx context.Context) error {
				ok, err := e.repo.MarkExtracted(ctx, d.ID, d.JobID, d.Hash, tc.pages, knowledge.StateExtracted, 6)
				if err == nil && !ok {
					err = errors.New("not marked")
				}
				return err
			})
			if err != nil {
				t.Fatalf("MarkExtracted: %v", err)
			}
			e.addChunks(t, d.Hash, "stale one", "stale two", "stale three")

			if err := e.handle(t.Context(), e.jobOf(t, d.JobID)); err != nil {
				t.Fatalf("handler: %v", err)
			}
			got := e.get(t, d.ID)
			if got.State != knowledge.StateIndexed || got.ChunkCount != int64(len(tc.want)) {
				t.Errorf("doc = %+v, want indexed with %d chunks", got, len(tc.want))
			}
			if b := e.chunkBodies(t, d.Hash); !slices.Equal(b, tc.want) {
				t.Errorf("chunks = %q, want %q", b, tc.want)
			}
			if ids := e.search(t, "stale"); len(ids) != 0 {
				t.Errorf("search stale = %v", ids)
			}
		})
	}
}

// afterFirstBatch arms e.tx so fn runs once the indexing of d has written
// its first batch: write 1 records the pages, write 2 the first batch.
func (e *env) afterFirstBatch(t *testing.T, d knowledge.Document, fn func()) {
	t.Helper()
	writes := 0
	var next func()
	next = func() {
		writes++
		if writes < 2 {
			e.tx.afterWrite.set(next)
			return
		}
		if n := len(e.chunkBodies(t, d.Hash)); n != knowledge.ChunkBatch {
			t.Errorf("%d chunks after the first batch, want %d", n, knowledge.ChunkBatch)
		}
		fn()
	}
	e.tx.afterWrite.set(next)
}

// A replace or a delete between two indexing transactions wins: the next
// transaction finds the row moved on, writes nothing, and the handler
// returns nil.
func TestIndexStopsWhenReplacedMidway(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// change moves the row on and returns a check of the row after.
		change func(t *testing.T, e *env, d knowledge.Document) func(got knowledge.Document) bool
	}{
		{"replace", func(t *testing.T, e *env, d knowledge.Document) func(knowledge.Document) bool {
			r := e.replace(t, bob, d.ID, "b.pdf", []byte("%PDF-1.7 B"))
			return func(got knowledge.Document) bool {
				return got.DeletedAt == nil && got.State == knowledge.StateExtracting && got.Hash == r.Hash &&
					got.JobID == r.JobID
			}
		}},
		{"delete", func(t *testing.T, e *env, d knowledge.Document) func(knowledge.Document) bool {
			if err := e.svc.Delete(t.Context(), bob, d.ID); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			return func(got knowledge.Document) bool {
				return got.DeletedAt != nil && got.State == knowledge.StateExtracted && got.Hash == d.Hash
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, f := newExtractEnv(t, 100000, 1000000)
			d := e.upload(t, ana, "a.pdf", []byte("%PDF-1.7"))
			f.returns(numberedPages(knowledge.ChunkBatch+50), nil)

			var check func(knowledge.Document) bool
			e.afterFirstBatch(t, d, func() { check = tc.change(t, e, d) })

			if err := e.handle(t.Context(), e.jobOf(t, d.JobID)); err != nil {
				t.Fatalf("handler: %v, want nil for a stale job", err)
			}
			if check == nil {
				t.Fatal("the change did not run")
			}
			if b := e.chunkBodies(t, d.Hash); len(b) != 0 {
				t.Errorf("%d chunks of the old file left", len(b))
			}
			if n := e.pageCount(t, d.Hash); n != 0 {
				t.Errorf("%d pages of the old file left", n)
			}
			if got := e.get(t, d.ID); !check(got) || got.ChunkCount != 0 {
				t.Errorf("doc = %+v, want the %s's row", got, tc.name)
			}
		})
	}
}

// When the attempt's context ends between two indexing transactions, the
// handler returns its error and the document stays extracted, with no
// chunk count, for the next attempt.
func TestIndexContextEndMidway(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 100000, 1000000)
	d := e.upload(t, ana, "a.pdf", []byte("%PDF-1.7"))
	f.returns(numberedPages(knowledge.ChunkBatch+50), nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.afterFirstBatch(t, d, cancel)

	err := e.handle(ctx, e.jobOf(t, d.JobID))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("handler err = %v, want context.Canceled", err)
	}
	got := e.get(t, d.ID)
	if got.State != knowledge.StateExtracted || got.ChunkCount != 0 || got.JobID != d.JobID {
		t.Errorf("doc = %+v, want extracted", got)
	}
	if n := e.pageCount(t, d.Hash); n != knowledge.ChunkBatch+50 {
		t.Errorf("%d pages stored, want %d", n, knowledge.ChunkBatch+50)
	}
	if b := e.chunkBodies(t, d.Hash); len(b) != knowledge.ChunkBatch {
		t.Errorf("%d chunks stored, want the first batch only", len(b))
	}
}

// The failed hook on a document that failed while extracted removes its
// pages and chunks: a failed document holds no text (ADR 0010 §5).
func TestIndexFailedHookFromExtracted(t *testing.T) {
	t.Parallel()
	e, _ := newExtractEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("A"))
	e.addPages(t, d)
	e.addChunks(t, d.Hash, "one")

	hook := e.svc.ExtractKind().OnFailed
	err := e.db.Write(t.Context(), func(ctx context.Context) error {
		return hook(ctx, e.jobOf(t, d.JobID), jobs.ReasonFailed, "boom")
	})
	if err != nil {
		t.Fatalf("hook: %v", err)
	}
	got := e.get(t, d.ID)
	if got.State != knowledge.StateFailed || got.FailureReason != knowledge.ReasonFailed || got.TextBytes != 0 ||
		got.ChunkCount != 0 {
		t.Errorf("doc = %+v, want failed with no text", got)
	}
	if n := e.pageCount(t, d.Hash); n != 0 {
		t.Errorf("%d pages left", n)
	}
	if b := e.chunkBodies(t, d.Hash); len(b) != 0 {
		t.Errorf("%d chunks left", len(b))
	}
}

// A Write that fails while indexing is transient: the document stays
// extracted, with its pages, for the next attempt, which indexes it.
func TestIndexWriteErrorIsRetried(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("A"))
	f.returns([]knowledge.Page{{Number: 1, Text: "one"}}, nil)
	// Write 1 records the pages; write 2, the first batch, fails.
	e.tx.afterWrite.set(func() { e.tx.setFailNext(errors.New("database is locked")) })
	job := e.jobOf(t, d.JobID)
	err := e.handle(t.Context(), job)
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("handler err = %v, want the Write's error", err)
	}
	if got := e.get(t, d.ID); got.State != knowledge.StateExtracted || got.ChunkCount != 0 {
		t.Errorf("doc = %+v, want extracted", got)
	}
	if err := e.handle(t.Context(), job); err != nil {
		t.Fatalf("second attempt: %v", err)
	}
	if n := f.callCount(); n != 1 {
		t.Errorf("Extract calls = %d, want 1", n)
	}
	if got := e.get(t, d.ID); got.State != knowledge.StateIndexed || got.ChunkCount != 1 {
		t.Errorf("doc = %+v, want indexed", got)
	}
}

// Replacing an indexed document removes the old file's chunks in the
// replace's transaction, and the new file is indexed: search finds only
// the new text (#18 AC 5, ADR 0010 §6).
func TestReplaceReindexes(t *testing.T) {
	t.Parallel()
	e, f := newExtractEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("A"))
	f.returns([]knowledge.Page{{Number: 1, Text: "alpha runbook"}}, nil)
	if err := e.handle(t.Context(), e.jobOf(t, d.JobID)); err != nil {
		t.Fatalf("first file: %v", err)
	}
	if ids := e.search(t, "alpha"); !slices.Equal(ids, []int64{d.ID}) {
		t.Fatalf("search alpha before = %v", ids)
	}

	// Right after the replace's Write commits, before anything else runs.
	var leftAfterCommit = -1
	e.tx.afterWrite.set(func() { leftAfterCommit = len(e.chunkBodies(t, d.Hash)) })
	r := e.replace(t, bob, d.ID, "b.md", []byte("B"))
	if leftAfterCommit != 0 {
		t.Errorf("%d chunks of the old file after the replace's Write", leftAfterCommit)
	}
	if ids := e.search(t, "alpha"); len(ids) != 0 {
		t.Errorf("search alpha after the replace = %v", ids)
	}

	f.returns([]knowledge.Page{{Number: 1, Text: "bravo runbook"}}, nil)
	if err := e.handle(t.Context(), e.jobOf(t, r.JobID)); err != nil {
		t.Fatalf("new file: %v", err)
	}
	if got := e.get(t, d.ID); got.State != knowledge.StateIndexed || got.Hash != r.Hash || got.ChunkCount != 1 {
		t.Errorf("doc = %+v, want the new file indexed", got)
	}
	if ids := e.search(t, "alpha"); len(ids) != 0 {
		t.Errorf("search alpha = %v", ids)
	}
	if ids := e.search(t, "bravo"); !slices.Equal(ids, []int64{d.ID}) {
		t.Errorf("search bravo = %v", ids)
	}
	if ids := e.search(t, "runbook"); !slices.Equal(ids, []int64{d.ID}) {
		t.Errorf("search runbook = %v, want one hit", ids)
	}
}

// setJobState moves job id to state, as an earlier run would have left it.
func (e *env) setJobState(t *testing.T, id int64, state jobs.State) {
	t.Helper()
	e.markRunning(t, id)
	if state == jobs.StateRunning {
		return
	}
	err := e.db.Write(t.Context(), func(ctx context.Context) error {
		var ok bool
		var err error
		if state == jobs.StateSucceeded {
			ok, err = e.js.MarkSucceeded(ctx, id, svcNow)
		} else {
			ok, err = e.js.MarkFinal(ctx, id, jobs.StateRunning, state, nil, svcNow)
		}
		if err == nil && !ok {
			err = errors.New("job not running")
		}
		return err
	})
	if err != nil {
		t.Fatalf("MarkFinal: %v", err)
	}
}

// At start, each live extracting or extracted document whose current job
// is not queued or running gets a new doc.extract job as its current job
// (ADR 0010 §5).
func TestRequeueAtStart(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)

	// Extracted, as the migration's reset would not leave it, and its job
	// succeeded.
	extracted := e.upload(t, ana, "a.md", []byte("A"))
	e.addPages(t, extracted)
	e.setJobState(t, extracted.JobID, jobs.StateSucceeded)
	// Extracting with no job row: the migration reset an extracted
	// document whose job was removed.
	missing := e.upload(t, ana, "b.md", []byte("B"))
	err := e.db.Write(t.Context(), func(ctx context.Context) error {
		q, err := e.db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "DELETE FROM jobs WHERE id = ?", missing.JobID)
		return err
	})
	if err != nil {
		t.Fatalf("delete job: %v", err)
	}
	// Extracting, its job failed without the hook reaching it.
	failedJob := e.upload(t, ana, "c.md", []byte("C"))
	e.setJobState(t, failedJob.JobID, jobs.StateFailed)
	// Left alone: queued, running, and final documents.
	queued := e.upload(t, ana, "d.md", []byte("D"))
	running := e.upload(t, ana, "e.md", []byte("E"))
	e.markRunning(t, running.JobID)
	final := e.upload(t, ana, "f.md", []byte("F"))
	e.markFailed(t, final)
	e.setJobState(t, final.JobID, jobs.StateFailed)
	deleted := e.upload(t, ana, "g.md", []byte("G"))
	if err := e.svc.Delete(t.Context(), bob, deleted.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if err := e.svc.Requeue(t.Context()); err != nil {
		t.Fatalf("Requeue: %v", err)
	}

	for _, d := range []knowledge.Document{extracted, missing, failedJob} {
		got := e.get(t, d.ID)
		if got.JobID == d.JobID || got.JobID <= 0 || got.State != d.State && d.ID != extracted.ID {
			t.Errorf("doc %d = %+v, want a new job", d.ID, got)
			continue
		}
		if s := e.jobState(t, got.JobID); s != jobs.StateQueued {
			t.Errorf("doc %d: new job state = %s", d.ID, s)
		}
		if p := e.payload(t, got.JobID); len(p) != 2 || p["document_id"] != float64(d.ID) || p["hash"] != d.Hash {
			t.Errorf("doc %d: payload = %v", d.ID, p)
		}
	}
	if got := e.get(t, extracted.ID); got.State != knowledge.StateExtracted || e.pageCount(t, extracted.Hash) != 2 {
		t.Errorf("extracted doc = %+v, want still extracted with its pages", got)
	}
	for _, d := range []knowledge.Document{queued, running, final, deleted} {
		if got := e.get(t, d.ID); got.JobID != d.JobID {
			t.Errorf("doc %d: job %d, want %d kept", d.ID, got.JobID, d.JobID)
		}
	}

	// A second call finds every current job queued or running.
	before := e.jobCount(t)
	if err := e.svc.Requeue(t.Context()); err != nil {
		t.Fatalf("second Requeue: %v", err)
	}
	if after := e.jobCount(t); after != before {
		t.Errorf("jobs = %d after a second Requeue, were %d", after, before)
	}
}

func (e *env) jobCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.db.Reader().QueryRowContext(t.Context(), "SELECT count(*) FROM jobs").Scan(&n); err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	return n
}

// movingRepo runs afterNeeds once NeedsExtractJob has returned, so a test
// can move a row on before Requeue's Write.
type movingRepo struct {
	knowledge.Repository
	afterNeeds hook
}

func (m *movingRepo) NeedsExtractJob(ctx context.Context) ([]knowledge.Document, error) {
	docs, err := m.Repository.NeedsExtractJob(ctx)
	if h := m.afterNeeds.take(); h != nil {
		h()
	}
	return docs, err
}

// Requeue re-reads each row in its Write: a document replaced or deleted
// after the list was read keeps what the change gave it.
func TestRequeueSkipsRowsThatMovedOn(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(t *testing.T, e *env, d knowledge.Document)
		check  func(t *testing.T, e *env, got knowledge.Document)
	}{
		{"replace", func(t *testing.T, e *env, d knowledge.Document) {
			e.replace(t, bob, d.ID, "b.md", []byte("B"))
		}, func(t *testing.T, e *env, got knowledge.Document) {
			if got.Hash != sha([]byte("B")) {
				t.Errorf("doc = %+v, want the replacement", got)
			}
			if p := e.payload(t, got.JobID); p["hash"] != got.Hash {
				t.Errorf("current job payload = %v, want the new hash", p)
			}
		}},
		{"delete", func(t *testing.T, e *env, d knowledge.Document) {
			if err := e.svc.Delete(t.Context(), bob, d.ID); err != nil {
				t.Fatalf("Delete: %v", err)
			}
		}, func(t *testing.T, _ *env, got knowledge.Document) {
			if got.DeletedAt == nil {
				t.Errorf("doc = %+v, want deleted", got)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, 1000, 10000)
			d := e.upload(t, ana, "a.md", []byte("A"))
			// Its job failed, so Requeue would give it a new one.
			e.setJobState(t, d.JobID, jobs.StateFailed)

			repo := &movingRepo{Repository: e.repo}
			deps := e.deps(1000, 10000, e.blobs, e.tx)
			deps.Repo = repo
			svc := knowledge.NewService(deps)
			var changed knowledge.Document
			jobsAfterChange := -1
			repo.afterNeeds.set(func() {
				tc.change(t, e, d)
				changed = e.get(t, d.ID)
				jobsAfterChange = e.jobCount(t)
			})

			if err := svc.Requeue(t.Context()); err != nil {
				t.Fatalf("Requeue: %v", err)
			}
			got := e.get(t, d.ID)
			if got.JobID != changed.JobID || got.Hash != changed.Hash || got.State != changed.State {
				t.Errorf("doc = %+v, the change left %+v", got, changed)
			}
			if n := e.jobCount(t); n != jobsAfterChange {
				t.Errorf("jobs = %d after Requeue, %d after the change: Requeue queued one", n, jobsAfterChange)
			}
			tc.check(t, e, got)
		})
	}
}
