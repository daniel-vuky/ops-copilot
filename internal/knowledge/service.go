package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// KindExtract is the job kind that extracts a document's text (ADR 0008
// §8).
const KindExtract = "doc.extract"

// BodySlack is what a request may carry beyond the file itself, for the
// multipart framing: the HTTP adapter bounds the request body at the file
// limit plus 1 MiB, and the pre-check allows the same slack on the declared
// length.
const BodySlack = 1 << 20

// extractPayload is the payload of a KindExtract job (ADR 0008 §8).
type extractPayload struct {
	DocumentID int64  `json:"document_id"`
	Hash       string `json:"hash"`
}

// ServiceDeps are what a Service is built from.
type ServiceDeps struct {
	Repo      Repository
	Blobs     BlobStore
	Extractor Extractor
	Jobs      Jobs
	// Tx runs the write transactions the Repository and Jobs write in.
	Tx store.Transactor
	// Clock gives upload and delete times; nil means clock.System.
	Clock clock.Clock
	// MaxFileBytes is DOCUMENT_MAX_FILE_MB and MaxTotalBytes
	// DOCUMENT_MAX_TOTAL_MB, both in bytes and positive.
	MaxFileBytes  int64
	MaxTotalBytes int64
	// Logger receives the failures of post-commit steps; nil means
	// slog.Default().
	Logger *slog.Logger
}

// Service is the document library: upload, replace, list and delete, and
// the start sweep of the upload folder (ADR 0008).
//
// It holds the one lock of ADR 0008 §1. Every Publish and Remove of a
// final name runs under it, and an upload or a replacement keeps it from
// Publish until its Write has returned, so a removal's live-use check never
// races an upload of the same bytes. The lock order is always this lock,
// then the writer connection; nothing that holds the writer takes this
// lock.
type Service struct {
	repo     Repository
	blobs    BlobStore
	ext      Extractor
	jobs     Jobs
	tx       store.Transactor
	clock    clock.Clock
	maxFile  int64
	maxTotal int64
	log      *slog.Logger

	// mu is the one lock of ADR 0008 §1.
	mu sync.Mutex
}

// NewService returns a Service on d.
func NewService(d ServiceDeps) *Service {
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{
		repo:     d.Repo,
		blobs:    d.Blobs,
		ext:      d.Extractor,
		jobs:     d.Jobs,
		tx:       d.Tx,
		clock:    d.Clock,
		maxFile:  d.MaxFileBytes,
		maxTotal: d.MaxTotalBytes,
		log:      d.Logger,
	}
}

// MaxFileBytes returns DOCUMENT_MAX_FILE_MB in bytes.
func (s *Service) MaxFileBytes() int64 {
	return s.maxFile
}

// MaxBodyBytes returns the bound of an upload or a replacement request:
// the file limit plus BodySlack. It is the largest /api body bound, so the
// /api body policy's drain limit follows it (ADR 0009 §3).
func (s *Service) MaxBodyBytes() int64 {
	return s.maxFile + BodySlack
}

// MaxTotalBytes returns DOCUMENT_MAX_TOTAL_MB in bytes.
func (s *Service) MaxTotalBytes() int64 {
	return s.maxTotal
}

