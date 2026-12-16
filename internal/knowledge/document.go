package knowledge

import "time"

// Type is a document's file type, decided from the extension of its name
// (ADR 0008 §6).
type Type string

// The four document types. Their values are stored in the database and
// passed to the extraction child.
const (
	TypeMarkdown Type = "markdown"
	TypePDF      Type = "pdf"
	TypeDOCX     Type = "docx"
	TypeDrawio   Type = "drawio"
)

// State is where a document is in its extraction and indexing (ADR 0008
// §4, ADR 0010 §5).
type State string

// The document states. StateIndexed, StateNoText and StateFailed are final;
// StateExtracted is the state between extraction and indexing (ADR 0010 §5).
const (
	StateExtracting State = "extracting"
	StateExtracted  State = "extracted"
	StateIndexed    State = "indexed"
	StateNoText     State = "no_text"
	StateFailed     State = "failed"
)

// Document is one document of the library. Its ID is the number shown as
// "doc N": rows are never removed, so a number is never reused (ADR 0008
// §2). A document is live while DeletedAt is nil.
type Document struct {
	ID int64
	// Name is the cleaned client name (CleanName), kept for display only.
	Name string
	Type Type
	// SizeBytes is the size of the current file.
	SizeBytes int64
	// Hash is the lower-case hex SHA-256 of the current file, the name of
	// its file in the upload folder and the key of its pages.
	Hash  string
	State State
	// FailureReason is one of the fixed reasons, set only in StateFailed.
	FailureReason string
	// TextBytes is the UTF-8 size of the stored text, titles included.
	TextBytes int64
	// ChunkCount is the number of chunks of an indexed document, and 0 in
	// every other state (ADR 0010 §5).
	ChunkCount int64
	// JobID is the id of the document's current extraction job.
	JobID int64
	// UploadedAt, UploadedBy (email) and UploadedByName are the time and
	// member of the latest upload or replacement.
	UploadedAt     time.Time
	UploadedBy     string
	UploadedByName string
	// DeletedAt and DeletedBy (email) are set when the document is deleted.
	DeletedAt *time.Time
	DeletedBy string
}

// Page is one page of extracted text (ADR 0008 §4).
type Page struct {
	// Number is the 1-based position of the page in the child's output. A
	// page with no text is not stored but keeps its number.
	Number int
	// Title is the page's title, such as a draw.io diagram name, or "".
	Title string
	Text  string
	// Headings are the page's headings in the order of their offsets
	// (ADR 0010 §1). PDF and draw.io pages have none.
	Headings []Heading
}

// Limits on headings (ADR 0010 §1).
const (
	// MaxHeadings is the most headings a file may have, across its pages.
	// The child ignores later ones; the parent refuses output with more.
	MaxHeadings = 20000
	// MaxHeadingTitle is the largest heading title in bytes. The child
	// cuts a longer title at a UTF-8 boundary.
	MaxHeadingTitle = 1000
	// MaxHeadingLevel is the deepest heading level. The child sends a
	// deeper level as this one; the parent refuses output with a deeper one.
	MaxHeadingLevel = 6
)

// Heading is one heading of a page, reported by the extraction child beside
// the text, which stays as the file holds it (ADR 0010 §1).
type Heading struct {
	// Offset is the byte offset in the page's text where the heading's
	// line or paragraph starts, on a UTF-8 boundary; it may equal the
	// text's length.
	Offset int
	// Level is 1 to MaxHeadingLevel.
	Level int
	// Title is the heading's text without surrounding white space:
	// non-empty, at most MaxHeadingTitle bytes, valid UTF-8, without NUL.
	// It is a copy of the text and does not count in the text size.
	Title string
}

