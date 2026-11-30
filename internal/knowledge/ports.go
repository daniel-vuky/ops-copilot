package knowledge

import (
	"context"
	"io"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// Repository keeps document rows and their extracted pages. Insert,
// UpdateFile, SetJob, MarkExtracted, MarkFailed, MarkDeleted and DeletePages
// write and must run inside a store.Transactor Write, with that Write's ctx.
// The reads run inside a Write too when given its ctx, and then see its
// uncommitted rows.
type Repository interface {
	// Insert stores d as a new document and returns its id, which is never
	// reused. d.ID is ignored.
	Insert(ctx context.Context, d Document) (int64, error)
	// Get returns the document id, live or deleted (DeletedAt is set for a
	// deleted one). It returns ErrNotFound only for an unknown id.
	Get(ctx context.Context, id int64) (Document, error)
	// LiveByHash returns the live document whose current file has hash,
	// and false when there is none.
	LiveByHash(ctx context.Context, hash string) (Document, bool, error)
	// ListLive returns the live documents ordered by UploadedAt, then ID,
	// both descending. With none it returns a non-nil empty slice.
	ListLive(ctx context.Context) ([]Document, error)
	// LiveBytes returns the sum of the file sizes of live documents.
	LiveBytes(ctx context.Context) (int64, error)
	// LiveTextBytes returns the sum of the text sizes of live documents.
	LiveTextBytes(ctx context.Context) (int64, error)
	// UpdateFile replaces the file of document d.ID (ADR 0008 §2): it sets
	// d's Name, Type, SizeBytes, Hash, UploadedAt, UploadedBy and
	// UploadedByName, the state StateExtracting, TextBytes 0 and no
	// FailureReason. It also clears the current job: the document has none
	// until SetJob, which the caller runs in the same Write. The other
	// fields of d are ignored. It applies to a
	// live document only; it returns ErrNotFound when d.ID is unknown or
	// deleted.
	UpdateFile(ctx context.Context, d Document) error
	// SetJob records jobID as the current extraction job of document id.
	// It refuses a jobID that is not positive. It applies to a live
	// document only; it returns ErrNotFound when id is unknown or deleted.
	SetJob(ctx context.Context, id, jobID int64) error
	// MarkExtracted stores the result of an extraction, but only while
	// document id is live, holds hash, is StateExtracting and has jobID as
	// its current job. It then deletes the pages of hash, inserts pages in
	// batches of up to 100 rows, and sets state (StateExtracted or
	// StateNoText) and textBytes. It returns false, and writes nothing,
	// when a condition does not hold. On an error it may have written part
	// of this, so the caller must return the error from its Write fn and
	// let the transaction roll back.
	MarkExtracted(ctx context.Context, id, jobID int64, hash string, pages []Page, state State, textBytes int64) (bool, error)
	// MarkFailed sets document id to StateFailed with reason, under the same
	// conditions as MarkExtracted. It returns false, and writes nothing,
	// when a condition does not hold.
	MarkFailed(ctx context.Context, id, jobID int64, hash, reason string) (bool, error)
	// MarkDeleted records that document id was deleted at at by the member
	// whose email is by. The row and its hash stay. It applies to a live
	// document only; it returns ErrNotFound when id is unknown or deleted.
	MarkDeleted(ctx context.Context, id int64, at time.Time, by string) error
	// DeletePages deletes every page of hash.
	DeletePages(ctx context.Context, hash string) error
	// LiveHashes returns the hashes of the current files of live
	// documents, for the start sweep.
	LiveHashes(ctx context.Context) (map[string]struct{}, error)
}

// BlobStore is the upload folder of ADR 0008 §1. Files under a final name
// are named by their hash, always whole and never written again. Publish
// and Remove change final names; the caller serialises them with the one
// lock of ADR 0008 §1 and checks live use before Remove.
type BlobStore interface {
	// Stage streams r into a new temporary file while hashing and counting
	// it. It reads at most limit+1 bytes and returns ErrTooLarge, keeping
	// no file, when r holds more than limit.
	Stage(r io.Reader, limit int64) (Staged, error)
	// Publish always consumes s. When the final name of s.Hash is absent it
	// links the temporary file, which Stage already synced, to that name
	// (os.Link) and created is true; when the name is present it keeps that
	// file and created is false. Either way it then removes the temporary
	// file. It never writes over a final name. created reports whether this
	// call made the final name also when err is not nil, so the caller
	// removes a name it created when it cannot record it.
	Publish(s Staged) (created bool, err error)
	// Discard removes the temporary file of s if it is still there. It is
	// idempotent, so it may be deferred right after Stage.
	Discard(s Staged)
	// Remove removes the final name of hash.
	Remove(hash string) error
	// Open opens the file under the final name of hash for reading.
	Open(hash string) (io.ReadCloser, error)
	// Sweep removes every temporary file, and every file under a final name
	// whose hash live reports false (ADR 0008 §1, start sweep).
	Sweep(live func(hash string) bool) error
}

// Extractor extracts the text of a file in the child process of ADR 0008
// §5.
type Extractor interface {
	// Extract reads the file of type typ from r and returns its pages in
	// order, each Number its 1-based position, with at most maxText bytes
	// of text. An error wrapping one of the permanent sentinels
	// (IsPermanent) fails the document; when ctx ends, Extract returns
	// ctx's error; any other error is transient.
	Extract(ctx context.Context, typ Type, r io.Reader, maxText int64) ([]Page, error)
}

// Jobs is the part of the job scheduler the service uses (ADR 0006).
type Jobs interface {
	// Enqueue queues a job of kind with payload, inside the caller's Write.
	Enqueue(ctx context.Context, kind string, payload []byte, opts ...jobs.EnqueueOption) (int64, error)
	// Cancel cancels a queued job inside the caller's Write. It returns an
	// error matching jobs.ErrNotCancellable when the job is not queued.
	Cancel(ctx context.Context, kind string, id int64) error
	// Stop asks a running job to stop. Call it after the Write commits.
	Stop(kind string, id int64) bool
}

// The scheduler is the production Jobs.
var _ Jobs = (*jobs.Scheduler)(nil)