// Upload adds the file read from body as a new document of p, named by the
// client's rawName, and queues its extraction (ADR 0008 §1, §3 and §6).
// contentLength is the request's declared length, or -1 when unknown.
//
// It returns ErrUnsupportedType or ErrBadRequest for the name, ErrTooLarge
// and ErrQuotaExceeded for the size, both before reading body when the
// declared length or the library already decides it, and *DuplicateError
// when a live document holds the same bytes.
func (s *Service) Upload(ctx context.Context, p auth.Principal, rawName string, body io.Reader,
	contentLength int64,
) (Document, error) {
	typ, err := TypeFromName(rawName)
	if err != nil {
		return Document{}, err
	}
	name, err := CleanName(rawName)
	if err != nil {
		return Document{}, err
	}

	quotaLeft, err := s.preCheck(ctx, "upload", contentLength, 0)
	if err != nil {
		return Document{}, err
	}
	staged, err := s.stage("upload", body, quotaLeft)
	if err != nil {
		return Document{}, err
	}
	defer s.blobs.Discard(staged)

	d := Document{
		Name:           name,
		Type:           typ,
		SizeBytes:      staged.Size,
		Hash:           staged.Hash,
		State:          StateExtracting,
		UploadedAt:     s.clock.Now(),
		UploadedBy:     p.Email,
		UploadedByName: auth.DisplayName(p.Name, p.Email),
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	created, err := s.blobs.Publish(staged)
	if err != nil {
		if created {
			s.removeUnused(context.WithoutCancel(ctx), staged.Hash)
		}
		return Document{}, fmt.Errorf("knowledge: upload: %w", err)
	}

	err = s.tx.Write(ctx, func(ctx context.Context) error {
		live, ok, err := s.repo.LiveByHash(ctx, d.Hash)
		if err != nil {
			return err
		}
		if ok {
			return &DuplicateError{DocID: live.ID, Failed: live.State == StateFailed}
		}
		used, err := s.repo.LiveBytes(ctx)
		if err != nil {
			return err
		}
		if used+d.SizeBytes > s.maxTotal {
			return ErrQuotaExceeded
		}
		if d.ID, err = s.repo.Insert(ctx, d); err != nil {
			return err
		}
		d.JobID, err = s.queueExtract(ctx, d)
		return err
	})
	if err != nil {
		if created {
			s.removeUnused(context.WithoutCancel(ctx), d.Hash)
		}
		var dup *DuplicateError
		if errors.As(err, &dup) || errors.Is(err, ErrQuotaExceeded) {
			return Document{}, err
		}
		return Document{}, fmt.Errorf("knowledge: upload: %w", err)
	}
	return d, nil
}

// preCheck refuses, before the body is read, a file that its declared
// length or the library's size already decides (ADR 0008 §6), and returns
// the room left for it. contentLength is -1 when unknown. replaced is the
// size of the file a replacement subtracts, 0 for an upload. op names the
// operation in a wrapped error.
func (s *Service) preCheck(ctx context.Context, op string, contentLength, replaced int64) (int64, error) {
	// The file limit is checked first, so a file over it is too_large
	// even when the library is full.
	if contentLength > s.MaxBodyBytes() {
		return 0, ErrTooLarge
	}
	used, err := s.repo.LiveBytes(ctx)
	if err != nil {
		return 0, fmt.Errorf("knowledge: %s: %w", op, err)
	}
	quotaLeft := s.maxTotal - used + replaced
	if quotaLeft <= 0 || contentLength >= 0 && contentLength-BodySlack > quotaLeft {
		return 0, ErrQuotaExceeded
	}
	return quotaLeft, nil
}

// stage streams body into the upload folder's temporary directory, bounded
// by the smaller of the file limit and quotaLeft. When the bound is hit the
// smaller limit names the code, and a tie is too_large. The caller defers
// Discard of the result.
func (s *Service) stage(op string, body io.Reader, quotaLeft int64) (Staged, error) {
	staged, err := s.blobs.Stage(body, min(s.maxFile, quotaLeft))
	if errors.Is(err, ErrTooLarge) {
		if s.maxFile <= quotaLeft {
			return Staged{}, ErrTooLarge
		}
		return Staged{}, ErrQuotaExceeded
	}
	if err != nil {
		return Staged{}, fmt.Errorf("knowledge: %s: %w", op, err)
	}
	return staged, nil
}

// queueExtract queues the extraction of d and records it as d's current
// job, inside the caller's Write.
func (s *Service) queueExtract(ctx context.Context, d Document) (int64, error) {
	payload, err := json.Marshal(extractPayload{DocumentID: d.ID, Hash: d.Hash})
	if err != nil {
		return 0, err
	}
	jobID, err := s.jobs.Enqueue(ctx, KindExtract, payload)
	if err != nil {
		return 0, err
	}
	if err := s.repo.SetJob(ctx, d.ID, jobID); err != nil {
		return 0, err
	}
	return jobID, nil
}

// Replace replaces the file of document id with the file read from body,
// for p, and queues its extraction again; the document keeps its number
// (ADR 0008 §2). rawName and contentLength are as for Upload.
//
// The document is read before the name and the body: Replace returns
// ErrNotFound for an unknown or deleted document. The size checks subtract
// the replaced file. A file that a live document already holds is refused
// with *DuplicateError, even when that document is id itself, unless id is
// failed and the file is its own, which retries its extraction.
//
// In one Write it deletes the previous file's pages, records the new file,
// cancels the previous job if queued and queues the new one. After the
// commit it stops the previous job if it was running and removes the
// previous file unless a live document uses it.
func (s *Service) Replace(ctx context.Context, p auth.Principal, id int64, rawName string, body io.Reader,
	contentLength int64,
) (Document, error) {
	cur, err := s.repo.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return Document{}, ErrNotFound
	}
	if err != nil {
		return Document{}, fmt.Errorf("knowledge: replace doc %d: %w", id, err)
	}
	if cur.DeletedAt != nil {
		return Document{}, ErrNotFound
	}
	typ, err := TypeFromName(rawName)
	if err != nil {
		return Document{}, err
	}
	name, err := CleanName(rawName)
	if err != nil {
		return Document{}, err
	}

	// The Write checks the quota again against the row as it is then.
	op := "replace doc " + strconv.FormatInt(id, 10)
	quotaLeft, err := s.preCheck(ctx, op, contentLength, cur.SizeBytes)
	if err != nil {
		return Document{}, err
	}
	staged, err := s.stage(op, body, quotaLeft)
	if err != nil {
		return Document{}, err
	}
	defer s.blobs.Discard(staged)

	d := Document{
		ID:             id,
		Name:           name,
		Type:           typ,
		SizeBytes:      staged.Size,
		Hash:           staged.Hash,
		State:          StateExtracting,
		UploadedAt:     s.clock.Now(),
		UploadedBy:     p.Email,
		UploadedByName: auth.DisplayName(p.Name, p.Email),
	}
	prevHash, stopJob, err := s.recordReplace(ctx, staged, &d)
	if err != nil {
		var dup *DuplicateError
		if errors.As(err, &dup) || errors.Is(err, ErrQuotaExceeded) || errors.Is(err, ErrNotFound) {
			return Document{}, err
		}
		return Document{}, fmt.Errorf("knowledge: %s: %w", op, err)
	}

	// The replacement is committed: what follows must not depend on the
	// request, and its failures are logged and left to the start sweep.
	bg := context.WithoutCancel(ctx)
	if stopJob > 0 {
		s.jobs.Stop(KindExtract, stopJob)
	}
	if prevHash != d.Hash {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.removeUnused(bg, prevHash)
	}
	return d, nil
}

