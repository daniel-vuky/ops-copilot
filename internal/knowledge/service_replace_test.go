package knowledge_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

func (e *env) replace(t *testing.T, p auth.Principal, id int64, name string, body []byte) knowledge.Document {
	t.Helper()
	d, err := e.svc.Replace(t.Context(), p, id, name, bytes.NewReader(body), int64(len(body))+200)
	if err != nil {
		t.Fatalf("Replace %d with %s: %v", id, name, err)
	}
	return d
}

// markFailed fails d's current extraction, as the job would.
func (e *env) markFailed(t *testing.T, d knowledge.Document) {
	t.Helper()
	err := e.db.Write(t.Context(), func(ctx context.Context) error {
		ok, err := e.repo.MarkFailed(ctx, d.ID, d.JobID, d.Hash, knowledge.ReasonUnparseable)
		if err == nil && !ok {
			err = errors.New("not marked")
		}
		return err
	})
	if err != nil {
		t.Fatalf("MarkFailed: %v", err)
	}
}

// assertStale checks that job jobID, extracting hash, can no longer record
// a result on document id: the current-job guard of ADR 0008 §8.
func (e *env) assertStale(t *testing.T, id, jobID int64, hash string) {
	t.Helper()
	err := e.db.Write(t.Context(), func(ctx context.Context) error {
		ok, err := e.repo.MarkExtracted(ctx, id, jobID, hash,
			[]knowledge.Page{{Number: 1, Text: "stale"}}, knowledge.StateExtracted, 5)
		if err == nil && ok {
			err = errors.New("a stale job recorded its result")
		}
		return err
	})
	if err != nil {
		t.Fatalf("stale job %d: %v", jobID, err)
	}
}

// parked waits until a background call parks at its barrier. It fails the
// test if the call returns first, so a regression fails instead of hanging.
func parked(t *testing.T, reached <-chan struct{}, done <-chan result) {
	t.Helper()
	select {
	case <-reached:
	case r := <-done:
		t.Fatalf("returned before its barrier: doc %+v, err %v", r.doc, r.err)
	}
}

func (e *env) payload(t *testing.T, jobID int64) map[string]any {
	t.Helper()
	row, ok, err := e.sched.Get(t.Context(), knowledge.KindExtract, jobID)
	if err != nil || !ok {
		t.Fatalf("job %d: ok=%v err=%v", jobID, ok, err)
	}
	var p map[string]any
	if err := json.Unmarshal(row.Payload, &p); err != nil {
		t.Fatalf("payload: %v", err)
	}
	return p
}

func TestReplaceKeepsNumberAndUpdatesFile(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	old := e.upload(t, ana, "old.md", []byte("# old\n"))
	e.addPages(t, old)
	later := svcNow.Add(26 * time.Hour)
	deps := e.deps(1000, 10000, e.blobs, e.tx)
	deps.Clock = fixedClock{later}
	svc := knowledge.NewService(deps)
	body := []byte("%PDF-1.7 new file")

	d, err := svc.Replace(t.Context(), bob, old.ID, "New\u0007.PDF", bytes.NewReader(body), -1)
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if d.ID != old.ID {
		t.Fatalf("id = %d, want %d", d.ID, old.ID)
	}
	if d.Name != "New.PDF" || d.Type != knowledge.TypePDF || d.SizeBytes != int64(len(body)) ||
		d.Hash != sha(body) || d.State != knowledge.StateExtracting || d.TextBytes != 0 ||
		d.FailureReason != "" || d.UploadedBy != bob.Email || d.UploadedByName != bob.Name ||
		!d.UploadedAt.Equal(later) || d.JobID <= 0 || d.JobID == old.JobID {
		t.Errorf("doc = %+v", d)
	}
	stored := e.get(t, old.ID)
	if stored.Name != d.Name || stored.Type != d.Type || stored.SizeBytes != d.SizeBytes ||
		stored.Hash != d.Hash || stored.State != knowledge.StateExtracting || stored.TextBytes != 0 ||
		stored.JobID != d.JobID || stored.UploadedBy != bob.Email || stored.UploadedByName != bob.Name ||
		!stored.UploadedAt.Equal(later) || stored.DeletedAt != nil {
		t.Errorf("stored = %+v", stored)
	}
	docs, _, err := e.svc.List(t.Context())
	if err != nil || len(docs) != 1 || docs[0].ID != old.ID {
		t.Errorf("List = %+v, %v", docs, err)
	}

	// The previous file, its text and its queued job are gone.
	if e.blobExists(t, old.Hash) {
		t.Error("previous blob kept")
	}
	if n := e.pageCount(t, old.Hash); n != 0 {
		t.Errorf("previous pages left = %d", n)
	}
	if st := e.jobState(t, old.JobID); st != jobs.StateCancelled {
		t.Errorf("previous job = %s, want cancelled", st)
	}
	if s := e.jobs.stopped(); len(s) != 0 {
		t.Errorf("Stop called for %v", s)
	}
	// The new file and its extraction.
	if !e.blobExists(t, d.Hash) {
		t.Error("new blob missing")
	}
	if st := e.jobState(t, d.JobID); st != jobs.StateQueued {
		t.Errorf("new job = %s, want queued", st)
	}
	if p := e.payload(t, d.JobID); len(p) != 2 || p["document_id"] != float64(old.ID) || p["hash"] != d.Hash {
		t.Errorf("payload = %v", p)
	}
	if left := e.tmpEntries(t); len(left) != 0 {
		t.Errorf(".tmp holds %v", left)
	}
	e.assertLiveBlobs(t)
}

func TestReplaceClearsFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	old := e.upload(t, ana, "old.pdf", []byte("not a pdf"))
	e.markFailed(t, old)

	d := e.replace(t, ana, old.ID, "fixed.md", []byte("# fixed\n"))
	got := e.get(t, d.ID)
	if got.State != knowledge.StateExtracting || got.FailureReason != "" || got.JobID != d.JobID {
		t.Errorf("stored = %+v", got)
	}
	if e.blobExists(t, old.Hash) {
		t.Error("previous blob kept")
	}
	e.assertLiveBlobs(t)
}

func TestReplaceStopsRunningJob(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	old := e.upload(t, ana, "a.md", []byte("A"))
	e.markRunning(t, old.JobID)

	d := e.replace(t, ana, old.ID, "b.md", []byte("B"))
	if s := e.jobs.stopped(); len(s) != 1 || s[0] != old.JobID {
		t.Errorf("Stop calls = %v, want [%d]", s, old.JobID)
	}
	if st := e.jobState(t, old.JobID); st != jobs.StateRunning {
		t.Errorf("running job state = %s", st)
	}
	if e.blobExists(t, old.Hash) {
		t.Error("previous blob kept")
	}
	e.assertStale(t, d.ID, old.JobID, old.Hash)
	e.assertLiveBlobs(t)
}

func TestReplaceNotFoundUnread(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	if _, err := e.svc.Replace(t.Context(), ana, 42, "a.md", failReader{t}, -1); !errors.Is(err, knowledge.ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
	d := e.upload(t, ana, "a.md", []byte("x"))
	if err := e.svc.Delete(t.Context(), ana, d.ID); err != nil {
		t.Fatal(err)
	}
	// 404 wins over a bad name: the document is read first.
	for _, name := range []string{"b.md", "notes.txt"} {
		if _, err := e.svc.Replace(t.Context(), ana, d.ID, name, failReader{t}, -1); !errors.Is(err, knowledge.ErrNotFound) {
			t.Errorf("deleted, %s: %v", name, err)
		}
	}
}

func TestReplaceRefusesNamesUnread(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("x"))
	cases := []struct {
		name string
		want error
	}{
		{"notes.txt", knowledge.ErrUnsupportedType},
		{"", knowledge.ErrBadRequest},
		{"\xff.md", knowledge.ErrBadRequest},
	}
	for _, c := range cases {
		_, err := e.svc.Replace(t.Context(), ana, d.ID, c.name, failReader{t}, -1)
		if !errors.Is(err, c.want) {
			t.Errorf("Replace(%q) = %v, want %v", c.name, err, c.want)
		}
	}
	if got := e.get(t, d.ID); got.Hash != d.Hash || got.Name != "a.md" {
		t.Errorf("document changed: %+v", got)
	}
}

