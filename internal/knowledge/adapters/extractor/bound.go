package extractor

import (
	"fmt"
	"io"
	"math"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// decompressFactor bounds the decompression a parser controls: a DOCX zip
// entry or a compressed draw.io diagram may inflate to at most this many
// times the text limit (ADR 0008 §5).
const decompressFactor = 4

// decompressBound returns the most bytes a decompressed stream may hold
// for the text limit maxText, saturating instead of overflowing.
func decompressBound(maxText int64) int64 {
	if maxText > (math.MaxInt64-1)/decompressFactor {
		return math.MaxInt64 - 1
	}
	return decompressFactor * maxText
}

// boundedReader reads a decompressed stream through io.LimitReader(bound+1)
// and remembers how much it read, so a parser can tell a stream that went
// past its bound from one that ended.
type boundedReader struct {
	r     io.Reader
	bound int64
	n     int64
}

// newBoundedReader bounds r to decompressBound(maxText) bytes.
func newBoundedReader(r io.Reader, maxText int64) *boundedReader {
	bound := decompressBound(maxText)
	return &boundedReader{r: io.LimitReader(r, bound+1), bound: bound}
}

func (b *boundedReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n += int64(n)
	return n, err
}

// over reports whether more than the bound was read.
func (b *boundedReader) over() bool { return b.n > b.bound }

// finish drains what is left of the stream up to the bound, so a stream
// whose tail passes the bound fails even when its parser stopped early. It
// returns knowledge.ErrTextTooLarge when the stream passed its bound, and
// knowledge.ErrUnparseable when the stream cannot be read to its end.
func (b *boundedReader) finish() error {
	if _, err := io.Copy(io.Discard, b); err != nil {
		if b.over() {
			return knowledge.ErrTextTooLarge
		}
		return fmt.Errorf("%w: reading the stream", knowledge.ErrUnparseable)
	}
	if b.over() {
		return knowledge.ErrTextTooLarge
	}
	return nil
}
