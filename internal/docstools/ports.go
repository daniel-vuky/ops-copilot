package docstools

import (
	"context"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// Docs is the part of the document library the tools use (ADR 0014
// decision 10). *knowledge.Service satisfies it.
type Docs interface {
	// Search returns at most knowledge.MaxHits hits for q, best first; it
	// reads only the first knowledge.MaxQueryBytes bytes of q (ADR 0010
	// §4).
	Search(ctx context.Context, q string) ([]knowledge.Hit, error)
	// Document returns document id, live or deleted, or
	// knowledge.ErrNotFound for an unknown id (ADR 0008 §2).
	Document(ctx context.Context, id int64) (knowledge.Document, error)
	// Text reads the text of document id from from, at most maxBytes bytes,
	// with the headings of each part (ADR 0010 §7, ADR 0014 decision 6).
	// It gives no part for a document that holds no text, an error wrapping
	// knowledge.ErrBadRequest for a start that is not in the text, and
	// knowledge.ErrNotFound for an unknown id.
	Text(ctx context.Context, id int64, from knowledge.TextCursor, maxBytes int) ([]knowledge.TextPart, *knowledge.TextCursor, error)
}

// The document library's service is the production Docs.
var _ Docs = (*knowledge.Service)(nil)