// The quota subtracts the replaced file (ADR 0008 §6): in the pre-check,
// in the Stage bound and in the Write.
func TestReplaceQuotaSubtractsReplacedSize(t *testing.T) {
	t.Parallel()

	// Library 1000: a 600-byte document to replace and a 300-byte other.
	setup := func(t *testing.T) (*env, knowledge.Document) {
		t.Helper()
		e := newEnv(t, 1000, 1000)
		d := e.upload(t, ana, "six.md", bytes.Repeat([]byte("6"), 600))
		e.upload(t, ana, "three.md", bytes.Repeat([]byte("3"), 300))
		return e, d
	}

	t.Run("fills the library exactly", func(t *testing.T) {
		t.Parallel()
		e, d := setup(t)
		body := bytes.Repeat([]byte("7"), 700)
		if _, err := e.svc.Replace(t.Context(), ana, d.ID, "seven.md", bytes.NewReader(body), -1); err != nil {
			t.Fatalf("Replace: %v", err)
		}
		_, usage, err := e.svc.List(t.Context())
		if err != nil || usage.UsedBytes != 1000 {
			t.Errorf("usage = %+v, %v", usage, err)
		}
		e.assertLiveBlobs(t)
	})
	t.Run("one byte over in the Stage bound", func(t *testing.T) {
		t.Parallel()
		e, d := setup(t)
		body := bytes.Repeat([]byte("7"), 701)
		_, err := e.svc.Replace(t.Context(), ana, d.ID, "seven.md", bytes.NewReader(body), -1)
		if !errors.Is(err, knowledge.ErrQuotaExceeded) {
			t.Fatalf("err = %v, want ErrQuotaExceeded", err)
		}
		if got := e.get(t, d.ID); got.Hash != d.Hash {
			t.Error("document changed")
		}
		if left := e.tmpEntries(t); len(left) != 0 {
			t.Errorf(".tmp holds %v", left)
		}
		e.assertLiveBlobs(t)
	})
	t.Run("pre-check at the bound is read", func(t *testing.T) {
		t.Parallel()
		e, d := setup(t)
		if _, err := e.svc.Replace(t.Context(), ana, d.ID, "x.md", strings.NewReader("x"), 700+mib); err != nil {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("pre-check over the bound is refused unread", func(t *testing.T) {
		t.Parallel()
		e, d := setup(t)
		_, err := e.svc.Replace(t.Context(), ana, d.ID, "x.md", failReader{t}, 700+mib+1)
		if !errors.Is(err, knowledge.ErrQuotaExceeded) {
			t.Errorf("err = %v, want ErrQuotaExceeded", err)
		}
	})
	t.Run("too large is checked first", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, 100, 100)
		d := e.upload(t, ana, "full.md", bytes.Repeat([]byte("f"), 100))
		_, err := e.svc.Replace(t.Context(), ana, d.ID, "x.md", failReader{t}, 100+mib+1)
		if !errors.Is(err, knowledge.ErrTooLarge) {
			t.Errorf("err = %v, want ErrTooLarge", err)
		}
	})
	t.Run("a full library can still replace", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, 100, 100)
		d := e.upload(t, ana, "full.md", bytes.Repeat([]byte("f"), 100))
		if _, err := e.svc.Replace(t.Context(), ana, d.ID, "x.md", bytes.NewReader(bytes.Repeat([]byte("g"), 100)), -1); err != nil {
			t.Errorf("err = %v", err)
		}
	})
}

