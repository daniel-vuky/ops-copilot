package knowledge

import "context"

// Embedder turns texts into vectors for hybrid search. It is reserved: no
// implementation exists and nothing calls it yet. Chunks keep a nullable
// vector column for it (ADR 0001 §9, ADR 0010 §2).
type Embedder interface {
	// Embed returns one vector for each of texts, in order.
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}
