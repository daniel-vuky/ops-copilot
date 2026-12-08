package httpserver

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
)

// OAuthMaxBody is the limit of every POST /oauth/* body, in bytes (ADR 0011
// §2).
const OAuthMaxBody int64 = 16 << 10

// OAuthBodyLimits returns the body policy of the POST /oauth/* routes (ADR
// 0011 §2): the read deadline of ADR 0009 §2 with n taken as the OAuthMaxBody
// limit, and no drain (MaxDrains 0, so the drain of ADR 0009 §3 never runs).
// base and minRate are DefaultBodyBase and DefaultBodyMinRate in production.
//
// The window is base + n/minRate with n the declared length up to 16 KiB,
// 16 KiB for a chunked body, and 0 for a declared length over 16 KiB, so it
// never exceeds the 16 KiB window of ADR 0011 §2 (30.125 s with the
// defaults). Each route still reads its body with ReadSmallBody and
// OAuthMaxBody, and answers a refusal in its own format.
func OAuthBodyLimits(base time.Duration, minRate int64) BodyLimits {
	return BodyLimits{Base: base, MinRate: minRate, DrainLimit: OAuthMaxBody, MaxDrains: 0}
}

// BodyError is how ReadSmallBody failed, for the caller to answer in its own
// format (ADR 0011 §2).
type BodyError int

// Outcomes of ReadSmallBody.
const (
	// BodyOK means the whole body was read within the limit.
	BodyOK BodyError = iota
	// BodyTooLarge means the body is over the limit; the caller answers
	// 413.
	BodyTooLarge
	// BodyStalled means the body missed its read deadline (ADR 0009 §2);
	// the caller answers 400, except the hook routes, which answer 503
	// since a retry may pass (ADR 0015 §11).
	BodyStalled
	// BodyUnreadable means another read error, such as a broken chunked
	// encoding or a closed connection; the caller answers 400.
	BodyUnreadable
)

// String returns a fixed name for e, fit for a log line.
func (e BodyError) String() string {
	switch e {
	case BodyOK:
		return "ok"
	case BodyTooLarge:
		return "too_large"
	case BodyStalled:
		return "stalled"
	case BodyUnreadable:
		return "unreadable"
	default:
		return "BodyError(" + strconv.Itoa(int(e)) + ")"
	}
}

// ReadSmallBody reads the whole request body, at most limit bytes, through
// http.MaxBytesReader. A declared length over limit fails at once without a
// read. On failure it returns nil and how the read failed: BodyTooLarge for
// a body over limit, BodyStalled for a read past its deadline, BodyUnreadable
// for any other read error. It writes nothing; the caller answers.
//
// Behind BodyLimits.Wrap, a 413 does not close the connection: the wrapping
// writer hides the hook http.MaxBytesReader uses to mark it for closing.
// net/http then discards at most 256 KiB of the rest of the body under the
// deadline the policy cut, and closes the connection when more is left.
// Routes must therefore not add their own Connection: close or drain the
// body themselves. The hook routes are the exception (ADR 0015 §11): their
// 413 sets Connection: close, flushes, then sets the read deadline to now,
// so the rest of the body is never read.
func ReadSmallBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, BodyError) {
	if r.ContentLength > limit {
		return nil, BodyTooLarge
	}
	if r.Body == nil {
		return []byte{}, BodyOK
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err == nil {
		return b, BodyOK
	}
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, BodyTooLarge
	case isDeadline(err):
		return nil, BodyStalled
	default:
		return nil, BodyUnreadable
	}
}

// isDeadline reports whether err is a read that ran past its deadline: the
// os.ErrDeadlineExceeded of the 0009 read deadline, a context deadline, or a
// net.Error that timed out.
func isDeadline(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