// Replace stages; an upload then takes the room the replace counted on; the
// replace's Write checks the quota again and removes the file it created.
func TestInterleaveReplaceQuotaRecheckedInWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 1000)
	d := e.upload(t, ana, "six.md", bytes.Repeat([]byte("6"), 600))
	body := bytes.Repeat([]byte("9"), 900)

	reached, release := pause(&e.blobs.afterStage)
	defer release()
	done := make(chan result, 1)
	go func() {
		doc, err := e.svc.Replace(context.Background(), ana, d.ID, "nine.md", bytes.NewReader(body), -1)
		done <- result{doc, err}
	}()
	parked(t, reached, done)
	e.upload(t, bob, "three.md", bytes.Repeat([]byte("3"), 300))
	release()
	r := <-done
	if !errors.Is(r.err, knowledge.ErrQuotaExceeded) {
		t.Fatalf("err = %v, want ErrQuotaExceeded", r.err)
	}
	if e.blobExists(t, sha(body)) {
		t.Error("refused replacement's blob kept")
	}
	if got := e.get(t, d.ID); got.Hash != d.Hash || got.JobID != d.JobID {
		t.Errorf("document changed: %+v", got)
	}
	if st := e.jobState(t, d.JobID); st != jobs.StateQueued {
		t.Errorf("job = %s, want queued", st)
	}
	e.assertLiveBlobs(t)
}

func TestReplaceDuplicate(t *testing.T) {
	t.Parallel()

	t.Run("another live document", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, 1000, 10000)
		a := e.upload(t, ana, "a.md", []byte("A"))
		b := e.upload(t, ana, "b.md", []byte("B"))
		_, err := e.svc.Replace(t.Context(), bob, a.ID, "copy.md", bytes.NewReader([]byte("B")), -1)
		var dup *knowledge.DuplicateError
		if !errors.As(err, &dup) || dup.DocID != b.ID {
			t.Fatalf("err = %v, want DuplicateError{%d}", err, b.ID)
		}
		if got := e.get(t, a.ID); got.Hash != a.Hash {
			t.Error("document changed")
		}
		if !e.blobExists(t, a.Hash) || !e.blobExists(t, b.Hash) {
			t.Error("a live blob was removed")
		}
		if left := e.tmpEntries(t); len(left) != 0 {
			t.Errorf(".tmp holds %v", left)
		}
		e.assertLiveBlobs(t)
	})

	// The document's own file, while not failed: 409 naming itself.
	for _, st := range []knowledge.State{knowledge.StateExtracting, knowledge.StateExtracted} {
		t.Run("own file "+string(st), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, 1000, 10000)
			body := []byte("A")
			a := e.upload(t, ana, "a.md", body)
			if st == knowledge.StateExtracted {
				e.addPages(t, a)
			}
			_, err := e.svc.Replace(t.Context(), ana, a.ID, "again.md", bytes.NewReader(body), -1)
			var dup *knowledge.DuplicateError
			if !errors.As(err, &dup) || dup.DocID != a.ID {
				t.Fatalf("err = %v, want DuplicateError{%d}", err, a.ID)
			}
			if want := "already in the library as doc " + strconv.FormatInt(a.ID, 10); !strings.Contains(err.Error(), want) {
				t.Errorf("message %q lacks %q", err.Error(), want)
			}
			got := e.get(t, a.ID)
			if got.State != st || got.JobID != a.JobID || got.Name != "a.md" {
				t.Errorf("document changed: %+v", got)
			}
			if !e.blobExists(t, a.Hash) {
				t.Error("blob removed")
			}
			if st == knowledge.StateExtracted && e.pageCount(t, a.Hash) != 2 {
				t.Error("pages removed")
			}
			e.assertLiveBlobs(t)
		})
	}

	t.Run("deleted documents do not count", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, 1000, 10000)
		a := e.upload(t, ana, "a.md", []byte("A"))
		gone := e.upload(t, ana, "b.md", []byte("B"))
		if err := e.svc.Delete(t.Context(), ana, gone.ID); err != nil {
			t.Fatal(err)
		}
		d := e.replace(t, ana, a.ID, "b-again.md", []byte("B"))
		if d.Hash != gone.Hash || !e.blobExists(t, d.Hash) {
			t.Errorf("doc = %+v", d)
		}
		e.assertLiveBlobs(t)
	})
}

