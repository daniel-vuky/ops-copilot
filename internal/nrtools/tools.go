package nrtools

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
)

// The timeout of NRQL at New Relic (ADR 0022 decision 2).
const (
	// maxNRQLTimeout is the longest, and the one of a call with no deadline.
	maxNRQLTimeout = 25 * time.Second
	// minNRQLTimeout is the shortest. With less no request is sent.
	minNRQLTimeout = 5 * time.Second
	// answerReserve is kept of the call's budget for everything else.
	answerReserve = 3 * time.Second
)

// The notes of an answer (ADR 0022 decisions 3, 4 and 6).
const (
	noteLimit        = "The query had no LIMIT, so LIMIT 100 was added"
	noteRenames      = "Trace ids and entity GUIDs may be masked because the query holds AS; ask again without AS to see them"
	noteManyRows     = "100 rows were found, the most one lookup reads, so more may exist; narrow it to one entity or a shorter time"
	noteManyEntities = "More than 200 entities match and only the first 200 were read; search for a longer part of the name"
)

// The fixed texts of the other errors Claude can act on (ADR 0022 decisions 2
// and 7).
const (
	textBadOffset = "offset must be 0 or more"
	textBusy      = "The server is busy; try again"
	// textQueryRefused is followed by what New Relic said.
	textQueryRefused = "New Relic refused the query: "
	textQueryTimeout = "New Relic took too long to answer; ask for a shorter time or for less"
	textRateLimit    = "New Relic is limiting requests; wait a little, then try again"
	textAnswerLarge  = "The answer of New Relic is too large; narrow the query"
)

// Tools asks New Relic the four questions of an investigation (ADR 0022
// decisions 3 to 7). It is safe for concurrent use when its API and its clock
// are. It logs nothing.
//
// Each method answers one JSON document that holds only filtered text. Its
// error is a *UserError, whose text is not filtered yet but for what New
// Relic said of a query; or it wraps the secret filter's; or it is the API's
// or the context's as it came. No error comes with an answer.
type Tools struct {
	api       API
	accountID int64
	clock     clock.Clock
}

// New returns the tools over api, which reads the account accountID. Entities
// of any other account are left out (ADR 0022 decision 4).
func New(api API, accountID int64, clk clock.Clock) *Tools {
	return &Tools{api: api, accountID: accountID, clock: clk}
}

// Identifiers returns the identifier fields of every tool, whose values skip
// the filter's entropy rule (ADR 0022 decision 6). The caller may change the
// slice.
func Identifiers() []string {
	return []string{"traceId", "trace.id", "guid", "entityGuid", "entity.guid"}
}

// NRQLInput is the input of newrelic_nrql (ADR 0022 decision 3).
type NRQLInput struct {
	Query string
	// Offset is the first row to show, nil for 0. It counts the rows of the
	// same question asked again, as in every input below.
	Offset *int
}

// EntitiesInput is the input of newrelic_entities: a part of the name or a
// GUID, exactly one (ADR 0022 decision 4).
type EntitiesInput struct {
	Name, GUID *string
	Offset     *int
}

// DeploymentsInput is the input of newrelic_deployments (ADR 0022 decision
// 4). Since and Until are RFC 3339 times: nil means 24 hours before Until,
// and now.
type DeploymentsInput struct {
	EntityGUID, Since, Until *string
	Offset                   *int
}

// IncidentsInput is the input of newrelic_incidents (ADR 0022 decision 4).
// Since and Until are those of DeploymentsInput.
type IncidentsInput struct {
	EntityGUID, IncidentID, Since, Until *string
	Offset                               *int
}

// NRQL runs a query that passes the rules of ADR 0022 decision 3. When the
// query holds the word AS, the rows are filtered without the identifier
// exemption (decision 6).
func (t *Tools) NRQL(ctx context.Context, in NRQLInput) (json.RawMessage, error) {
	query, err := prepareNRQL(in.Query)
	if err != nil {
		return nil, err
	}
	offset, err := rowOffset(in.Offset)
	if err != nil {
		return nil, err
	}
	result, err := t.run(ctx, query.text)
	if err != nil {
		return nil, err
	}
	a := answer{messages: result.Messages, rows: result.Rows, offset: offset, identifiers: Identifiers()}
	if result.Begin != 0 {
		a.since = formatMillis(result.Begin)
	}
	if result.End != 0 {
		a.until = formatMillis(result.End)
	}
	if query.limitAdded {
		a.notes = append(a.notes, noteLimit)
	}
	if query.renames {
		a.identifiers = nil
		a.notes = append(a.notes, noteRenames)
	}
	return a.encode(ctx)
}

