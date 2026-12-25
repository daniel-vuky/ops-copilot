package knowledge_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/blobfs"
	knowsqlite "github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/sqlite"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// svcNow is the time of these tests, on a whole millisecond so it survives
// the round trip through the database.
var svcNow = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

// mib is 2^20 bytes, the slack the pre-check allows for multipart framing.
const mib = 1 << 20

var (
	ana = auth.Principal{Email: "ana@example.test", Name: "Ana Example"}
	bob = auth.Principal{Email: "bob@example.test", Name: "Bob Example"}
)

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

// hook is a function a test arms for the next call of a wrapper only.
type hook struct {
	mu sync.Mutex
	fn func()
}

func (h *hook) set(fn func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fn = fn
}

// take returns the armed function, or nil, and disarms it.
func (h *hook) take() func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn := h.fn
	h.fn = nil
	return fn
}

// gatedTx runs afterWrite once the inner Write has returned, so a test can
// pause the service right after a commit (or a rollback). failNext, when
// set, is returned by the next Write instead of running it, once.
type gatedTx struct {
	inner      store.Transactor
	afterWrite hook

	mu       sync.Mutex
	failNext error
}

// setFailNext makes the next Write return err without running.
func (g *gatedTx) setFailNext(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failNext = err
}

func (g *gatedTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	g.mu.Lock()
	forced := g.failNext
	g.failNext = nil
	g.mu.Unlock()
	if forced != nil {
		return forced
	}
	err := g.inner.Write(ctx, fn)
	if h := g.afterWrite.take(); h != nil {
		h()
	}
	return err
}

// gatedBlobs runs afterStage once the inner Stage has returned, before the
// service takes its lock. Remove, which runs under the lock, has no gate.
// publishErr, when set, is returned by Publish after the inner Publish ran,
// with the inner created flag.
type gatedBlobs struct {
	knowledge.BlobStore
	afterStage hook
	afterOpen  hook

	mu         sync.Mutex
	publishErr error
	openErr    error
}

// Open returns openErr when set, else opens through the inner store. Then
// it runs afterOpen, if armed.
func (g *gatedBlobs) Open(hash string) (io.ReadCloser, error) {
	g.mu.Lock()
	forced := g.openErr
	g.mu.Unlock()
	if h := g.afterOpen.take(); h != nil {
		defer h()
	}
	if forced != nil {
		return nil, forced
	}
	return g.BlobStore.Open(hash)
}

func (g *gatedBlobs) setOpenErr(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.openErr = err
}

func (g *gatedBlobs) Publish(st knowledge.Staged) (bool, error) {
	created, err := g.BlobStore.Publish(st)
	g.mu.Lock()
	forced := g.publishErr
	g.mu.Unlock()
	if forced != nil {
		return created, errors.Join(err, forced)
	}
	return created, err
}

func (g *gatedBlobs) setPublishErr(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.publishErr = err
}

func (g *gatedBlobs) Stage(r io.Reader, limit int64) (knowledge.Staged, error) {
	st, err := g.BlobStore.Stage(r, limit)
	if h := g.afterStage.take(); h != nil {
		h()
	}
	return st, err
}

// recordingJobs wraps the real scheduler: it records Stop calls and can
// force an Enqueue or Cancel error. beforeEnqueueErr runs once, before a
// forced Enqueue error is returned. Stop runs after a commit, outside the
// service lock, so afterStop can park a replace or a delete between its
// commit and the removal of the previous file.
type recordingJobs struct {
	inner            *jobs.Scheduler
	beforeEnqueueErr hook
	// afterStop runs once, after a Stop call was recorded and passed on.
	afterStop hook

	mu         sync.Mutex
	enqueueErr error
	cancelErr  error
	stops      []int64
}

func (r *recordingJobs) Enqueue(ctx context.Context, kind string, payload []byte,
	opts ...jobs.EnqueueOption,
) (int64, error) {
	r.mu.Lock()
	err := r.enqueueErr
	r.mu.Unlock()
	if err != nil {
		if h := r.beforeEnqueueErr.take(); h != nil {
			h()
		}
		return 0, err
	}
	return r.inner.Enqueue(ctx, kind, payload, opts...)
}

func (r *recordingJobs) Cancel(ctx context.Context, kind string, id int64) error {
	r.mu.Lock()
	err := r.cancelErr
	r.mu.Unlock()
	if err != nil {
		return err
	}
	return r.inner.Cancel(ctx, kind, id)
}

func (r *recordingJobs) Get(ctx context.Context, kind string, id int64) (jobs.Row, bool, error) {
	return r.inner.Get(ctx, kind, id)
}

func (r *recordingJobs) Stop(kind string, id int64) bool {
	r.mu.Lock()
	r.stops = append(r.stops, id)
	r.mu.Unlock()
	stopped := r.inner.Stop(kind, id)
	if h := r.afterStop.take(); h != nil {
		h()
	}
	return stopped
}

func (r *recordingJobs) setEnqueueErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.enqueueErr = err
}

func (r *recordingJobs) setCancelErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancelErr = err
}

func (r *recordingJobs) stopped() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.stops...)
}

// failedHook is the OnFailed of the stub doc.extract kind of newEnv (the
// real one is ExtractKind's); a test arms fn to see what the hook sees
// inside the Write that cancels a job.
type failedHook struct {
	mu sync.Mutex
	fn jobs.FailedHook
}

func (f *failedHook) set(fn jobs.FailedHook) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fn = fn
}

func (f *failedHook) run(ctx context.Context, job jobs.Job, reason jobs.Reason, lastErr string) error {
	f.mu.Lock()
	fn := f.fn
	f.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, job, reason, lastErr)
}

// noExtractor fails the test if the service extracts: Task 7's flows never
// do.
type noExtractor struct{ t *testing.T }

func (n noExtractor) Extract(context.Context, knowledge.Type, io.Reader, int64) ([]knowledge.Page, error) {
	n.t.Error("Extract called")
	return nil, errors.New("not here")
}

// env is a service on real adapters in a temp DATA_DIR.
type env struct {
	dir   string
	db    *platformsqlite.DB
	repo  *knowsqlite.Documents
	js    *platformsqlite.JobStore
	sched *jobs.Scheduler
	blobs *gatedBlobs
	tx    *gatedTx
	jobs  *recordingJobs
	hook  *failedHook
	// ext is the service's Extractor; nil means noExtractor.
	ext knowledge.Extractor
	t   *testing.T
	svc *knowledge.Service
}

func newEnv(t *testing.T, maxFile, maxTotal int64) *env {
	t.Helper()
	return newEnvWith(t, maxFile, maxTotal, nil)
}