// A failed document replaced by its own file queues its extraction again
// (ADR 0008 §2).
func TestReplaceFailedWithSameFileRequeues(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	body := []byte("%PDF broken")
	old := e.upload(t, ana, "old.pdf", body)
	e.markFailed(t, old)

	d, err := e.svc.Replace(t.Context(), bob, old.ID, "retry.pdf", bytes.NewReader(body), -1)
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if d.ID != old.ID || d.Hash != old.Hash || d.Name != "retry.pdf" || d.JobID == old.JobID {
		t.Errorf("doc = %+v", d)
	}
	got := e.get(t, old.ID)
	if got.State != knowledge.StateExtracting || got.FailureReason != "" || got.JobID != d.JobID ||
		got.UploadedBy != bob.Email {
		t.Errorf("stored = %+v", got)
	}
	if st := e.jobState(t, d.JobID); st != jobs.StateQueued {
		t.Errorf("new job = %s, want queued", st)
	}
	if !e.blobExists(t, old.Hash) {
		t.Error("blob removed")
	}
	if left := e.tmpEntries(t); len(left) != 0 {
		t.Errorf(".tmp holds %v", left)
	}
	e.assertStale(t, old.ID, old.JobID, old.Hash)
	e.assertLiveBlobs(t)
}

// Any Cancel error other than ErrNotCancellable rolls the replace back,
// and the file it created goes.
func TestReplaceCancelErrorRollsBack(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	old := e.upload(t, ana, "a.md", []byte("A"))
	e.addPages(t, old)
	boom := errors.New("hook failed")
	e.jobs.setCancelErr(boom)
	body := []byte("B")

	if _, err := e.svc.Replace(t.Context(), ana, old.ID, "b.md", bytes.NewReader(body), -1); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	got := e.get(t, old.ID)
	if got.Hash != old.Hash || got.State != knowledge.StateExtracted || got.JobID != old.JobID || got.Name != "a.md" {
		t.Errorf("document changed: %+v", got)
	}
	if e.pageCount(t, old.Hash) != 2 || !e.blobExists(t, old.Hash) {
		t.Error("previous pages or blob removed")
	}
	if e.blobExists(t, sha(body)) {
		t.Error("new blob kept")
	}
	if len(e.jobs.stopped()) != 0 {
		t.Error("Stop called")
	}
	e.assertLiveBlobs(t)
}

func TestReplaceEnqueueErrorRollsBack(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	old := e.upload(t, ana, "a.md", []byte("A"))
	boom := errors.New("enqueue failed")
	e.jobs.setEnqueueErr(boom)
	body := []byte("B")

	if _, err := e.svc.Replace(t.Context(), ana, old.ID, "b.md", bytes.NewReader(body), -1); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if got := e.get(t, old.ID); got.Hash != old.Hash || got.JobID != old.JobID {
		t.Errorf("document changed: %+v", got)
	}
	if st := e.jobState(t, old.JobID); st != jobs.StateQueued {
		t.Errorf("previous job = %s, want queued", st)
	}
	if e.blobExists(t, sha(body)) {
		t.Error("new blob kept")
	}
	if !e.blobExists(t, old.Hash) {
		t.Error("previous blob removed")
	}
	if left := e.tmpEntries(t); len(left) != 0 {
		t.Errorf(".tmp holds %v", left)
	}
}

// Publish created the final name but reports an error: the replace removes
// the name it created and leaves the document as it was.
func TestReplacePublishErrorRemovesCreatedName(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	old := e.upload(t, ana, "a.md", []byte("A"))
	boom := errors.New("sync failed")
	e.blobs.setPublishErr(boom)
	body := []byte("published, then failed")

	if _, err := e.svc.Replace(t.Context(), ana, old.ID, "b.md", bytes.NewReader(body), -1); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if e.blobExists(t, sha(body)) {
		t.Error("final name created by the failed Publish is still there")
	}
	got := e.get(t, old.ID)
	if got.Hash != old.Hash || got.JobID != old.JobID || got.Name != "a.md" || got.State != knowledge.StateExtracting {
		t.Errorf("document changed: %+v", got)
	}
	if st := e.jobState(t, old.JobID); st != jobs.StateQueued {
		t.Errorf("previous job = %s, want queued", st)
	}
	if !e.blobExists(t, old.Hash) {
		t.Error("previous blob removed")
	}
	if left := e.tmpEntries(t); len(left) != 0 {
		t.Errorf(".tmp holds %v", left)
	}
	e.assertLiveBlobs(t)
}

