package knowledge

import (
	"errors"
	"fmt"
)

// Errors of an upload, a replacement or a delete. The HTTP adapter maps
// them to the codes of ADR 0007 §6 and ADR 0008.
var (
	// ErrBadRequest reports a request without a file, a name that is not
	// valid UTF-8 or is empty once cleaned, or a bad start or size of a
	// text read (ADR 0010 §7) (400 bad_request).
	ErrBadRequest = errors.New("knowledge: bad request")
	// ErrUnsupportedType reports a name whose extension is not one of the
	// four types (415 unsupported_type).
	ErrUnsupportedType = errors.New("knowledge: unsupported type")
	// ErrTooLarge reports a file over DOCUMENT_MAX_FILE_MB (413 too_large).
	ErrTooLarge = errors.New("knowledge: file too large")
	// ErrQuotaExceeded reports an upload that would take the library over
	// DOCUMENT_MAX_TOTAL_MB (413 quota_exceeded).
	ErrQuotaExceeded = errors.New("knowledge: library full")
	// ErrNotFound reports an unknown document, or a deleted one where a
	// live one is needed (404 not_found). TextAround also returns it for a
	// live document that holds no text (ADR 0021 decision 10).
	ErrNotFound = errors.New("knowledge: document not found")
)

// Permanent extraction errors (ADR 0008 §5 and §8). An Extractor error
// wrapping one of them fails the document at once with ReasonFor's reason;
// any other error is transient and follows the job's attempts.
var (
	// ErrUnparseable reports a file the child cannot parse.
	ErrUnparseable = errors.New("knowledge: file cannot be parsed")
	// ErrTextTooLarge reports a file whose text passes the text limit.
	ErrTextTooLarge = errors.New("knowledge: text too large")
	// ErrTooManyPages reports a file with more than 5,000 pages.
	ErrTooManyPages = errors.New("knowledge: too many pages")
	// ErrTimeLimit reports a child killed after 60 s.
	ErrTimeLimit = errors.New("knowledge: extraction time limit")
	// ErrMemoryLimit reports a child killed for using more than 512 MB.
	ErrMemoryLimit = errors.New("knowledge: extraction memory limit")
	// ErrBadOutput reports any other permanent failure of the child: output
	// that breaks the rules, an unexpected exit code or a signal the parent
	// did not send.
	ErrBadOutput = errors.New("knowledge: bad extraction output")
)

// The fixed failure reasons shown to members (ADR 0008 §4, §5 and §8). A
// document's FailureReason is always one of them. build/image/smoke.sh
// matches ReasonUnparseable by text; keep it in step.
const (
	ReasonUnparseable     = "cannot be parsed"
	ReasonTextTooLarge    = "text too large"
	ReasonTooManyPages    = "too many pages"
	ReasonLibraryTextFull = "library text full"
	ReasonTimeLimit       = "took longer than 60 s"
	ReasonMemoryLimit     = "used more than 512 MB"
	ReasonFailed          = "extraction failed"
)

// permanentReasons pairs each permanent sentinel with its reason, in the
// order ReasonFor checks them.
var permanentReasons = []struct {
	err    error
	reason string
}{
	{ErrUnparseable, ReasonUnparseable},
	{ErrTextTooLarge, ReasonTextTooLarge},
	{ErrTooManyPages, ReasonTooManyPages},
	{ErrTimeLimit, ReasonTimeLimit},
	{ErrMemoryLimit, ReasonMemoryLimit},
	{ErrBadOutput, ReasonFailed},
}

// IsPermanent reports whether err is, or wraps, one of the permanent
// extraction errors.
func IsPermanent(err error) bool {
	for _, p := range permanentReasons {
		if errors.Is(err, p.err) {
			return true
		}
	}
	return false
}

// ReasonFor returns the fixed reason for a permanent extraction error, and
// ReasonFailed for ErrBadOutput and for any other error, nil included. It
// never returns the error's own text.
func ReasonFor(err error) string {
	for _, p := range permanentReasons {
		if errors.Is(err, p.err) {
			return p.reason
		}
	}
	return ReasonFailed
}

// DuplicateError reports an upload or replacement whose hash is the current
// file of the live document DocID (ADR 0008 §3, 409 duplicate). Failed is
// set when that document is failed, so the answer can point to Replace on
// it, which retries its extraction (ADR 0008 §2).
type DuplicateError struct {
	DocID  int64
	Failed bool
}

// Error returns "knowledge: already in the library as doc <DocID>".
func (e *DuplicateError) Error() string {
	return fmt.Sprintf("knowledge: already in the library as doc %d", e.DocID)
}