// recordReplace publishes staged and records it as the new file of d.ID,
// all under the one lock, as Upload does. It sets d.JobID, and returns the
// previous file's hash and the previous job to stop after the commit (0
// for none). When it fails, it has removed a final name it created.
func (s *Service) recordReplace(ctx context.Context, staged Staged, d *Document) (string, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	created, err := s.blobs.Publish(staged)
	if err != nil {
		if created {
			s.removeUnused(context.WithoutCancel(ctx), staged.Hash)
		}
		return "", 0, err
	}

	var (
		prevHash string
		stopJob  int64
	)
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		stopJob = 0
		prev, err := s.repo.Get(ctx, d.ID)
		if err != nil {
			return err
		}
		if prev.DeletedAt != nil {
			return ErrNotFound
		}
		// The failed-same-hash exception is decided here only, against
		// the row as it is now.
		live, ok, err := s.repo.LiveByHash(ctx, d.Hash)
		if err != nil {
			return err
		}
		if ok && (live.ID != d.ID || prev.State != StateFailed) {
			return &DuplicateError{DocID: live.ID, Failed: live.State == StateFailed}
		}
		used, err := s.repo.LiveBytes(ctx)
		if err != nil {
			return err
		}
		if used-prev.SizeBytes+d.SizeBytes > s.maxTotal {
			return ErrQuotaExceeded
		}
		if err := s.repo.DeletePages(ctx, prev.Hash); err != nil {
			return err
		}
		// The row holds the new file and no current job before the
		// previous job is cancelled, so the cancel hook finds nothing to
		// do.
		if err := s.repo.UpdateFile(ctx, *d); err != nil {
			return err
		}
		if prev.JobID > 0 {
			err := s.jobs.Cancel(ctx, KindExtract, prev.JobID)
			switch {
			case errors.Is(err, jobs.ErrNotCancellable):
				stopJob = prev.JobID
			case err != nil:
				return err
			}
		}
		d.JobID, err = s.queueExtract(ctx, *d)
		if err != nil {
			return err
		}
		prevHash = prev.Hash
		return nil
	})
	if err != nil {
		if created {
			s.removeUnused(context.WithoutCancel(ctx), d.Hash)
		}
		return "", 0, err
	}
	return prevHash, stopJob, nil
}

