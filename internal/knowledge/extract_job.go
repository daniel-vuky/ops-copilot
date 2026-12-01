package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// extractTimeout is the limit of one doc.extract attempt: it covers the
// child's 60 s, the write of the pages and the indexing that follows (ADR
// 0010 §5).
const extractTimeout = 5 * time.Minute

// MaxPages is the most pages a file may have (ADR 0008 §4). The extraction
// child, the parent's check of its output and the job all use it.
const MaxPages = 5000

// errLibraryTextFull is the permanent error of an extraction whose text
// would take the library's text over DOCUMENT_MAX_TOTAL_MB (ADR 0008 §4).
var errLibraryTextFull = errors.New("knowledge: library text full")

// ExtractKind returns the doc.extract job kind (ADR 0008 §8, ADR 0010 §5):
// one job at a time, 5 minutes per attempt and the default attempts of ADR
// 0006 §4. Register it on the scheduler before Recover.
func (s *Service) ExtractKind() jobs.Kind {
	return jobs.Kind{
		Name:        KindExtract,
		Handler:     s.extract,
		OnFailed:    s.extractFailed,
		Concurrency: 1,
		Timeout:     extractTimeout,
	}
}

// decodeExtractPayload decodes a doc.extract payload.
func decodeExtractPayload(raw []byte) (extractPayload, error) {
	var p extractPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return extractPayload{}, fmt.Errorf("knowledge: doc.extract payload: %w", err)
	}
	if p.DocumentID <= 0 || p.Hash == "" {
		return extractPayload{}, errors.New("knowledge: doc.extract payload: missing document_id or hash")
	}
	return p, nil
}

// extract is the doc.extract handler. Delivery is at least once (ADR 0006
// §1), so it continues from the document's state: it does nothing unless
// job is the document's current job and the document is live and holds
// the payload's hash (ADR 0008 §8). An extracting document is extracted,
// its pages recorded, and then indexed from those pages; an extracted one
// is indexed from its stored pages (ADR 0010 §5). Any other state is final.
//
// The row is read and the file extracted outside any Write, and the one
// lock is never taken: a replace or delete meanwhile changes the row, and
// the conditional MarkExtracted or MarkFailed then writes nothing.
//
// The Extractor enforces the limits of ADR 0008 §4 on its own; the handler
// checks the text size and the page count again on what it returns.
//
// A permanent extraction error fails the document with its reason and is
// returned as jobs.Permanent; any other error is returned as is, for the
// kind's attempts. When a replace or delete has moved the row on meanwhile,
// nothing is written and the handler returns nil.
func (s *Service) extract(ctx context.Context, job jobs.Job) error {
	p, err := decodeExtractPayload(job.Payload)
	if err != nil {
		// No row can be named, so no attempt can do better.
		return jobs.Permanent(err)
	}
	d, err := s.repo.Get(ctx, p.DocumentID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("knowledge: extract doc %d: %w", p.DocumentID, err)
	}
	if d.DeletedAt != nil || d.JobID != job.ID || d.Hash != p.Hash {
		return nil
	}
	switch d.State {
	case StateExtracting:
	case StateExtracted:
		pages, err := s.repo.Pages(ctx, d.Hash)
		if err != nil {
			return fmt.Errorf("knowledge: index doc %d: read pages: %w", d.ID, err)
		}
		return s.index(ctx, d, job.ID, pages)
	default:
		return nil
	}

	pages, err := s.extractFile(ctx, d)
	if err == nil {
		err = checkLimits(pages, s.maxFile)
	}
	switch {
	case err != nil && ctx.Err() != nil:
		// The attempt was stopped or timed out: not a failure of the
		// file (ADR 0008 §5).
		return fmt.Errorf("knowledge: extract doc %d: %w", d.ID, err)
	case err != nil && IsPermanent(err):
		marked, werr := s.failExtract(ctx, d, job.ID, ReasonFor(err))
		if werr != nil {
			// Not permanent: the next attempt records the reason.
			return werr
		}
		if !marked {
			return nil // the row moved on: this job is stale
		}
		return jobs.Permanent(fmt.Errorf("knowledge: extract doc %d: %w", d.ID, err))
	case err != nil:
		return fmt.Errorf("knowledge: extract doc %d: %w", d.ID, err)
	}

	kept, textBytes := keepText(pages)
	state := StateExtracted
	if len(kept) == 0 {
		state = StateNoText
	}
	full, marked := false, false
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		full, marked = false, false
		// A file with no text adds nothing, so it is never "library
		// text full".
		if textBytes > 0 {
			used, err := s.repo.LiveTextBytes(ctx)
			if err != nil {
				return err
			}
			if used+textBytes > s.maxTotal {
				full, err = s.repo.MarkFailed(ctx, d.ID, job.ID, d.Hash, ReasonLibraryTextFull)
				return err
			}
		}
		var err error
		marked, err = s.repo.MarkExtracted(ctx, d.ID, job.ID, d.Hash, kept, state, textBytes)
		return err
	})
	if err != nil {
		return fmt.Errorf("knowledge: extract doc %d: record: %w", d.ID, err)
	}
	if full {
		return jobs.Permanent(fmt.Errorf("knowledge: extract doc %d: %w", d.ID, errLibraryTextFull))
	}
	if !marked || state != StateExtracted {
		return nil // the row moved on, or the file has no text to index
	}
	// The pages just recorded are indexed from memory, not read back.
	return s.index(ctx, d, job.ID, kept)
}