// The request ends inside the Write, which then fails: the removal of the
// created final name does not depend on the request's context.
func TestReplaceWriteFailureRemovesBlobOnCancelledContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	old := e.upload(t, ana, "a.md", []byte("A"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	boom := errors.New("enqueue failed")
	e.jobs.beforeEnqueueErr.set(cancel)
	e.jobs.setEnqueueErr(boom)
	body := []byte("cancelled mid-write")

	if _, err := e.svc.Replace(ctx, ana, old.ID, "b.md", bytes.NewReader(body), -1); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if ctx.Err() == nil {
		t.Fatal("context not cancelled by the wrapper")
	}
	if e.blobExists(t, sha(body)) {
		t.Error("blob kept after the request context ended")
	}
	if got := e.get(t, old.ID); got.Hash != old.Hash || got.JobID != old.JobID {
		t.Errorf("document changed: %+v", got)
	}
	e.assertLiveBlobs(t)
}

// The request ends inside the Write: the post-commit Stop and the removal
// of the previous file do not depend on its context.
func TestReplaceAfterCommitIgnoresCancelledContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	old := e.upload(t, ana, "a.md", []byte("A"))
	e.markRunning(t, old.JobID)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.tx.afterWrite.set(cancel)

	if _, err := e.svc.Replace(ctx, ana, old.ID, "b.md", strings.NewReader("B"), -1); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("context not cancelled by the gate")
	}
	if e.blobExists(t, old.Hash) {
		t.Error("previous blob kept after the request context ended")
	}
	if s := e.jobs.stopped(); len(s) != 1 || s[0] != old.JobID {
		t.Errorf("Stop calls = %v", s)
	}
	e.assertLiveBlobs(t)
}

// The previous job is cancelled after the row holds the new file and no
// current job, so the cancel hook finds nothing to fail: a hook that tried
// to fail the previous job's document would change nothing.
func TestReplaceCancelHookDoesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	old := e.upload(t, ana, "a.md", []byte("A"))
	body := []byte("B")
	var calls []jobs.Reason
	e.hook.set(func(ctx context.Context, job jobs.Job, reason jobs.Reason, _ string) error {
		calls = append(calls, reason)
		if job.ID != old.JobID {
			t.Errorf("hook for job %d, want %d", job.ID, old.JobID)
		}
		var p struct {
			DocumentID int64  `json:"document_id"`
			Hash       string `json:"hash"`
		}
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return err
		}
		cur, err := e.repo.Get(ctx, p.DocumentID)
		if err != nil {
			return err
		}
		if cur.Hash != sha(body) || cur.JobID != 0 || cur.State != knowledge.StateExtracting {
			t.Errorf("row seen by the hook = %+v", cur)
		}
		ok, err := e.repo.MarkFailed(ctx, p.DocumentID, job.ID, p.Hash, knowledge.ReasonFailed)
		if err != nil {
			return err
		}
		if ok {
			t.Error("the cancel hook failed the replaced document")
		}
		return nil
	})

	d, err := e.svc.Replace(t.Context(), ana, old.ID, "b.md", bytes.NewReader(body), -1)
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if !slices.Equal(calls, []jobs.Reason{jobs.ReasonCancelled}) {
		t.Errorf("hook calls = %v", calls)
	}
	got := e.get(t, d.ID)
	if got.State != knowledge.StateExtracting || got.FailureReason != "" || got.JobID != d.JobID {
		t.Errorf("stored = %+v", got)
	}
}