// newEnvWith is newEnv with ext as the service's Extractor. A non-nil ext
// also registers the service's own doc.extract kind (ExtractKind) instead
// of the stub, so e.hook is not used.
func newEnvWith(t *testing.T, maxFile, maxTotal int64, ext knowledge.Extractor) *env {
	t.Helper()
	dir := t.TempDir()
	logger := slog.New(slog.DiscardHandler)
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{
		Dir:        dir,
		Migrations: platformsqlite.EmbeddedMigrations(),
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	bs, err := blobfs.New(dir)
	if err != nil {
		t.Fatalf("blobfs.New: %v", err)
	}
	js := platformsqlite.NewJobStore(db)
	clk := fixedClock{svcNow}
	sched := jobs.New(js, db, jobs.Options{Clock: clk, Logger: logger})
	fh := &failedHook{}

	e := &env{
		dir:   dir,
		db:    db,
		repo:  knowsqlite.NewDocuments(db),
		js:    js,
		sched: sched,
		blobs: &gatedBlobs{BlobStore: bs},
		tx:    &gatedTx{inner: db},
		jobs:  &recordingJobs{inner: sched},
		hook:  fh,
		ext:   ext,
		t:     t,
	}
	e.svc = e.service(maxFile, maxTotal, e.blobs, e.tx)

	kind := jobs.Kind{
		Name: knowledge.KindExtract,
		Handler: func(context.Context, jobs.Job) error {
			t.Error("doc.extract handler ran")
			return nil
		},
		OnFailed: fh.run,
	}
	if ext != nil {
		kind = e.svc.ExtractKind()
	}
	if err := sched.Register(kind); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := sched.Recover(t.Context()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	return e
}

// service returns another Service on e's repository, jobs and clock, with
// its own limits, blob store and transactor (and so its own lock).
func (e *env) service(maxFile, maxTotal int64, blobs knowledge.BlobStore, tx store.Transactor) *knowledge.Service {
	return knowledge.NewService(e.deps(maxFile, maxTotal, blobs, tx))
}

// deps returns the ServiceDeps of e.service, for a test that changes one.
func (e *env) deps(maxFile, maxTotal int64, blobs knowledge.BlobStore, tx store.Transactor) knowledge.ServiceDeps {
	var ext knowledge.Extractor = noExtractor{e.t}
	if e.ext != nil {
		ext = e.ext
	}
	return knowledge.ServiceDeps{
		Repo:          e.repo,
		Blobs:         blobs,
		Extractor:     ext,
		Jobs:          e.jobs,
		Tx:            tx,
		Clock:         fixedClock{svcNow},
		MaxFileBytes:  maxFile,
		MaxTotalBytes: maxTotal,
		Logger:        slog.New(slog.DiscardHandler),
	}
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func (e *env) blobPath(hash string) string {
	return filepath.Join(e.dir, "uploads", hash[:2], hash)
}

func (e *env) blobExists(t *testing.T, hash string) bool {
	t.Helper()
	_, err := os.Lstat(e.blobPath(hash))
	switch {
	case err == nil:
		return true
	case errors.Is(err, os.ErrNotExist):
		return false
	default:
		t.Fatalf("stat blob: %v", err)
		return false
	}
}

// tmpEntries returns the names left in uploads/.tmp/.
func (e *env) tmpEntries(t *testing.T) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(e.dir, "uploads", ".tmp"))
	if err != nil {
		t.Fatalf("read .tmp: %v", err)
	}
	var names []string
	for _, d := range ents {
		names = append(names, d.Name())
	}
	return names
}

// assertLiveBlobs checks the invariant of ADR 0008 §1: every live
// document's blob exists, whole.
func (e *env) assertLiveBlobs(t *testing.T) {
	t.Helper()
	docs, err := e.repo.ListLive(t.Context())
	if err != nil {
		t.Fatalf("ListLive: %v", err)
	}
	for _, d := range docs {
		fi, err := os.Lstat(e.blobPath(d.Hash))
		if err != nil {
			t.Errorf("doc %d: blob %s: %v", d.ID, d.Hash, err)
			continue
		}
		if fi.Size() != d.SizeBytes {
			t.Errorf("doc %d: blob is %d bytes, want %d", d.ID, fi.Size(), d.SizeBytes)
		}
	}
}

func (e *env) upload(t *testing.T, p auth.Principal, name string, body []byte) knowledge.Document {
	t.Helper()
	d, err := e.svc.Upload(t.Context(), p, name, bytes.NewReader(body), int64(len(body))+200)
	if err != nil {
		t.Fatalf("Upload %s: %v", name, err)
	}
	return d
}

func (e *env) jobState(t *testing.T, id int64) jobs.State {
	t.Helper()
	row, ok, err := e.sched.Get(t.Context(), knowledge.KindExtract, id)
	if err != nil || !ok {
		t.Fatalf("job %d: ok=%v err=%v", id, ok, err)
	}
	return row.State
}

func (e *env) markRunning(t *testing.T, id int64) {
	t.Helper()
	err := e.db.Write(t.Context(), func(ctx context.Context) error {
		ok, err := e.js.MarkRunning(ctx, id, svcNow)
		if err == nil && !ok {
			err = errors.New("job not queued")
		}
		return err
	})
	if err != nil {
		t.Fatalf("MarkRunning: %v", err)
	}
}

func (e *env) addPages(t *testing.T, d knowledge.Document) {
	t.Helper()
	err := e.db.Write(t.Context(), func(ctx context.Context) error {
		ok, err := e.repo.MarkExtracted(ctx, d.ID, d.JobID, d.Hash,
			[]knowledge.Page{{Number: 1, Text: "one"}, {Number: 2, Text: "two"}}, knowledge.StateExtracted, 6)
		if err == nil && !ok {
			err = errors.New("not marked")
		}
		return err
	})
	if err != nil {
		t.Fatalf("MarkExtracted: %v", err)
	}
}

func (e *env) pageCount(t *testing.T, hash string) int {
	t.Helper()
	var n int
	err := e.db.Reader().QueryRowContext(t.Context(),
		"SELECT count(*) FROM document_pages WHERE hash = ?", hash).Scan(&n)
	if err != nil {
		t.Fatalf("count pages: %v", err)
	}
	return n
}

func (e *env) get(t *testing.T, id int64) knowledge.Document {
	t.Helper()
	d, err := e.repo.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("Get %d: %v", id, err)
	}
	return d
}

// failReader fails the test when the service reads a body it should have
// refused unread.
type failReader struct{ t *testing.T }

func (f failReader) Read([]byte) (int, error) {
	f.t.Error("body read")
	return 0, io.EOF
}

// result is what a background Upload or Delete returns.
type result struct {
	doc knowledge.Document
	err error
}

// pause arms h so the next call parks: it returns a channel closed when the
// call has parked and a function that lets it go on. release may be called
// more than once, so a test defers it to free a parked call on failure.
func pause(h *hook) (reached <-chan struct{}, release func()) {
	r := make(chan struct{})
	g := make(chan struct{})
	h.set(func() {
		close(r)
		<-g
	})
	var once sync.Once
	return r, func() { once.Do(func() { close(g) }) }
}