// extractFile opens d's file and extracts its pages, with the text limit
// of ADR 0008 §4.
func (s *Service) extractFile(ctx context.Context, d Document) ([]Page, error) {
	f, err := s.blobs.Open(d.Hash)
	if err != nil {
		return nil, fmt.Errorf("open file: %w", err)
	}
	defer func() { _ = f.Close() }() // read only: nothing to flush
	return s.ext.Extract(ctx, d.Type, f, s.maxFile)
}

// failExtract marks d failed with reason, in a Write, if job is still its
// current job and it is still live, extracting and on the same hash. It
// reports whether it did.
func (s *Service) failExtract(ctx context.Context, d Document, jobID int64, reason string) (bool, error) {
	var marked bool
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		var err error
		marked, err = s.repo.MarkFailed(ctx, d.ID, jobID, d.Hash, reason)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("knowledge: extract doc %d: record failure: %w", d.ID, err)
	}
	return marked, nil
}

// checkLimits checks the Extractor's pages against the limits of ADR 0008
// §4: at most MaxPages pages, and at most maxText bytes of text in all,
// titles and blank pages included.
func checkLimits(pages []Page, maxText int64) error {
	if len(pages) > MaxPages {
		return ErrTooManyPages
	}
	var n int64
	for _, p := range pages {
		n += int64(len(p.Title) + len(p.Text))
	}
	if n > maxText {
		return ErrTextTooLarge
	}
	return nil
}

// keepText drops the pages whose text is only white space, keeping the
// numbers of the others (ADR 0008 §4), and returns the UTF-8 size of what
// is kept, titles included.
func keepText(pages []Page) ([]Page, int64) {
	kept := make([]Page, 0, len(pages))
	var n int64
	for _, p := range pages {
		if strings.TrimSpace(p.Text) == "" {
			continue
		}
		kept = append(kept, p)
		n += int64(len(p.Title) + len(p.Text))
	}
	return kept, n
}

// extractFailed is the doc.extract failed hook (ADR 0006 §3, ADR 0008 §8).
// It runs inside the scheduler's Write, so it does database work only and
// never takes the one lock: Delete and Replace cancel a job, which runs
// this hook, inside their own Write and under that lock.
//
// A cancelled job leaves the document alone: only a replace or a delete
// cancels one, and either has already moved the row on. Otherwise the
// document becomes failed with ReasonFailed, under the conditions of
// MarkFailed. lastErr is ignored: members see only fixed reasons.
func (s *Service) extractFailed(ctx context.Context, job jobs.Job, reason jobs.Reason, _ string) error {
	if reason == jobs.ReasonCancelled {
		return nil
	}
	p, err := decodeExtractPayload(job.Payload)
	if err != nil {
		// An error would roll the job's Write back and retry it forever.
		s.log.ErrorContext(ctx, "doc.extract failed hook: bad payload", "job", job.ID, "error", err)
		return nil
	}
	if _, err := s.repo.MarkFailed(ctx, p.DocumentID, job.ID, p.Hash, ReasonFailed); err != nil {
		return fmt.Errorf("knowledge: mark doc %d failed: %w", p.DocumentID, err)
	}
	return nil
}
