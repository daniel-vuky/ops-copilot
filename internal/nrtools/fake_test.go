package nrtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// Made-up values the tests share. No text of the package may hold one.
const (
	testAccount = 4182736
	// testGUID has the shape of a real GUID and scores over 4.3 bits a
	// character, so only the identifier exemption keeps it.
	testGUID    = "NDE4MjczNnxBUE18QVBQTElDQVRJT058MTM1OTI0NjgwNw"
	testTraceID = "3f9a1c7be2d04856a7c1f03b9e6d2845"
	// testRandom is a high-entropy string under no secret name.
	testRandom = "q7Zp2LxV9tRk4WmB8sNc3HyD6fJg1QaT5uEe"
	// testPassword is a secret only for the name it stands under.
	testPassword = "correct-zebra-9"
)

// testToken has the shape of a New Relic key. It is put together here so
// that no scanner takes the source for a leak.
var testToken = "NRAK-" + strings.Repeat("Z9", 14)

// testNow is the time of every test clock, with a part below a millisecond.
var testNow = time.Date(2026, 12, 16, 10, 30, 0, 123_456_789, time.UTC)

// fixedClock is a clock that stands still.
type fixedClock time.Time

func (c fixedClock) Now() time.Time { return time.Time(c) }

// fakeAPI is New Relic: it answers the same to every call and keeps what it
// was asked.
type fakeAPI struct {
	result NRQLResult
	page   EntityPage
	err    error

	queries  []string
	timeouts []time.Duration
	searches []string
}

func (f *fakeAPI) NRQL(_ context.Context, query string, timeout time.Duration) (NRQLResult, error) {
	f.queries = append(f.queries, query)
	f.timeouts = append(f.timeouts, timeout)
	if f.err != nil {
		return NRQLResult{}, f.err
	}
	return f.result, nil
}

func (f *fakeAPI) SearchEntities(_ context.Context, search string) (EntityPage, error) {
	f.searches = append(f.searches, search)
	if f.err != nil {
		return EntityPage{}, f.err
	}
	return f.page, nil
}

// calls is the number of requests made.
func (f *fakeAPI) calls() int { return len(f.queries) + len(f.searches) }

// newTestTools returns the tools over api at testNow.
func newTestTools(api API) *Tools { return New(api, testAccount, fixedClock(testNow)) }

// answerDoc is an answer as Claude reads it.
type answerDoc struct {
	Since      *string           `json:"since"`
	Until      *string           `json:"until"`
	Messages   []string          `json:"messages"`
	Notes      []string          `json:"notes"`
	RowCount   *int              `json:"row_count"`
	Offset     *int              `json:"offset"`
	NextOffset *int              `json:"next_offset"`
	Rows       []json.RawMessage `json:"rows"`
}

// decodeAnswer decodes an answer, which must be one JSON document with no
// member but those of answerDoc.
func decodeAnswer(t *testing.T, raw json.RawMessage) answerDoc {
	t.Helper()
	if !utf8.Valid(raw) || !json.Valid(raw) {
		t.Fatalf("the answer is not valid JSON: %.200q", raw)
	}
	var doc answerDoc
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	if doc.RowCount == nil || doc.Offset == nil || doc.Rows == nil {
		t.Fatalf("row_count, offset or rows is missing: %.200q", raw)
	}
	return doc
}

// mustAnswer fails the test on an error and decodes the answer.
func mustAnswer(t *testing.T, raw json.RawMessage, err error) answerDoc {
	t.Helper()
	if err != nil {
		t.Fatalf("err = %v, want an answer", err)
	}
	return decodeAnswer(t, raw)
}

// wantUserError checks that err is a *UserError with text and that no answer
// came with it.
func wantUserError(t *testing.T, raw json.RawMessage, err error, text string) {
	t.Helper()
	var ue *UserError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want a *UserError", err)
	}
	if ue.Text != text {
		t.Errorf("text = %q, want %q", ue.Text, text)
	}
	if raw != nil {
		t.Errorf("an answer came with the error: %q", raw)
	}
}

// besideRows returns how many characters of an answer are not those of its
// rows.
func besideRows(t *testing.T, raw json.RawMessage) int {
	t.Helper()
	at := bytes.Index(raw, []byte(`"rows":[`))
	if at < 0 {
		t.Fatalf("the answer has no rows: %.200q", raw)
	}
	return utf8.RuneCount(raw[:at]) + len(`"rows":[]}`)
}

// filterAgain filters an answer as Toolset.Call does.
func filterAgain(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	out, err := secretfilter.JSON(raw, secretfilter.Options{ToolOutput: true, Identifiers: Identifiers()})
	if err != nil {
		t.Fatalf("filter the answer again: %v", err)
	}
	return string(out)
}

// rawRows returns rows as New Relic gives them.
func rawRows(rows ...string) []json.RawMessage {
	out := make([]json.RawMessage, len(rows))
	for i, r := range rows {
		out[i] = json.RawMessage(r)
	}
	return out
}

// ptr returns a pointer to v.
func ptr[T any](v T) *T { return &v }