func TestUploadStoresAndQueues(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	body := []byte("# Runbook\n")

	d, err := e.svc.Upload(t.Context(), ana, "Run\u0007book.MD", bytes.NewReader(body), -1)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if d.ID <= 0 || d.JobID <= 0 {
		t.Fatalf("ids: doc %d job %d", d.ID, d.JobID)
	}
	if d.Name != "Runbook.MD" || d.Type != knowledge.TypeMarkdown || d.Hash != sha(body) ||
		d.SizeBytes != int64(len(body)) || d.State != knowledge.StateExtracting ||
		d.UploadedBy != ana.Email || d.UploadedByName != ana.Name || !d.UploadedAt.Equal(svcNow) {
		t.Errorf("doc = %+v", d)
	}
	stored := e.get(t, d.ID)
	if stored.JobID != d.JobID || stored.Hash != d.Hash || stored.DeletedAt != nil {
		t.Errorf("stored = %+v", stored)
	}
	row, ok, err := e.sched.Get(t.Context(), knowledge.KindExtract, d.JobID)
	if err != nil || !ok {
		t.Fatalf("job: ok=%v err=%v", ok, err)
	}
	if row.State != jobs.StateQueued || row.UniqueKey != "" {
		t.Errorf("job row = %+v", row)
	}
	var payload map[string]any
	if err := json.Unmarshal(row.Payload, &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if len(payload) != 2 || payload["document_id"] != float64(d.ID) || payload["hash"] != d.Hash {
		t.Errorf("payload = %s", row.Payload)
	}
	if !e.blobExists(t, d.Hash) {
		t.Error("blob missing")
	}
	if left := e.tmpEntries(t); len(left) != 0 {
		t.Errorf(".tmp holds %v", left)
	}
	if got := e.svc.MaxFileBytes(); got != 1000 {
		t.Errorf("MaxFileBytes = %d", got)
	}
}

// MaxBodyBytes is the bound of an upload or a replacement request: the
// file limit plus the multipart slack, which the /api drain limit follows
// (ADR 0009 §3).
func TestMaxBodyBytes(t *testing.T) {
	t.Parallel()
	svc := knowledge.NewService(knowledge.ServiceDeps{MaxFileBytes: 20 << 20, MaxTotalBytes: 200 << 20})
	if got, want := svc.MaxBodyBytes(), int64(21<<20); got != want {
		t.Errorf("MaxBodyBytes = %d, want %d", got, want)
	}
}

func TestUploadAcceptsEmptyFile(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	d := e.upload(t, ana, "empty.md", nil)
	if d.SizeBytes != 0 || !e.blobExists(t, d.Hash) {
		t.Errorf("doc = %+v", d)
	}
}

func TestUploadRefusesNamesUnread(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	cases := []struct {
		name string
		want error
	}{
		{"notes.txt", knowledge.ErrUnsupportedType},
		{"", knowledge.ErrBadRequest},
		{"\xff.md", knowledge.ErrBadRequest},
		{"\u0001\u0002", knowledge.ErrUnsupportedType},
	}
	for _, c := range cases {
		_, err := e.svc.Upload(t.Context(), ana, c.name, failReader{t}, -1)
		if !errors.Is(err, c.want) {
			t.Errorf("Upload(%q) = %v, want %v", c.name, err, c.want)
		}
	}
}

func TestUploadPreCheckWithContentLength(t *testing.T) {
	t.Parallel()

	t.Run("too large", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, 100, 10000)
		_, err := e.svc.Upload(t.Context(), ana, "a.md", failReader{t}, 100+mib+1)
		if !errors.Is(err, knowledge.ErrTooLarge) {
			t.Errorf("err = %v, want ErrTooLarge", err)
		}
	})
	t.Run("at the bound is read", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, 100, 10000)
		if _, err := e.svc.Upload(t.Context(), ana, "a.md", strings.NewReader("ok"), 100+mib); err != nil {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("quota", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, 2000, 1000)
		_, err := e.svc.Upload(t.Context(), ana, "a.md", failReader{t}, 1000+mib+1)
		if !errors.Is(err, knowledge.ErrQuotaExceeded) {
			t.Errorf("err = %v, want ErrQuotaExceeded", err)
		}
	})
	t.Run("quota counts live bytes", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, 2000, 1000)
		e.upload(t, ana, "big.md", bytes.Repeat([]byte("a"), 900))
		_, err := e.svc.Upload(t.Context(), ana, "a.md", failReader{t}, 100+mib+1)
		if !errors.Is(err, knowledge.ErrQuotaExceeded) {
			t.Errorf("err = %v, want ErrQuotaExceeded", err)
		}
	})
	t.Run("too large wins over quota", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, 100, 50)
		_, err := e.svc.Upload(t.Context(), ana, "a.md", failReader{t}, 100+mib+1)
		if !errors.Is(err, knowledge.ErrTooLarge) {
			t.Errorf("err = %v, want ErrTooLarge", err)
		}
	})
	t.Run("too large wins over a full library", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, 100, 100)
		e.upload(t, ana, "full.md", bytes.Repeat([]byte("f"), 100))
		_, err := e.svc.Upload(t.Context(), ana, "a.md", failReader{t}, 100+mib+1)
		if !errors.Is(err, knowledge.ErrTooLarge) {
			t.Errorf("err = %v, want ErrTooLarge", err)
		}
	})
	t.Run("quota at the bound is read", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, 2000, 1000)
		if _, err := e.svc.Upload(t.Context(), ana, "a.md", strings.NewReader("ok"), 1000+mib); err != nil {
			t.Errorf("err = %v", err)
		}
	})
}

func TestUploadStageBoundWithoutContentLength(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		maxFile, total int64
		existing, size int
		want           error
	}{
		{"file limit", 100, 10000, 0, 101, knowledge.ErrTooLarge},
		{"file limit exact", 100, 10000, 0, 100, nil},
		{"quota smaller", 2000, 1000, 0, 1001, knowledge.ErrQuotaExceeded},
		{"quota left smaller", 100, 1000, 950, 60, knowledge.ErrQuotaExceeded},
		{"quota left exact", 100, 1000, 950, 50, nil},
		{"tie gives too large", 100, 1000, 900, 101, knowledge.ErrTooLarge},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, c.maxFile, c.total)
			if c.existing > 0 {
				// Spread over files under the file limit.
				for i, left := 0, c.existing; left > 0; i++ {
					n := min(left, int(c.maxFile))
					e.upload(t, ana, "seed.md", append(bytes.Repeat([]byte("s"), n-1), byte('0'+i)))
					left -= n
				}
			}
			_, err := e.svc.Upload(t.Context(), ana, "a.md", bytes.NewReader(bytes.Repeat([]byte("x"), c.size)), -1)
			if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
			if left := e.tmpEntries(t); len(left) != 0 {
				t.Errorf(".tmp holds %v", left)
			}
		})
	}
}