// Delete deletes document id for p (ADR 0008 §7). In one Write it marks
// the row deleted, cancels its extraction job if queued and deletes the
// pages of its hash. After the commit it stops the job if it was running
// and removes the file unless a live document uses it. It returns
// ErrNotFound for an unknown or deleted document.
func (s *Service) Delete(ctx context.Context, p auth.Principal, id int64) error {
	var (
		hash    string
		stopJob int64
	)
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		stopJob = 0
		d, err := s.repo.Get(ctx, id)
		if err != nil {
			return err
		}
		if d.DeletedAt != nil {
			return ErrNotFound
		}
		hash = d.Hash
		if err := s.repo.MarkDeleted(ctx, id, s.clock.Now(), p.Email); err != nil {
			return err
		}
		if d.JobID > 0 {
			err := s.jobs.Cancel(ctx, KindExtract, d.JobID)
			switch {
			case errors.Is(err, jobs.ErrNotCancellable):
				stopJob = d.JobID
			case err != nil:
				return err
			}
		}
		return s.repo.DeletePages(ctx, hash)
	})
	if errors.Is(err, ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("knowledge: delete doc %d: %w", id, err)
	}

	// The delete is committed: what follows must not depend on the
	// request, and its failures are logged and left to the start sweep.
	bg := context.WithoutCancel(ctx)
	if stopJob > 0 {
		s.jobs.Stop(KindExtract, stopJob)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeUnused(bg, hash)
	return nil
}

// removeUnused removes the final name of hash unless a live document uses
// it (ADR 0008 §1). The caller holds s.mu. A failure is logged, and the
// file is left to the start sweep.
func (s *Service) removeUnused(ctx context.Context, hash string) {
	_, live, err := s.repo.LiveByHash(ctx, hash)
	if err != nil {
		s.log.ErrorContext(ctx, "document file kept: live check failed", "hash", hash, "error", err)
		return
	}
	if live {
		return
	}
	if err := s.blobs.Remove(hash); err != nil {
		s.log.ErrorContext(ctx, "document file not removed", "hash", hash, "error", err)
	}
}

// List returns the live documents, newest first, and the library's usage.
func (s *Service) List(ctx context.Context) ([]Document, Usage, error) {
	docs, err := s.repo.ListLive(ctx)
	if err != nil {
		return nil, Usage{}, fmt.Errorf("knowledge: list: %w", err)
	}
	var used int64
	for _, d := range docs {
		used += d.SizeBytes
	}
	return docs, Usage{UsedBytes: used, LimitBytes: s.maxTotal, MaxFileBytes: s.maxFile}, nil
}

// Totals returns how many live documents there are, their size and how many
// have no text, for the dashboard (ADR 0031 decision 8).
func (s *Service) Totals(ctx context.Context) (Totals, error) {
	t, err := s.repo.Totals(ctx)
	if err != nil {
		return Totals{}, fmt.Errorf("knowledge: totals: %w", err)
	}
	return t, nil
}

// Search returns at most MaxHits hits for a member's input q, best first
// (ADR 0010 §4). q becomes FTS5 phrases by QueryPhrases; when it gives
// none, Search returns an empty slice and runs no query.
func (s *Service) Search(ctx context.Context, q string) ([]Hit, error) {
	phrases := QueryPhrases(q)
	if len(phrases) == 0 {
		return []Hit{}, nil
	}
	hits, err := s.repo.Search(ctx, MatchExpr(phrases), MaxHits)
	if err != nil {
		return nil, fmt.Errorf("knowledge: search: %w", err)
	}
	return hits, nil
}

// Document returns document id, live or deleted (DeletedAt is set for a
// deleted one), for the document's page and its text reads (ADR 0010 §7);
// a number is never reused, so a deleted one still names its row (ADR 0008
// §2). It returns ErrNotFound for an unknown id.
func (s *Service) Document(ctx context.Context, id int64) (Document, error) {
	d, err := s.repo.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return Document{}, ErrNotFound
	}
	if err != nil {
		return Document{}, fmt.Errorf("knowledge: get doc %d: %w", id, err)
	}
	return d, nil
}