// Chunk is one search chunk of a file's text (ADR 0010 §2). Body and
// FoldedTitle are folded (ADR 0010 §3); everything else points into the
// stored pages, which are never folded.
type Chunk struct {
	// Seq is the chunk's number in the file, from 1.
	Seq int
	// Page is the number of the page that holds the chunk's text.
	Page int
	// Start and End are the byte offsets of the chunk's text in its
	// page's text; End is past the last byte.
	Start, End int
	// FirstSection and LastSection are the first and last sections the
	// chunk covers, numbered from 0 in the file; Section is the section of
	// its longest piece, the first on a tie.
	FirstSection, LastSection, Section int
	// SectionTitle is Section's title as the file holds it, or "".
	SectionTitle string
	// FoldedTitle is the folded SectionTitle, cut to 2,048 bytes.
	FoldedTitle string
	// Body is the chunk's folded text, cut to MaxFoldedChunk bytes. It
	// never holds U+0002 or U+0003, the snippet hit markers.
	Body string
}

// MaxHits is the most hits a search returns (ADR 0010 §4).
const MaxHits = 20

// Segment is one run of a search hit's snippet, a part of the chunk's
// folded text; Mark is true for a run that matched the query (ADR 0010 §4).
type Segment struct {
	Text string
	Mark bool
}

// Hit is one search hit: a chunk of a live indexed document (ADR 0010 §4).
type Hit struct {
	DocumentID int64
	// Name and Type are the document's.
	Name string
	Type Type
	// Page is the number of the page that holds the chunk's text.
	Page int
	// Section is the title of the chunk's section as the file holds it,
	// or "".
	Section string
	// Start and End are the byte range of the chunk's text in its page's
	// text, so a reader can start there (ADR 0010 §7).
	Start, End int
	// Snippet is a part of the chunk's folded text with its hits marked.
	Snippet []Segment
	// Score is the negated bm25() of the chunk, so higher is better.
	Score float64
}

// MaxTextPart is the most bytes of text one Text read returns, whatever the
// caller asks (ADR 0010 §7). For TextAround it bounds the range and each
// margin on its own, so a TextWindow can be larger (ADR 0021 decision 10).
const MaxTextPart = 1 << 20

// TextCursor is where a read of a document's text starts: a page number
// and a byte offset in that page's text (ADR 0010 §7). The zero cursor
// means the first stored page.
type TextCursor struct {
	Page   int
	Offset int
}

// TextPart is a run of one page's text returned by a read (ADR 0010 §7),
// with the headings around it (ADR 0014 decision 6, amending ADR 0010 §7).
// The UI ignores the headings.
type TextPart struct {
	// Page and Title are the page's number and title ("" when it has
	// none).
	Page  int
	Title string
	// Offset is the byte offset of Text in the page's text.
	Offset int
	Text   string
	// Headings are the page's headings whose offset lies in
	// [Offset, Offset+len(Text)), in order, with their offsets in the page
	// as Heading holds them; nil when there are none. A heading at Offset
	// is included. A heading whose offset equals the page's length (ADR
	// 0010 §1) lies in no part.
	Headings []Heading
	// OpenSection is the title of the last heading of the page at or
	// before Offset, the section open at the part's start, or "" when
	// there is none. A heading at Offset is both in Headings and the open
	// section.
	OpenSection string
}

// TextWindow is the stored text around a range of a document (ADR 0021
// decision 10), its pages joined by one line break each.
type TextWindow struct {
	// Text is the range with its margins.
	Text string
	// Start and End are where the range lies: it is Text[Start:End].
	Start, End int
}

// Usage is the library's size against its limits, in bytes.
type Usage struct {
	// UsedBytes is the sum of the file sizes of live documents.
	UsedBytes int64
	// LimitBytes is DOCUMENT_MAX_TOTAL_MB in bytes.
	LimitBytes int64
	// MaxFileBytes is DOCUMENT_MAX_FILE_MB in bytes.
	MaxFileBytes int64
}

// Staged is an upload written to the upload folder's temporary directory
// but not yet under its final name.
type Staged struct {
	// Hash is the lower-case hex SHA-256 of the bytes read.
	Hash string
	// Size is the number of bytes read.
	Size int64
	// Ref names the temporary file for the BlobStore that made it. It is
	// chosen by the adapter and never comes from the client.
	Ref string
}
