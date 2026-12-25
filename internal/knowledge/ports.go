package knowledge

import (
	"context"
	"io"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// Repository keeps document rows, their extracted pages and their search
// chunks. Insert, UpdateFile, SetJob, MarkExtracted, MarkFailed, MarkDeleted,
// DeletePages, DeleteChunks, InsertChunks, StillIndexing and MarkIndexed
// must run inside a store.Transactor Write, with that Write's ctx;
// StillIndexing only reads, but guards the writes of its Write (ADR 0010
// §5). The other reads run inside a Write too when given its ctx, and then
// see its uncommitted rows.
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
	// Totals returns the totals of the live documents, read with one
	// statement (ADR 0031 decisions 1 and 8). With none they are zero.
	Totals(ctx context.Context) (Totals, error)
	// UpdateFile replaces the file of document d.ID (ADR 0008 §2): it sets
	// d's Name, Type, SizeBytes, Hash, UploadedAt, UploadedBy and
	// UploadedByName, the state StateExtracting, TextBytes 0 and no
	// FailureReason, and a ChunkCount of 0. It also clears the current job: the document has none
	// until SetJob, which the caller runs in the same Write. The other
	// fields of d are ignored. It applies to a live document only; it
	// returns ErrNotFound when d.ID is unknown or deleted.
	UpdateFile(ctx context.Context, d Document) error
	// SetJob records jobID as the current extraction job of document id.
	// It refuses a jobID that is not positive. It applies to a live
	// document only; it returns ErrNotFound when id is unknown or deleted.
	SetJob(ctx context.Context, id, jobID int64) error
	// MarkExtracted stores the result of an extraction, but only while
	// document id is live, holds hash, is StateExtracting and has jobID as
	// its current job. It then deletes the pages of hash, inserts pages with
	// their headings in batches of up to 100 rows, and sets state
	// (StateExtracted or StateNoText) and textBytes. It returns false, and writes nothing,
	// when a condition does not hold. On an error it may have written part
	// of this, so the caller must return the error from its Write fn and
	// let the transaction roll back.
	MarkExtracted(ctx context.Context, id, jobID int64, hash string, pages []Page, state State, textBytes int64) (bool, error)
	// MarkFailed sets document id to StateFailed with reason, under the same
	// conditions as MarkExtracted except that the document may also be
	// StateExtracted (ADR 0010 §5). It then deletes the pages and chunks of
	// hash and sets TextBytes 0, so a failed document holds no text. It
	// returns false, and writes nothing, when a condition does not hold.
	MarkFailed(ctx context.Context, id, jobID int64, hash, reason string) (bool, error)
	// MarkDeleted records that document id was deleted at at by the member
	// whose email is by. The row, its hash and its state stay; its chunk
	// count becomes 0, as the caller deletes the chunks (ADR 0010 §5). It
	// applies to a live document only; it returns ErrNotFound when id is
	// unknown or deleted.
	MarkDeleted(ctx context.Context, id int64, at time.Time, by string) error
	// DeletePages deletes every page of hash, and every chunk of hash with
	// its index rows (ADR 0010 §6).
	DeletePages(ctx context.Context, hash string) error
	// Pages returns the stored pages of hash with their headings, ordered
	// by page number, so a document can be indexed without its file (ADR
	// 0010 §1). With none it returns an empty slice.
	Pages(ctx context.Context, hash string) ([]Page, error)
	// DeleteChunks deletes every chunk of hash with its index rows: the
	// first indexing transaction does so (ADR 0010 §5), as do delete and
	// replace through DeletePages (ADR 0010 §6).
	DeleteChunks(ctx context.Context, hash string) error
	// StillIndexing reports whether document id is live, holds hash, is
	// StateExtracted and has jobID as its current job: the check each
	// indexing transaction makes before it writes (ADR 0010 §5).
	StillIndexing(ctx context.Context, id, jobID int64, hash string) (bool, error)
	// InsertChunks inserts chunks of hash and indexes them. It refuses more
	// than ChunkBatch chunks, the most one indexing transaction writes (ADR
	// 0010 §5), and a chunk whose Body or FoldedTitle holds U+0002 or
	// U+0003, writing nothing. It does not check the document:
	// the caller runs StillIndexing first in the same Write.
	InsertChunks(ctx context.Context, hash string, chunks []Chunk) error
	// MarkIndexed sets document id to StateIndexed with count chunks, under
	// the conditions of StillIndexing; the last indexing transaction does so
	// (ADR 0010 §5). It returns false, and writes nothing, when a condition
	// does not hold. It refuses a negative count.
	MarkIndexed(ctx context.Context, id, jobID int64, hash string, count int64) (bool, error)
	// Search returns at most limit hits for match, an FTS5 query from
	// MatchExpr bound as one parameter, ranked by BM25 (ADR 0010 §4). A
	// limit below 1 or above MaxHits is read as MaxHits. Hits are chunks
	// of live StateIndexed documents only. An empty match runs no query
	// and gives no hits. With none it returns an empty slice.
	Search(ctx context.Context, match string, limit int) ([]Hit, error)
	// ReadText reads the stored text of hash from from, across pages in
	// order, at most min(maxBytes, MaxTextPart) bytes in all, cut at a
	// UTF-8 boundary (ADR 0010 §7). It reads the pages with one statement,
	// so a read sees one snapshot. The zero cursor starts at the first
	// stored page; an offset equal to its page's length continues with the
	// next stored page. It returns the parts, each labelled with its page,
	// title and offset and carrying the headings that start inside it and
	// the section open at its start (ADR 0014 decision 6), and the start of
	// the next read, or nil at the end.
	// A hash with no pages gives an empty slice and nil. A cursor whose
	// page has no stored row, or whose offset is negative, past the end of
	// its page or inside a character, any other cursor with a page below
	// 1, and a maxBytes below utf8.UTFMax, so that a read could return
	// nothing, give an error wrapping ErrBadRequest.
	ReadText(ctx context.Context, hash string, from TextCursor, maxBytes int) ([]TextPart, *TextCursor, error)
	// ReadAround reads the stored text of hash between two positions with
	// up to margin bytes before and after it (ADR 0021 decision 10). from is
	// inclusive and to exclusive, each a stored page and an offset at a
	// character boundary in it, its length included. The pages are joined
	// by one line break, which counts as a byte of the range or the margin
	// it lies in. The outer end of a margin moves inwards to a character
	// boundary. It reads with one statement, so a read sees one snapshot,
	// and selects only the bytes it needs, never a page's whole text.
	// A margin below 0 or above MaxTextPart, a range above MaxTextPart, a
	// from after to, and a position that is not in the text or lies inside a
	// character give an error wrapping ErrBadRequest. So do a hash with no
	// pages and, unlike in ReadText, the zero cursor, which names no page.
	ReadAround(ctx context.Context, hash string, from, to TextCursor, margin int) (TextWindow, error)
	// NeedsExtractJob returns the live documents in StateExtracting or
	// StateExtracted, ordered by ID; the caller checks their current jobs
	// at start (ADR 0010 §5). With none it returns an empty slice.
	NeedsExtractJob(ctx context.Context) ([]Document, error)
	// LiveHashes returns the hashes of the current files of live
	// documents, for the start sweep.
	LiveHashes(ctx context.Context) (map[string]struct{}, error)
}

// Totals are the figures the dashboard shows of the live documents (ADR
// 0031 decision 8).
type Totals struct {
	// Count is the number of live documents, whatever their state.
	Count int64
	// SizeBytes is the sum of their file sizes.
	SizeBytes int64
	// WithoutText is the number of them in StateNoText. A failed document
	// is not counted here.
	WithoutText int64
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
	// Get returns job id of kind, read in the Write that ctx carries if
	// any; ok is false when there is no such job. The start requeue reads
	// its state (ADR 0010 §5).
	Get(ctx context.Context, kind string, id int64) (jobs.Row, bool, error)
}

// The scheduler is the production Jobs.
var _ Jobs = (*jobs.Scheduler)(nil)
