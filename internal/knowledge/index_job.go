package knowledge

import (
	"context"
	"errors"
	"fmt"
)

// errStale stops indexing when a transaction finds that the job is no
// longer the document's current job, or the document is no longer live,
// on the payload's hash and extracted (ADR 0010 §5). Its Write rolls back
// and the handler returns nil.
var errStale = errors.New("knowledge: document moved on")

// index is the last step of doc.extract (ADR 0010 §5): it builds the
// chunks of d's pages with ChunkPages, one batch at a time outside any
// Write, and writes each batch in its own short Write. Each Write first
// checks StillIndexing; the first that writes chunks also deletes those an
// earlier attempt left for the hash. A last Write sets StateIndexed and
// the chunk count, deleting leftover chunks too when there was no batch.
//
// When the row has moved on it writes nothing more and returns nil. Any
// other error is transient: the next attempt finds the document extracted
// and indexes it again from its stored pages.
func (s *Service) index(ctx context.Context, d Document, jobID int64, pages []Page) error {
	var (
		count   int64
		cleared bool
	)
	err := ChunkPages(pages, d.Type, func(batch []Chunk) error {
		err := s.tx.Write(ctx, func(ctx context.Context) error {
			if err := s.clearIfFirst(ctx, d, jobID, cleared); err != nil {
				return err
			}
			return s.repo.InsertChunks(ctx, d.Hash, batch)
		})
		if err != nil {
			return err
		}
		cleared = true
		count += int64(len(batch))
		return nil
	})
	if err == nil {
		err = s.tx.Write(ctx, func(ctx context.Context) error {
			if err := s.clearIfFirst(ctx, d, jobID, cleared); err != nil {
				return err
			}
			ok, err := s.repo.MarkIndexed(ctx, d.ID, jobID, d.Hash, count)
			if err != nil {
				return err
			}
			if !ok {
				return errStale
			}
			return nil
		})
	}
	switch {
	case errors.Is(err, errStale):
		return nil // a replace or delete moved the row on: this job is stale
	case err != nil:
		return fmt.Errorf("knowledge: index doc %d: %w", d.ID, err)
	}
	return nil
}

// clearIfFirst runs inside an indexing Write. It returns errStale unless
// the document is still being indexed by jobID, and, when cleared is
// false, deletes the chunks the hash still has from an earlier attempt.
func (s *Service) clearIfFirst(ctx context.Context, d Document, jobID int64, cleared bool) error {
	ok, err := s.repo.StillIndexing(ctx, d.ID, jobID, d.Hash)
	if err != nil {
		return err
	}
	if !ok {
		return errStale
	}
	if cleared {
		return nil
	}
	return s.repo.DeleteChunks(ctx, d.Hash)
}