// Entities searches the entities of the account (ADR 0022 decision 4).
func (t *Tools) Entities(ctx context.Context, in EntitiesInput) (json.RawMessage, error) {
	search, err := entitySearch(t.accountID, in.Name, in.GUID)
	if err != nil {
		return nil, err
	}
	offset, err := rowOffset(in.Offset)
	if err != nil {
		return nil, err
	}
	page, err := t.api.SearchEntities(ctx, search)
	if err != nil {
		return nil, userError(err)
	}
	a := answer{rows: entityRows(page.Entities, t.accountID), offset: offset, identifiers: Identifiers()}
	if page.Count > entityPage {
		a.notes = []string{noteManyEntities}
	}
	return a.encode(ctx)
}

// Deployments reads the deployments of a time, of one entity or of all (ADR
// 0022 decision 4).
func (t *Tools) Deployments(ctx context.Context, in DeploymentsInput) (json.RawMessage, error) {
	s, err := newSpan(in.Since, in.Until, t.clock.Now())
	if err != nil {
		return nil, err
	}
	query, err := deploymentsNRQL(in.EntityGUID, s)
	if err != nil {
		return nil, err
	}
	return t.lookup(ctx, query, s, in.Offset)
}

// Incidents reads the open and close events of alert incidents of a time, of
// one entity, one incident or all (ADR 0022 decision 4).
func (t *Tools) Incidents(ctx context.Context, in IncidentsInput) (json.RawMessage, error) {
	s, err := newSpan(in.Since, in.Until, t.clock.Now())
	if err != nil {
		return nil, err
	}
	query, err := incidentsNRQL(in.EntityGUID, in.IncidentID, s)
	if err != nil {
		return nil, err
	}
	return t.lookup(ctx, query, s, in.Offset)
}

// lookup runs the NRQL of a template and answers its rows with the span they
// were read for.
func (t *Tools) lookup(ctx context.Context, query string, s span, from *int) (json.RawMessage, error) {
	offset, err := rowOffset(from)
	if err != nil {
		return nil, err
	}
	result, err := t.run(ctx, query)
	if err != nil {
		return nil, err
	}
	a := answer{
		since: formatMillis(s.since), until: formatMillis(s.until),
		rows: result.Rows, offset: offset, identifiers: Identifiers(),
	}
	if len(result.Rows) >= lookupRows {
		a.notes = []string{noteManyRows}
	}
	return a.encode(ctx)
}

// run sends query with the timeout the call's budget leaves, or sends nothing
// and says that the server is busy when that is too short (ADR 0022 decision
// 2).
func (t *Tools) run(ctx context.Context, query string) (NRQLResult, error) {
	timeout := maxNRQLTimeout
	if deadline, ok := ctx.Deadline(); ok {
		// The deadline is the system's, so t.clock has no part in this.
		if timeout, ok = nrqlTimeout(time.Until(deadline)); !ok {
			return NRQLResult{}, &UserError{Text: textBusy}
		}
	}
	result, err := t.api.NRQL(ctx, query, timeout)
	if err != nil {
		return NRQLResult{}, userError(err)
	}
	return result, nil
}

// nrqlTimeout returns the timeout of NRQL at New Relic when left is what
// remains of the call's budget: its whole seconds less answerReserve, at most
// maxNRQLTimeout. It is false when that is under minNRQLTimeout (ADR 0022
// decision 2).
func nrqlTimeout(left time.Duration) (time.Duration, bool) {
	if left < minNRQLTimeout+answerReserve {
		return 0, false
	}
	return min(left.Truncate(time.Second)-answerReserve, maxNRQLTimeout), true
}

// rowOffset returns the row to start at, 0 when none is given.
func rowOffset(offset *int) (int, error) {
	switch {
	case offset == nil:
		return 0, nil
	case *offset < 0:
		return 0, &UserError{Text: textBadOffset}
	}
	return *offset, nil
}

// userError returns the error Claude gets for an error of the API: a
// *UserError for what it can act on, else err as it came (ADR 0022 decision
// 7). What New Relic said of a query is filtered whole and then cut (decision
// 3).
func userError(err error) error {
	var (
		refused  *QueryError
		timeout  *QueryTimeoutError
		limited  *RateLimitError
		tooLarge *TooLargeError
	)
	switch {
	case errors.As(err, &refused):
		said, err := filterText(refused.Message)
		if err != nil {
			return err
		}
		said, err = cutFiltered(said, func(string) int { return queryErrorMax })
		if err != nil {
			return err
		}
		return &UserError{Text: textQueryRefused + said}
	case errors.As(err, &timeout):
		return &UserError{Text: textQueryTimeout}
	case errors.As(err, &limited):
		return &UserError{Text: textRateLimit}
	case errors.As(err, &tooLarge):
		return &UserError{Text: textAnswerLarge}
	}
	return err
}