// A→B→A while the first job runs. The replace by B commits and parks
// before removing A; the replace back to A commits meanwhile (Publish finds
// A present). The first replace's removal must then keep A, and the first
// job, whose payload holds A again, stays stale.
func TestInterleaveReplaceABAWhileFirstJobRuns(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	bodyA, bodyB := []byte("file A"), []byte("file B")
	d := e.upload(t, ana, "a.md", bodyA)
	firstJob := d.JobID
	e.markRunning(t, firstJob)

	reached, release := pause(&e.jobs.afterStop)
	defer release()
	done := make(chan result, 1)
	go func() {
		doc, err := e.svc.Replace(context.Background(), ana, d.ID, "b.md", bytes.NewReader(bodyB), -1)
		done <- result{doc, err}
	}()
	parked(t, reached, done)
	e.assertLiveBlobs(t)
	if got := e.get(t, d.ID); got.Hash != sha(bodyB) {
		t.Fatalf("hash = %s, want B", got.Hash)
	}

	back := e.replace(t, bob, d.ID, "a-again.md", bodyA)
	if back.ID != d.ID || back.Hash != d.Hash {
		t.Fatalf("doc = %+v", back)
	}
	e.assertLiveBlobs(t)
	if e.blobExists(t, sha(bodyB)) {
		t.Error("B kept after the replace back to A")
	}

	release()
	r := <-done
	if r.err != nil {
		t.Fatalf("Replace by B: %v", r.err)
	}
	e.assertLiveBlobs(t)
	if !e.blobExists(t, d.Hash) {
		t.Fatal("A removed while the document uses it")
	}
	if s := e.jobs.stopped(); len(s) != 1 || s[0] != firstJob {
		t.Errorf("Stop calls = %v, want [%d]", s, firstJob)
	}
	if st := e.jobState(t, r.doc.JobID); st != jobs.StateCancelled {
		t.Errorf("B's job = %s, want cancelled", st)
	}
	if got := e.get(t, d.ID); got.JobID != back.JobID || got.Hash != d.Hash {
		t.Errorf("stored = %+v", got)
	}
	e.assertStale(t, d.ID, firstJob, d.Hash)
	e.assertStale(t, d.ID, r.doc.JobID, sha(bodyB))
}

// A replace commits and parks before removing its previous file; another
// member uploads that file as a new document meanwhile. The removal keeps
// the file, which the new live document uses.
func TestInterleaveReplaceKeepsPreviousFileInUse(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	bodyA := []byte("file A")
	d := e.upload(t, ana, "a.md", bodyA)
	e.markRunning(t, d.JobID)

	reached, release := pause(&e.jobs.afterStop)
	defer release()
	done := make(chan result, 1)
	go func() {
		doc, err := e.svc.Replace(context.Background(), ana, d.ID, "b.md", strings.NewReader("file B"), -1)
		done <- result{doc, err}
	}()
	parked(t, reached, done)
	e.assertLiveBlobs(t)

	other := e.upload(t, bob, "a-copy.md", bodyA)
	if other.ID == d.ID {
		t.Fatal("number reused")
	}
	e.assertLiveBlobs(t)
	release()
	if r := <-done; r.err != nil {
		t.Fatalf("Replace: %v", r.err)
	}
	e.assertLiveBlobs(t)
	if !e.blobExists(t, sha(bodyA)) {
		t.Error("previous file removed while a live document uses it")
	}
}

// A replace stages, then the document is deleted: the replace's Write finds
// it gone, answers 404 and removes the file it created.
func TestInterleaveReplaceThenDelete(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1000, 10000)
	d := e.upload(t, ana, "a.md", []byte("A"))
	body := []byte("B")

	reached, release := pause(&e.blobs.afterStage)
	defer release()
	done := make(chan result, 1)
	go func() {
		doc, err := e.svc.Replace(context.Background(), ana, d.ID, "b.md", bytes.NewReader(body), -1)
		done <- result{doc, err}
	}()
	parked(t, reached, done)
	if err := e.svc.Delete(t.Context(), bob, d.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	release()
	r := <-done
	if !errors.Is(r.err, knowledge.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", r.err)
	}
	if e.blobExists(t, sha(body)) || e.blobExists(t, d.Hash) {
		t.Error("blob kept")
	}
	if got := e.get(t, d.ID); got.DeletedAt == nil || got.Hash != d.Hash {
		t.Errorf("stored = %+v", got)
	}
	e.assertLiveBlobs(t)
}