func TestUploadQuotaLeftZeroRefusesUnread(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 100, 100)
	e.upload(t, ana, "full.md", bytes.Repeat([]byte("f"), 100))
	for _, cl := range []int64{-1, 0} {
		_, err := e.svc.Upload(t.Context(), ana, "empty.md", failReader{t}, cl)
		if !errors.Is(err, knowledge.ErrQuotaExceeded) {
			t.Errorf("content length %d: err = %v, want ErrQuotaExceeded", cl, err)
		}
	}
}

// A library already over its limit, as after DOCUMENT_MAX_TOTAL_MB was
// lowered, refuses every upload unread.
func TestUploadLibraryOverLimitRefusesUnread(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	e.upload(t, ana, "big.md", bytes.Repeat([]byte("b"), 100))
	lower := e.service(1000, 50, e.blobs, e.tx)
	for _, cl := range []int64{-1, 0, 10} {
		_, err := lower.Upload(t.Context(), ana, "a.md", failReader{t}, cl)
		if !errors.Is(err, knowledge.ErrQuotaExceeded) {
			t.Errorf("content length %d: err = %v, want ErrQuotaExceeded", cl, err)
		}
	}
}

func TestUploadDuplicate(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	body := []byte("same bytes")
	first := e.upload(t, ana, "a.md", body)

	_, err := e.svc.Upload(t.Context(), bob, "b.markdown", bytes.NewReader(body), -1)
	var dup *knowledge.DuplicateError
	if !errors.As(err, &dup) || dup.DocID != first.ID {
		t.Fatalf("err = %v, want DuplicateError{%d}", err, first.ID)
	}
	if dup.Failed {
		t.Error("DuplicateError.Failed = true for a document that is not failed")
	}
	if want := "already in the library as doc " + strconv.FormatInt(first.ID, 10); !strings.Contains(err.Error(), want) {
		t.Errorf("message %q lacks %q", err.Error(), want)
	}
	if !e.blobExists(t, first.Hash) {
		t.Error("the live document's blob was removed")
	}
	if left := e.tmpEntries(t); len(left) != 0 {
		t.Errorf(".tmp holds %v", left)
	}
	docs, _, err := e.svc.List(t.Context())
	if err != nil || len(docs) != 1 {
		t.Errorf("List = %d docs, %v", len(docs), err)
	}
}

func TestUploadWriteFailureRemovesCreatedBlob(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	boom := errors.New("enqueue failed")
	e.jobs.setEnqueueErr(boom)
	body := []byte("never recorded")

	_, err := e.svc.Upload(t.Context(), ana, "a.md", bytes.NewReader(body), -1)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if e.blobExists(t, sha(body)) {
		t.Error("blob created by the failed upload is still there")
	}
	if _, ok, err := e.repo.LiveByHash(t.Context(), sha(body)); err != nil || ok {
		t.Errorf("row recorded: ok=%v err=%v", ok, err)
	}
	if left := e.tmpEntries(t); len(left) != 0 {
		t.Errorf(".tmp holds %v", left)
	}
}

// Publish created the final name but reports an error: the upload removes
// the name it created.
func TestUploadPublishErrorRemovesCreatedName(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	boom := errors.New("sync failed")
	e.blobs.setPublishErr(boom)
	body := []byte("published, then failed")

	if _, err := e.svc.Upload(t.Context(), ana, "a.md", bytes.NewReader(body), -1); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if e.blobExists(t, sha(body)) {
		t.Error("final name created by the failed Publish is still there")
	}
	if _, ok, err := e.repo.LiveByHash(t.Context(), sha(body)); err != nil || ok {
		t.Errorf("row recorded: ok=%v err=%v", ok, err)
	}
	if left := e.tmpEntries(t); len(left) != 0 {
		t.Errorf(".tmp holds %v", left)
	}
}

// The request ends inside the Write, which then fails: the removal of the
// created final name does not depend on the request's context.
func TestUploadWriteFailureRemovesBlobOnCancelledContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	boom := errors.New("enqueue failed")
	e.jobs.beforeEnqueueErr.set(cancel)
	e.jobs.setEnqueueErr(boom)
	body := []byte("cancelled mid-write")

	if _, err := e.svc.Upload(ctx, ana, "a.md", bytes.NewReader(body), -1); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if ctx.Err() == nil {
		t.Fatal("context not cancelled by the wrapper")
	}
	if e.blobExists(t, sha(body)) {
		t.Error("blob kept after the request context ended")
	}
}

