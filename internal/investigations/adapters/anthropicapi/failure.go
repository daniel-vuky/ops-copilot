package anthropicapi

import (
	"log/slog"
	"net/http"
	"regexp"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// failureKind says what went wrong with a request, as the log names it (ADR
// 0033 decision 10).
type failureKind string

const (
	// failStatus is a response with an error status.
	failStatus failureKind = "status"
	// failStream is an error event, or an event that cannot be read.
	failStream failureKind = "stream"
	// failConnection is a connection that failed, before the response or in
	// it, or a stream that sent nothing for too long. A request whose context
	// ended is one too: the caller reads the context.
	failConnection failureKind = "connection"
	// failTooLarge is a body over the limit.
	failTooLarge failureKind = "too_large"
	// failNotAStream is a redirect, or another response that is no event
	// stream.
	failNotAStream failureKind = "not_a_stream"
	// failIncomplete is a stream that ended without message_stop.
	failIncomplete failureKind = "incomplete"
	// failRefusal is an answer the model refused to give.
	failRefusal failureKind = "refusal"
	// failCut is an answer that reached a limit in a call or before any text.
	failCut failureKind = "cut"
	// failUnexpected is an answer with a stop reason not known here, or one
	// that asks for tools without a call that can be run.
	failUnexpected failureKind = "unexpected"
)

// failureTexts are the fixed texts of the errors.
var failureTexts = map[failureKind]string{
	failStatus:     "anthropicapi: the API refused the request",
	failStream:     "anthropicapi: the API's stream reported an error or could not be read",
	failConnection: "anthropicapi: the connection to the API failed",
	failTooLarge:   "anthropicapi: the API's response is over the size limit",
	failNotAStream: "anthropicapi: the API's response is not an event stream",
	failIncomplete: "anthropicapi: the API's stream ended before the answer was complete",
	failRefusal:    "anthropicapi: the model refused to answer",
	failCut:        "anthropicapi: the model's answer was cut before it could be used",
	failUnexpected: "anthropicapi: the model's answer ended in a way that is not expected",
}

// failure is a request that gave no complete answer (ADR 0033 decision 9), or
// a complete answer that ends the attempt with an error (decision 8). It
// holds only what the log may show, already reduced: nothing of the API's
// message, the request or the answer, and no error of another package.
type failure struct {
	kind   failureKind
	status int // the response's, 0 when there was none
	// apiType is the error type the API gave, reduced by knownErrorType, or ""
	// when it reported no error.
	apiType   string
	category  string // of a refusal, reduced by knownCategory
	requestID string // valid, or ""
	permanent bool   // the same request would fail again
}

// Error returns the fixed text of the kind.
func (f *failure) Error() string { return failureTexts[f.kind] }

// Unwrap returns investigations.ErrPermanent when a retry cannot help.
func (f *failure) Unwrap() error {
	if f.permanent {
		return investigations.ErrPermanent
	}
	return nil
}

// attrs returns what the log says of f (ADR 0033 decision 10): the kind, and
// each of the others when it is known.
func (f *failure) attrs() []slog.Attr {
	attrs := []slog.Attr{slog.String("kind", string(f.kind))}
	if f.status != 0 {
		attrs = append(attrs, slog.Int("status", f.status))
	}
	for _, a := range []struct{ name, value string }{
		{"error_type", f.apiType}, {"category", f.category}, {"request_id", f.requestID},
	} {
		if a.value != "" {
			attrs = append(attrs, slog.String(a.name, a.value))
		}
	}
	return attrs
}

// permanentStatus reports whether the same request would get status again: any
// 4xx does but 408, 409 and 429 (ADR 0033 decision 9).
func permanentStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests:
		return false
	default:
		return status >= 400 && status < 500
	}
}

// otherName stands for a name the API gave that is not known here.
const otherName = "other"

// knownErrorType returns name when it is an error type known here, else
// "other", so that no text of the API's choosing reaches the log.
func knownErrorType(name anthropic.ErrorType) string {
	switch name {
	case anthropic.ErrorTypeInvalidRequestError,
		anthropic.ErrorTypeAuthenticationError,
		anthropic.ErrorTypeBillingError,
		anthropic.ErrorTypePermissionError,
		anthropic.ErrorTypeNotFoundError,
		anthropic.ErrorTypeRateLimitError,
		anthropic.ErrorTypeTimeoutError,
		anthropic.ErrorTypeAPIError,
		anthropic.ErrorTypeOverloadedError,
		anthropic.ErrorTypeMemoryPreconditionFailedError,
		anthropic.ErrorTypeMemoryPathConflictError,
		anthropic.ErrorTypeConflictError:
		return string(name)
	default:
		return otherName
	}
}

// knownCategory does the same for the category of a refusal. The API may name
// none, which stays "".
func knownCategory(name anthropic.RefusalStopDetailsCategory) string {
	switch name {
	case "",
		anthropic.RefusalStopDetailsCategoryCyber,
		anthropic.RefusalStopDetailsCategoryBio,
		anthropic.RefusalStopDetailsCategoryFrontierLLM,
		anthropic.RefusalStopDetailsCategoryReasoningExtraction,
		anthropic.RefusalStopDetailsCategoryGeneralHarms,
		anthropic.RefusalStopDetailsCategoryCryptanalysis:
		return string(name)
	default:
		return otherName
	}
}

// requestIDForm is the only form in which a request id is kept (ADR 0033
// decision 10).
var requestIDForm = regexp.MustCompile(`^req_[A-Za-z0-9]{1,64}$`)

// requestID returns the request id of resp, or "" when it has none of that
// form. resp may be nil.
func requestID(resp *http.Response) string {
	if resp == nil {
		return ""
	}
	if id := resp.Header.Get("Request-Id"); requestIDForm.MatchString(id) {
		return id
	}
	return ""
}