// A retry of a failed document (its own file) runs at the same time as a
// replacement by another file. The failed-same-hash exception is decided in
// the Write only, against the row as it is then.
func TestInterleaveFailedRetryAndReplace(t *testing.T) {
	t.Parallel()
	bodyA, bodyB := []byte("%PDF broken A"), []byte("# file B\n")

	setup := func(t *testing.T) (*env, knowledge.Document) {
		t.Helper()
		e := newEnv(t, 1000, 10000)
		d := e.upload(t, ana, "a.pdf", bodyA)
		e.markFailed(t, d)
		return e, d
	}
	// start runs a replace in the background, parked after Stage.
	start := func(t *testing.T, e *env, id int64, p auth.Principal, name string, body []byte) (<-chan result, func()) {
		t.Helper()
		reached, release := pause(&e.blobs.afterStage)
		done := make(chan result, 1)
		go func() {
			doc, err := e.svc.Replace(context.Background(), p, id, name, bytes.NewReader(body), -1)
			done <- result{doc, err}
		}()
		parked(t, reached, done)
		return done, release
	}

	t.Run("B commits before the retry", func(t *testing.T) {
		t.Parallel()
		e, d := setup(t)
		done, release := start(t, e, d.ID, ana, "retry.pdf", bodyA)
		defer release()

		e.replace(t, bob, d.ID, "b.md", bodyB)
		e.assertLiveBlobs(t)
		if e.blobExists(t, d.Hash) {
			t.Fatal("A kept after the replace by B")
		}
		release()
		r := <-done
		// The row now holds B, extracting: the retry is a plain
		// replacement of B by A, and creates A again.
		if r.err != nil {
			t.Fatalf("retry: %v", r.err)
		}
		e.assertLiveBlobs(t)
		got := e.get(t, d.ID)
		if got.Hash != d.Hash || got.JobID != r.doc.JobID || got.State != knowledge.StateExtracting {
			t.Errorf("stored = %+v", got)
		}
		if !e.blobExists(t, d.Hash) || e.blobExists(t, sha(bodyB)) {
			t.Error("wrong blobs left")
		}
	})

	t.Run("retry commits before B", func(t *testing.T) {
		t.Parallel()
		e, d := setup(t)
		done, release := start(t, e, d.ID, bob, "b.md", bodyB)
		defer release()

		retry := e.replace(t, ana, d.ID, "retry.pdf", bodyA)
		e.assertLiveBlobs(t)
		release()
		r := <-done
		if r.err != nil {
			t.Fatalf("replace by B: %v", r.err)
		}
		e.assertLiveBlobs(t)
		got := e.get(t, d.ID)
		if got.Hash != sha(bodyB) || got.JobID != r.doc.JobID {
			t.Errorf("stored = %+v", got)
		}
		if st := e.jobState(t, retry.JobID); st != jobs.StateCancelled {
			t.Errorf("retry's job = %s, want cancelled", st)
		}
		if e.blobExists(t, d.Hash) || !e.blobExists(t, sha(bodyB)) {
			t.Error("wrong blobs left")
		}
	})

	t.Run("two retries", func(t *testing.T) {
		t.Parallel()
		e, d := setup(t)
		done, release := start(t, e, d.ID, bob, "retry-2.pdf", bodyA)
		defer release()

		first := e.replace(t, ana, d.ID, "retry-1.pdf", bodyA)
		release()
		r := <-done
		// The document is no longer failed when the second retry writes.
		var dup *knowledge.DuplicateError
		if !errors.As(r.err, &dup) || dup.DocID != d.ID {
			t.Fatalf("err = %v, want DuplicateError{%d}", r.err, d.ID)
		}
		e.assertLiveBlobs(t)
		got := e.get(t, d.ID)
		if got.JobID != first.JobID || got.Name != "retry-1.pdf" {
			t.Errorf("stored = %+v", got)
		}
		if !e.blobExists(t, d.Hash) {
			t.Error("blob removed")
		}
		if left := e.tmpEntries(t); len(left) != 0 {
			t.Errorf(".tmp holds %v", left)
		}
	})
}