func TestUploadWriteFailureKeepsBlobItDidNotCreate(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	body := []byte("shared")
	d := e.upload(t, ana, "a.md", body)
	if err := e.svc.Delete(t.Context(), ana, d.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// An orphan final name of the same bytes: the failed upload did not
	// create it, so it must not remove it (ADR 0008 §1).
	if err := os.MkdirAll(filepath.Dir(e.blobPath(d.Hash)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.blobPath(d.Hash), body, 0o600); err != nil {
		t.Fatal(err)
	}
	e.jobs.setEnqueueErr(errors.New("enqueue failed"))
	if _, err := e.svc.Upload(t.Context(), ana, "a.md", bytes.NewReader(body), -1); err == nil {
		t.Fatal("Upload succeeded")
	}
	if !e.blobExists(t, d.Hash) {
		t.Error("removed a final name it did not create")
	}
}

func TestDeleteQueuedJob(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("to delete"))
	other := e.upload(t, ana, "b.md", []byte("to keep"))
	e.addPages(t, other)

	if err := e.svc.Delete(t.Context(), bob, d.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	got := e.get(t, d.ID)
	if got.DeletedAt == nil || !got.DeletedAt.Equal(svcNow) || got.DeletedBy != bob.Email ||
		got.Name != "a.md" || got.Hash != d.Hash {
		t.Errorf("deleted row = %+v", got)
	}
	if st := e.jobState(t, d.JobID); st != jobs.StateCancelled {
		t.Errorf("job state = %s, want cancelled", st)
	}
	if s := e.jobs.stopped(); len(s) != 0 {
		t.Errorf("Stop called for %v", s)
	}
	if e.blobExists(t, d.Hash) {
		t.Error("blob kept")
	}
	if !e.blobExists(t, other.Hash) || e.pageCount(t, other.Hash) != 2 {
		t.Error("another document's blob or pages changed")
	}
	e.assertLiveBlobs(t)
}

func TestDeleteRemovesPagesAndStopsRunningJob(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("extracted"))
	e.addPages(t, d)
	if n := e.pageCount(t, d.Hash); n != 2 {
		t.Fatalf("pages = %d", n)
	}
	d2 := e.upload(t, ana, "b.md", []byte("running"))
	e.markRunning(t, d2.JobID)

	if err := e.svc.Delete(t.Context(), ana, d.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if n := e.pageCount(t, d.Hash); n != 0 {
		t.Errorf("pages left = %d", n)
	}
	if e.blobExists(t, d.Hash) {
		t.Error("blob kept")
	}

	if err := e.svc.Delete(t.Context(), ana, d2.ID); err != nil {
		t.Fatalf("Delete running: %v", err)
	}
	if s := e.jobs.stopped(); len(s) != 1 || s[0] != d2.JobID {
		t.Errorf("Stop calls = %v, want [%d]", s, d2.JobID)
	}
	if st := e.jobState(t, d2.JobID); st != jobs.StateRunning {
		t.Errorf("running job state = %s", st)
	}
	if e.blobExists(t, d2.Hash) {
		t.Error("blob kept")
	}
}

func TestDeleteNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	if err := e.svc.Delete(t.Context(), ana, 42); !errors.Is(err, knowledge.ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
	d := e.upload(t, ana, "a.md", []byte("x"))
	if err := e.svc.Delete(t.Context(), ana, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Delete(t.Context(), ana, d.ID); !errors.Is(err, knowledge.ErrNotFound) {
		t.Errorf("deleted twice: %v", err)
	}
}

func TestDeleteCancelErrorRollsBack(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("x"))
	e.addPages(t, d)
	boom := errors.New("hook failed")
	e.jobs.setCancelErr(boom)

	if err := e.svc.Delete(t.Context(), ana, d.ID); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if got := e.get(t, d.ID); got.DeletedAt != nil {
		t.Error("document deleted")
	}
	if e.pageCount(t, d.Hash) != 2 || !e.blobExists(t, d.Hash) {
		t.Error("pages or blob removed")
	}
	if len(e.jobs.stopped()) != 0 {
		t.Error("Stop called")
	}
}

func TestDeleteAfterCommitIgnoresCancelledContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("x"))
	e.markRunning(t, d.JobID)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.tx.afterWrite.set(cancel)

	if err := e.svc.Delete(ctx, ana, d.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("context not cancelled by the gate")
	}
	if e.blobExists(t, d.Hash) {
		t.Error("blob kept after the request context ended")
	}
	if s := e.jobs.stopped(); len(s) != 1 || s[0] != d.JobID {
		t.Errorf("Stop calls = %v", s)
	}
}

// Delete commits, then the same bytes are uploaded before the delete takes
// the lock to remove the file: the removal must keep it.
func TestInterleaveDeleteCommitThenReupload(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	body := []byte("same bytes")
	d := e.upload(t, ana, "a.md", body)

	reached, release := pause(&e.tx.afterWrite)
	defer release()
	done := make(chan error, 1)
	go func() { done <- e.svc.Delete(context.Background(), ana, d.ID) }()
	<-reached
	e.assertLiveBlobs(t)

	again := e.upload(t, bob, "again.md", body)
	if again.ID == d.ID {
		t.Fatal("number reused")
	}
	e.assertLiveBlobs(t)
	release()
	if err := <-done; err != nil {
		t.Fatalf("Delete: %v", err)
	}
	e.assertLiveBlobs(t)
	if !e.blobExists(t, d.Hash) {
		t.Error("blob of the live re-upload removed")
	}
}

// An upload stages the bytes, then a delete of the document that uses them
// commits and removes the file, then the upload publishes: it must create
// the file again.
func TestInterleaveReuploadStagedThenDelete(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	body := []byte("same bytes")
	d := e.upload(t, ana, "a.md", body)

	reached, release := pause(&e.blobs.afterStage)
	defer release()
	done := make(chan result, 1)
	go func() {
		doc, err := e.svc.Upload(context.Background(), bob, "again.md", bytes.NewReader(body), -1)
		done <- result{doc, err}
	}()
	<-reached

	if err := e.svc.Delete(t.Context(), ana, d.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if e.blobExists(t, d.Hash) {
		t.Fatal("delete kept the blob")
	}
	e.assertLiveBlobs(t)
	release()
	r := <-done
	if r.err != nil {
		t.Fatalf("Upload: %v", r.err)
	}
	e.assertLiveBlobs(t)
	if !e.blobExists(t, r.doc.Hash) {
		t.Error("re-upload's blob missing")
	}
}

// The same file uploaded twice at once: the one that writes second gets
// 409 with the first one's number, and the file stays.
func TestInterleaveSameFileTwice(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	body := []byte("twice")

	reached, release := pause(&e.blobs.afterStage)
	defer release()
	done := make(chan result, 1)
	go func() {
		doc, err := e.svc.Upload(context.Background(), ana, "one.md", bytes.NewReader(body), -1)
		done <- result{doc, err}
	}()
	<-reached

	second := e.upload(t, bob, "two.md", body)
	e.assertLiveBlobs(t)
	release()
	r := <-done
	var dup *knowledge.DuplicateError
	if !errors.As(r.err, &dup) || dup.DocID != second.ID {
		t.Fatalf("err = %v, want DuplicateError{%d}", r.err, second.ID)
	}
	e.assertLiveBlobs(t)
	if !e.blobExists(t, second.Hash) {
		t.Error("blob removed")
	}
	if left := e.tmpEntries(t); len(left) != 0 {
		t.Errorf(".tmp holds %v", left)
	}
}

// Two uploads both pass the pre-check and Stage; the second to write
// fails the quota check in its Write and removes the file it created.
func TestInterleaveQuotaRecheckedInWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 100, 100)
	first := bytes.Repeat([]byte("1"), 60)
	second := bytes.Repeat([]byte("2"), 60)

	reached, release := pause(&e.blobs.afterStage)
	defer release()
	done := make(chan result, 1)
	go func() {
		doc, err := e.svc.Upload(context.Background(), ana, "one.md", bytes.NewReader(first), int64(len(first)))
		done <- result{doc, err}
	}()
	<-reached

	e.upload(t, bob, "two.md", second)
	release()
	r := <-done
	if !errors.Is(r.err, knowledge.ErrQuotaExceeded) {
		t.Fatalf("err = %v, want ErrQuotaExceeded", r.err)
	}
	if e.blobExists(t, sha(first)) {
		t.Error("refused upload's blob kept")
	}
	e.assertLiveBlobs(t)
	if left := e.tmpEntries(t); len(left) != 0 {
		t.Errorf(".tmp holds %v", left)
	}
}

