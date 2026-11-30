package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// KindExtract is the job kind that extracts a document's text (ADR 0008
// §8).
const KindExtract = "doc.extract"

// bodySlack is what a request may carry beyond the file itself, for the
// multipart framing: the request body is bounded at the file limit plus
// 1 MiB, and the pre-check allows the same slack on the declared length.
const bodySlack = 1 << 20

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

// Service is the document library: upload, list and delete, and the start
// sweep of the upload folder (ADR 0008).
//
// It holds the one lock of ADR 0008 §1. Every Publish and Remove of a
// final name runs under it, and an upload keeps it from Publish until its
// Write has returned, so a removal's live-use check never races an upload
// of the same bytes. The lock order is always this lock, then the writer
// connection; nothing that holds the writer takes this lock.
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

	// The file limit is checked first, so a file over it is too_large
	// even when the library is full.
	if contentLength > s.maxFile+bodySlack {
		return Document{}, ErrTooLarge
	}
	used, err := s.repo.LiveBytes(ctx)
	if err != nil {
		return Document{}, fmt.Errorf("knowledge: upload: %w", err)
	}
	quotaLeft := s.maxTotal - used
	if quotaLeft <= 0 || contentLength >= 0 && contentLength-bodySlack > quotaLeft {
		return Document{}, ErrQuotaExceeded
	}

	staged, err := s.blobs.Stage(body, min(s.maxFile, quotaLeft))
	if errors.Is(err, ErrTooLarge) {
		// The smaller limit names the code; a tie is too_large.
		if s.maxFile <= quotaLeft {
			return Document{}, ErrTooLarge
		}
		return Document{}, ErrQuotaExceeded
	}
	if err != nil {
		return Document{}, fmt.Errorf("knowledge: upload: %w", err)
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
			return &DuplicateError{DocID: live.ID}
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
