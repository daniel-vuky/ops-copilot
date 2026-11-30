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

// State is where a document is in its extraction (ADR 0008 §4).
type State string

// The document states. StateNoText and StateFailed are final; StateExtracted
// is final until UC-03 adds indexing.
const (
	StateExtracting State = "extracting"
	StateExtracted  State = "extracted"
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