func TestSweep(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	live := e.upload(t, ana, "live.md", []byte("live"))
	gone := e.upload(t, ana, "gone.md", []byte("gone"))
	// A deleted document whose file a crash left behind, a file no row
	// knows and a temp file.
	if err := e.db.Write(t.Context(), func(ctx context.Context) error {
		return e.repo.MarkDeleted(ctx, gone.ID, svcNow, ana.Email)
	}); err != nil {
		t.Fatal(err)
	}
	orphan := sha([]byte("orphan"))
	if err := os.MkdirAll(filepath.Dir(e.blobPath(orphan)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.blobPath(orphan), []byte("orphan"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, "uploads", ".tmp", "upload-1"), []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := e.svc.Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if !e.blobExists(t, live.Hash) {
		t.Error("live blob removed")
	}
	if e.blobExists(t, gone.Hash) || e.blobExists(t, orphan) {
		t.Error("orphan kept")
	}
	if left := e.tmpEntries(t); len(left) != 0 {
		t.Errorf(".tmp holds %v", left)
	}
	e.assertLiveBlobs(t)
}

// Sweep never runs with a live set it could not read: it removes nothing.
func TestSweepWithoutLiveSetRemovesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	live := e.upload(t, ana, "live.md", []byte("live"))
	tmp := filepath.Join(e.dir, "uploads", ".tmp", "upload-1")
	if err := os.WriteFile(tmp, []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := e.svc.Sweep(ctx); err == nil {
		t.Fatal("Sweep succeeded without a live set")
	}
	if !e.blobExists(t, live.Hash) {
		t.Error("live blob removed")
	}
	if _, err := os.Lstat(tmp); err != nil {
		t.Errorf("temp file: %v", err)
	}
}

// probe records, for each step of the wrappers below, whether the one lock
// of ADR 0008 §1 is held at that moment.
type probe struct {
	held   func() bool
	events []string
}

func (p *probe) note(step string) {
	state := ":unlocked"
	if p.held() {
		state = ":locked"
	}
	p.events = append(p.events, step+state)
}

// take returns the steps recorded so far and clears them.
func (p *probe) take() []string {
	ev := p.events
	p.events = nil
	return ev
}

// probeBlobs notes every change to the upload folder before making it.
type probeBlobs struct {
	knowledge.BlobStore
	p *probe
}

func (b probeBlobs) Stage(r io.Reader, limit int64) (knowledge.Staged, error) {
	b.p.note("stage")
	return b.BlobStore.Stage(r, limit)
}

func (b probeBlobs) Publish(st knowledge.Staged) (bool, error) {
	b.p.note("publish")
	return b.BlobStore.Publish(st)
}

func (b probeBlobs) Remove(hash string) error {
	b.p.note("remove")
	return b.BlobStore.Remove(hash)
}

func (b probeBlobs) Sweep(live func(string) bool) error {
	b.p.note("sweep")
	return b.BlobStore.Sweep(live)
}

// probeTx notes when a Write starts and when it has returned.
type probeTx struct {
	inner store.Transactor
	p     *probe
}

func (x probeTx) Write(ctx context.Context, fn func(context.Context) error) error {
	x.p.note("write")
	err := x.inner.Write(ctx, fn)
	x.p.note("written")
	return err
}

// probeRepo notes the live-use reads: LiveByHash, which a removal checks
// first (and the duplicate check runs in a Write), and LiveHashes, which
// the sweep reads. A removal's check must run under the lock, with the
// removal it guards.
type probeRepo struct {
	knowledge.Repository
	p *probe
}

func (r probeRepo) LiveByHash(ctx context.Context, hash string) (knowledge.Document, bool, error) {
	r.p.note("livecheck")
	return r.Repository.LiveByHash(ctx, hash)
}

func (r probeRepo) LiveHashes(ctx context.Context) (map[string]struct{}, error) {
	r.p.note("livehashes")
	return r.Repository.LiveHashes(ctx)
}

// probeJobs notes every Stop, which runs after a commit.
type probeJobs struct {
	knowledge.Jobs
	p *probe
}

func (j probeJobs) Stop(kind string, id int64) bool {
	j.p.note("stop")
	return j.Jobs.Stop(kind, id)
}

// The lock of ADR 0008 §1 covers Publish with the recording Write, every
// removal with its live-use check, and the sweep with its live set, and
// nothing else: not Stage, not the delete's Write, not the Stop after a
// commit. In the Write, "livecheck" is the duplicate check.
func TestLockScope(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	p := &probe{}
	deps := e.deps(1000, 10000, probeBlobs{e.blobs, p}, probeTx{e.db, p})
	deps.Jobs = probeJobs{e.jobs, p}
	deps.Repo = probeRepo{e.repo, p}
	svc := knowledge.NewService(deps)
	p.held = svc.LockHeld
	check := func(what string, want ...string) {
		t.Helper()
		if got := p.take(); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}

	d, err := svc.Upload(t.Context(), ana, "a.md", strings.NewReader("x"), -1)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	check("upload", "stage:unlocked", "publish:locked", "write:locked", "livecheck:locked", "written:locked")
	if svc.LockHeld() {
		t.Error("lock held after Upload")
	}

	e.jobs.setEnqueueErr(errors.New("enqueue failed"))
	if _, err := svc.Upload(t.Context(), ana, "b.md", strings.NewReader("y"), -1); err == nil {
		t.Fatal("Upload succeeded")
	}
	e.jobs.setEnqueueErr(nil)
	check("failed upload", "stage:unlocked", "publish:locked", "write:locked", "livecheck:locked",
		"written:locked", "livecheck:locked", "remove:locked")

	e.blobs.setPublishErr(errors.New("sync failed"))
	if _, err := svc.Upload(t.Context(), ana, "e.md", strings.NewReader("v"), -1); err == nil {
		t.Fatal("Upload succeeded")
	}
	e.blobs.setPublishErr(nil)
	check("failed publish", "stage:unlocked", "publish:locked", "livecheck:locked", "remove:locked")

	// A replace whose previous job runs: Stop after the commit, then the
	// previous file's removal.
	e.markRunning(t, d.JobID)
	d, err = svc.Replace(t.Context(), ana, d.ID, "c.md", strings.NewReader("z"), -1)
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}
	check("replace", "stage:unlocked", "publish:locked", "write:locked", "livecheck:locked", "written:locked",
		"stop:unlocked", "livecheck:locked", "remove:locked")
	if svc.LockHeld() {
		t.Error("lock held after Replace")
	}

	e.jobs.setEnqueueErr(errors.New("enqueue failed"))
	if _, err := svc.Replace(t.Context(), ana, d.ID, "d.md", strings.NewReader("w"), -1); err == nil {
		t.Fatal("Replace succeeded")
	}
	e.jobs.setEnqueueErr(nil)
	check("failed replace", "stage:unlocked", "publish:locked", "write:locked", "livecheck:locked",
		"written:locked", "livecheck:locked", "remove:locked")

	e.blobs.setPublishErr(errors.New("sync failed"))
	if _, err := svc.Replace(t.Context(), ana, d.ID, "f.md", strings.NewReader("u"), -1); err == nil {
		t.Fatal("Replace succeeded")
	}
	e.blobs.setPublishErr(nil)
	check("failed replace publish", "stage:unlocked", "publish:locked", "livecheck:locked", "remove:locked")

	e.markRunning(t, d.JobID)
	if err := svc.Delete(t.Context(), ana, d.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	check("delete", "write:unlocked", "written:unlocked", "stop:unlocked", "livecheck:locked", "remove:locked")

	if err := svc.Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	check("sweep", "livehashes:locked", "sweep:locked")
	if svc.LockHeld() {
		t.Error("lock held at the end")
	}
}

func TestServiceTotals(t *testing.T) {
	t.Parallel()
	e := newEnv(t, mib, mib)
	if got, err := e.svc.Totals(t.Context()); err != nil || got != (knowledge.Totals{}) {
		t.Errorf("Totals on empty = %+v, %v; want zeros", got, err)
	}
	e.upload(t, ana, "a.md", []byte("one"))
	gone := e.upload(t, ana, "b.md", []byte("three"))
	if err := e.svc.Delete(t.Context(), ana, gone.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	want := knowledge.Totals{Count: 1, SizeBytes: 3}
	if got, err := e.svc.Totals(t.Context()); err != nil || got != want {
		t.Errorf("Totals = %+v, %v; want %+v", got, err, want)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := e.svc.Totals(ctx); !errors.Is(err, context.Canceled) || got != (knowledge.Totals{}) {
		t.Errorf("Totals with a cancelled context = %+v, %v; want zeros and context.Canceled", got, err)
	}
}

func TestListReturnsUsage(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	docs, usage, err := e.svc.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if docs == nil || len(docs) != 0 {
		t.Errorf("empty list = %#v", docs)
	}
	if usage != (knowledge.Usage{UsedBytes: 0, LimitBytes: 10000, MaxFileBytes: 1000}) {
		t.Errorf("usage = %+v", usage)
	}

	a := e.upload(t, ana, "a.md", bytes.Repeat([]byte("a"), 30))
	b := e.upload(t, ana, "b.md", bytes.Repeat([]byte("b"), 12))
	c := e.upload(t, ana, "c.md", bytes.Repeat([]byte("c"), 5))
	if err := e.svc.Delete(t.Context(), ana, c.ID); err != nil {
		t.Fatal(err)
	}

	docs, usage, err = e.svc.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(docs) != 2 || docs[0].ID != b.ID || docs[1].ID != a.ID {
		t.Errorf("docs = %+v", docs)
	}
	if usage != (knowledge.Usage{UsedBytes: 42, LimitBytes: 10000, MaxFileBytes: 1000}) {
		t.Errorf("usage = %+v", usage)
	}
}

// searchSpy is a Repository that records the Search calls it passes on.
type searchSpy struct {
	knowledge.Repository
	mu    sync.Mutex
	calls []string // match and limit of each call
}

func (s *searchSpy) Search(ctx context.Context, match string, limit int) ([]knowledge.Hit, error) {
	s.mu.Lock()
	s.calls = append(s.calls, match+" | "+strconv.Itoa(limit))
	s.mu.Unlock()
	return s.Repository.Search(ctx, match, limit)
}

func TestServiceSearchEmptyQuery(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	spy := &searchSpy{Repository: e.repo}
	deps := e.deps(1000, 10000, e.blobs, e.tx)
	deps.Repo = spy
	svc := knowledge.NewService(deps)

	// None of these gives a phrase (ADR 0010 §4): no query runs.
	for _, q := range []string{"", "   ", "\t\n", `"" -- ** ()`, "\x00"} {
		hits, err := svc.Search(t.Context(), q)
		if err != nil {
			t.Fatalf("Search(%q): %v", q, err)
		}
		if hits == nil || len(hits) != 0 {
			t.Errorf("Search(%q) = %#v, want an empty, non-nil slice", q, hits)
		}
	}
	if len(spy.calls) != 0 {
		t.Errorf("Repository.Search called %v, want no call", spy.calls)
	}

	// Input with phrases is bound as MatchExpr, with the limit MaxHits.
	hits, err := svc.Search(t.Context(), `gateway "timeout"`)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if hits == nil || len(hits) != 0 {
		t.Errorf("Search on an empty library = %#v, want an empty, non-nil slice", hits)
	}
	want := []string{`"gateway" " timeout " | 20`}
	if !slices.Equal(spy.calls, want) {
		t.Errorf("Repository.Search calls %q, want %q", spy.calls, want)
	}
}

func TestServiceDocument(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("a"))

	got, err := e.svc.Document(t.Context(), d.ID)
	if err != nil {
		t.Fatalf("Document: %v", err)
	}
	if got.ID != d.ID || got.Name != "a.md" || got.DeletedAt != nil {
		t.Errorf("Document = %+v", got)
	}

	if err := e.svc.Delete(t.Context(), bob, d.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	got, err = e.svc.Document(t.Context(), d.ID)
	if err != nil {
		t.Fatalf("Document of a deleted one: %v", err)
	}
	if got.DeletedAt == nil || !got.DeletedAt.Equal(svcNow) || got.DeletedBy != bob.Email {
		t.Errorf("deleted Document = %+v, want DeletedAt %v by %s", got, svcNow, bob.Email)
	}

	if _, err := e.svc.Document(t.Context(), d.ID+1); !errors.Is(err, knowledge.ErrNotFound) {
		t.Errorf("Document of an unknown id: err %v, want ErrNotFound", err)
	}
}

func TestServiceText(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("a"))

	// Extracting: no text yet, whatever the start.
	for _, from := range []knowledge.TextCursor{{}, {Page: 9, Offset: 9}} {
		parts, next, err := e.svc.Text(t.Context(), d.ID, from, knowledge.MaxTextPart)
		if err != nil || parts == nil || len(parts) != 0 || next != nil {
			t.Errorf("extracting, from %+v: %#v, %v, %v; want empty, nil, nil", from, parts, next, err)
		}
	}

	e.addPages(t, d) // pages "one" and "two", extracted
	parts, next, err := e.svc.Text(t.Context(), d.ID, knowledge.TextCursor{}, knowledge.MaxTextPart)
	if err != nil {
		t.Fatalf("Text: %v", err)
	}
	want := []knowledge.TextPart{{Page: 1, Offset: 0, Text: "one"}, {Page: 2, Offset: 0, Text: "two"}}
	if !reflect.DeepEqual(parts, want) || next != nil {
		t.Errorf("Text = %+v, %v; want %+v, nil", parts, next, want)
	}

	// A small budget stops inside page 1 and returns where to go on.
	parts, next, err = e.svc.Text(t.Context(), d.ID, knowledge.TextCursor{Page: 1, Offset: 1}, 4)
	if err != nil {
		t.Fatalf("Text with a budget: %v", err)
	}
	want = []knowledge.TextPart{{Page: 1, Offset: 1, Text: "ne"}, {Page: 2, Offset: 0, Text: "tw"}}
	if !reflect.DeepEqual(parts, want) || next == nil || *next != (knowledge.TextCursor{Page: 2, Offset: 2}) {
		t.Errorf("Text = %+v, %v; want %+v, {2 2}", parts, next, want)
	}

	for _, from := range []knowledge.TextCursor{{Page: 3}, {Page: 1, Offset: 4}, {Page: 0, Offset: 1}, {Page: -1}} {
		_, _, err := e.svc.Text(t.Context(), d.ID, from, knowledge.MaxTextPart)
		if !errors.Is(err, knowledge.ErrBadRequest) {
			t.Errorf("from %+v: err %v, want ErrBadRequest", from, err)
		}
	}
	if _, _, err := e.svc.Text(t.Context(), d.ID+1, knowledge.TextCursor{}, knowledge.MaxTextPart); !errors.Is(err, knowledge.ErrNotFound) {
		t.Errorf("unknown id: err %v, want ErrNotFound", err)
	}
}

// A budget over MaxTextPart is read as MaxTextPart (ADR 0010 §7).
func TestServiceTextCapsBudget(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("a"))
	text := strings.Repeat("x", knowledge.MaxTextPart+10)
	err := e.db.Write(t.Context(), func(ctx context.Context) error {
		ok, err := e.repo.MarkExtracted(ctx, d.ID, d.JobID, d.Hash,
			[]knowledge.Page{{Number: 1, Text: text}}, knowledge.StateExtracted, int64(len(text)))
		if err == nil && !ok {
			err = errors.New("not marked")
		}
		return err
	})
	if err != nil {
		t.Fatalf("MarkExtracted: %v", err)
	}
	parts, next, err := e.svc.Text(t.Context(), d.ID, knowledge.TextCursor{}, 3*knowledge.MaxTextPart)
	if err != nil {
		t.Fatalf("Text: %v", err)
	}
	if len(parts) != 1 || len(parts[0].Text) != knowledge.MaxTextPart {
		t.Errorf("got %d parts, first of %d bytes; want one of %d", len(parts), len(parts[0].Text), knowledge.MaxTextPart)
	}
	if next == nil || *next != (knowledge.TextCursor{Page: 1, Offset: knowledge.MaxTextPart}) {
		t.Errorf("next = %v, want {1 %d}", next, knowledge.MaxTextPart)
	}
}

// A deleted document holds no text, even when the pages of its hash are
// still stored, as they are for a live re-upload of the same bytes.
func TestServiceTextDeleted(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	body := []byte("a")
	d := e.upload(t, ana, "a.md", body)
	e.addPages(t, d)
	if err := e.svc.Delete(t.Context(), ana, d.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	again := e.upload(t, ana, "again.md", body)
	e.addPages(t, again)

	for _, from := range []knowledge.TextCursor{{}, {Page: 1}, {Page: 7, Offset: 7}} {
		parts, next, err := e.svc.Text(t.Context(), d.ID, from, knowledge.MaxTextPart)
		if err != nil || parts == nil || len(parts) != 0 || next != nil {
			t.Errorf("deleted, from %+v: %#v, %v, %v; want empty, nil, nil", from, parts, next, err)
		}
	}
	parts, _, err := e.svc.Text(t.Context(), again.ID, knowledge.TextCursor{}, knowledge.MaxTextPart)
	if err != nil || len(parts) != 2 {
		t.Errorf("live re-upload: %+v, %v; want its two pages", parts, err)
	}
}

// TestTextAroundStates checks that TextAround reads only a live document
// that holds text, and gives ErrNotFound for any other (ADR 0021 decision
// 10).
func TestTextAroundStates(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	from, to := knowledge.TextCursor{Page: 1, Offset: 1}, knowledge.TextCursor{Page: 2, Offset: 1}
	notFound := func(what string, id int64) {
		t.Helper()
		w, err := e.svc.TextAround(t.Context(), id, from, to, 1)
		if !errors.Is(err, knowledge.ErrNotFound) || w != (knowledge.TextWindow{}) {
			t.Errorf("%s: TextAround = %+v, %v; want ErrNotFound", what, w, err)
		}
	}
	mark := func(d knowledge.Document, fn func(ctx context.Context) (bool, error)) {
		t.Helper()
		err := e.db.Write(t.Context(), func(ctx context.Context) error {
			ok, err := fn(ctx)
			if err == nil && !ok {
				err = errors.New("not marked")
			}
			return err
		})
		if err != nil {
			t.Fatalf("mark doc %d: %v", d.ID, err)
		}
	}

	body := []byte("a")
	d := e.upload(t, ana, "a.md", body)
	notFound("unknown", d.ID+1)
	notFound("extracting", d.ID)

	e.addPages(t, d) // pages "one" and "two", extracted
	want := knowledge.TextWindow{Text: "one\ntw", Start: 1, End: 5}
	if w, err := e.svc.TextAround(t.Context(), d.ID, from, to, 1); err != nil || w != want {
		t.Errorf("extracted: TextAround = %+v, %v; want %+v", w, err, want)
	}
	_, err := e.svc.TextAround(t.Context(), d.ID, to, from, 1)
	if !errors.Is(err, knowledge.ErrBadRequest) {
		t.Errorf("from after to: err %v, want ErrBadRequest", err)
	}
	mark(d, func(ctx context.Context) (bool, error) {
		return e.repo.MarkIndexed(ctx, d.ID, d.JobID, d.Hash, 0)
	})
	if w, err := e.svc.TextAround(t.Context(), d.ID, from, to, 1); err != nil || w != want {
		t.Errorf("indexed: TextAround = %+v, %v; want %+v", w, err, want)
	}

	// The pages of a deleted document's hash are stored again for a live
	// re-upload of the same bytes, and only that one is read.
	if err := e.svc.Delete(t.Context(), ana, d.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	notFound("deleted", d.ID)
	again := e.upload(t, ana, "again.md", body)
	e.addPages(t, again)
	notFound("deleted with a live re-upload", d.ID)

	empty := e.upload(t, ana, "empty.md", []byte("b"))
	mark(empty, func(ctx context.Context) (bool, error) {
		return e.repo.MarkExtracted(ctx, empty.ID, empty.JobID, empty.Hash, nil, knowledge.StateNoText, 0)
	})
	notFound("no text", empty.ID)
	failed := e.upload(t, ana, "failed.md", []byte("c"))
	mark(failed, func(ctx context.Context) (bool, error) {
		return e.repo.MarkFailed(ctx, failed.ID, failed.JobID, failed.Hash, knowledge.ReasonFailed)
	})
	notFound("failed", failed.ID)
}