// Text reads the text of document id in parts, from the start from, at
// most min(maxBytes, MaxTextPart) bytes (ADR 0010 §7). The zero cursor
// starts at the first stored page. It returns the parts, with their
// headings and open section (ADR 0014 decision 6), and the start of the
// next read, or nil at the end.
//
// Only a live document in StateExtracted or StateIndexed holds text: for
// any other, deleted ones included, Text returns an empty slice and nil
// whatever the start. It returns ErrNotFound for an unknown id, and an
// error wrapping ErrBadRequest for a start that is not in the text or a
// maxBytes too small to return a character.
func (s *Service) Text(ctx context.Context, id int64, from TextCursor, maxBytes int) ([]TextPart, *TextCursor, error) {
	d, err := s.Document(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if !holdsText(d) {
		return []TextPart{}, nil, nil
	}
	parts, next, err := s.repo.ReadText(ctx, d.Hash, from, min(maxBytes, MaxTextPart))
	if err != nil {
		return nil, nil, fmt.Errorf("knowledge: read text of doc %d: %w", id, err)
	}
	return parts, next, nil
}

// TextAround reads the text of document id from from up to to, with up to
// margin bytes of text on each side, across pages joined by one line break
// (ADR 0021 decision 10). The investigator's tools filter a range together
// with what surrounds it; the UI and public /mcp read with Text.
//
// It returns ErrNotFound for an unknown id and, unlike Text, for a document
// that holds no text: a deleted one, or one not in StateExtracted or
// StateIndexed. It returns an error wrapping ErrBadRequest for a range that
// is not in the text or is over MaxTextPart bytes, and for a margin below 0
// or over MaxTextPart.
func (s *Service) TextAround(ctx context.Context, id int64, from, to TextCursor, margin int) (TextWindow, error) {
	d, err := s.Document(ctx, id)
	if err != nil {
		return TextWindow{}, err
	}
	if !holdsText(d) {
		return TextWindow{}, ErrNotFound
	}
	w, err := s.repo.ReadAround(ctx, d.Hash, from, to, margin)
	if err != nil {
		return TextWindow{}, fmt.Errorf("knowledge: read text around a range of doc %d: %w", id, err)
	}
	return w, nil
}

// holdsText reports whether d has text to read: only a live document in
// StateExtracted or StateIndexed does (ADR 0010 §7).
func holdsText(d Document) bool {
	return d.DeletedAt == nil && (d.State == StateExtracted || d.State == StateIndexed)
}

// Sweep is the start sweep of ADR 0008 §1: it empties the upload folder's
// temporary directory and removes every file no live document uses. Run it
// once at start, before the scheduler and the HTTP listener, since it
// removes the temporary files of uploads in flight.
func (s *Service) Sweep(ctx context.Context) error {
	// The lock is taken before the live set is read, so no upload can add a
	// hash between the read and the removals.
	s.mu.Lock()
	defer s.mu.Unlock()
	live, err := s.repo.LiveHashes(ctx)
	if err != nil {
		// Never sweep with a live set that may be missing hashes.
		return fmt.Errorf("knowledge: sweep: %w", err)
	}
	if err := s.blobs.Sweep(func(hash string) bool {
		_, ok := live[hash]
		return ok
	}); err != nil {
		return fmt.Errorf("knowledge: sweep: %w", err)
	}
	return nil
}

// Requeue is the start requeue of ADR 0010 §5: each live extracting or
// extracted document whose current job is not queued or running, such as
// one the migration to indexed set back to extracting, gets a new
// doc.extract job as its current job, each in its own Write. The Write
// reads the row again and leaves it alone unless it is still live, on the
// same hash and extracting or extracted, so a replace or delete since the
// list was read keeps what it did. Call it once at start, after the
// scheduler's Recover, which puts the jobs a previous run left running
// back in the queue, and before the scheduler runs.
func (s *Service) Requeue(ctx context.Context) error {
	docs, err := s.repo.NeedsExtractJob(ctx)
	if err != nil {
		return fmt.Errorf("knowledge: requeue: %w", err)
	}
	queued := 0
	for _, d := range docs {
		var added bool
		err := s.tx.Write(ctx, func(ctx context.Context) error {
			added = false
			cur, err := s.repo.Get(ctx, d.ID)
			if err != nil {
				return err
			}
			if cur.DeletedAt != nil || cur.Hash != d.Hash ||
				cur.State != StateExtracting && cur.State != StateExtracted {
				return nil // a replace or delete moved the row on
			}
			if cur.JobID > 0 {
				row, ok, err := s.jobs.Get(ctx, KindExtract, cur.JobID)
				if err != nil {
					return err
				}
				if ok && (row.State == jobs.StateQueued || row.State == jobs.StateRunning) {
					return nil
				}
			}
			if _, err := s.queueExtract(ctx, cur); err != nil {
				return err
			}
			added = true
			return nil
		})
		if err != nil {
			return fmt.Errorf("knowledge: requeue doc %d: %w", d.ID, err)
		}
		if added {
			queued++
		}
	}
	if queued > 0 {
		s.log.InfoContext(ctx, "document extractions requeued", "count", queued)
	}
	return nil
}
