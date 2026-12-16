package nerdgraph

import (
	"encoding/json"

	"github.com/daniel-vuky/ops-copilot/internal/nrtools"
)

// What New Relic puts in an entry of errors (ADR 0022 decision 7).
const (
	codeBadKey   = "BAD_API_KEY"
	classTimeout = "TIMEOUT"
	// pathNRQL is the field of nrqlDocument whose errors are the query's.
	pathNRQL = "nrql"
)

// envelope is a GraphQL answer. Data is decoded only once Errors is judged.
type envelope struct {
	Data   json.RawMessage `json:"data"`
	Errors []graphqlError  `json:"errors"`
}

// graphqlError is one entry of errors. An element of Path is a field's name or
// a number, the index in a list.
type graphqlError struct {
	Message    string `json:"message"`
	Path       []any  `json:"path"`
	Extensions struct {
		ErrorClass string `json:"errorClass"`
		ErrorCode  string `json:"error_code"`
	} `json:"extensions"`
}

// ofQuery reports whether e's path leads to the nrql field.
func (e graphqlError) ofQuery() bool {
	for _, p := range e.Path {
		if p == pathNRQL {
			return true
		}
	}
	return false
}

// decodeEnvelope returns the data of a GraphQL answer without errors. Data
// beside errors is not used.
func decodeEnvelope(raw []byte) (json.RawMessage, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		// err may quote the answer: keep none of it.
		return nil, &nrtools.AnswerError{}
	}
	if len(env.Errors) > 0 {
		return nil, judge(env.Errors)
	}
	return env.Data, nil
}

// judge turns the entries of errors, at least one, into one error (ADR 0022
// decision 7): a refused key first, then the query's own errors when there is
// no other, else a bad answer.
func judge(errs []graphqlError) error {
	ofQuery, timeout := true, false
	for _, e := range errs {
		if e.Extensions.ErrorCode == codeBadKey {
			return &nrtools.KeyError{}
		}
		ofQuery = ofQuery && e.ofQuery()
		timeout = timeout || e.Extensions.ErrorClass == classTimeout
	}
	switch {
	case !ofQuery:
		return &nrtools.AnswerError{}
	case timeout:
		return &nrtools.QueryTimeoutError{}
	default:
		return &nrtools.QueryError{Message: errs[0].Message}
	}
}

// decodeNRQL reads the data of nrqlDocument. Rows stay as New Relic wrote
// them, so a number keeps its digits; only the results are required.
func decodeNRQL(data json.RawMessage) (nrtools.NRQLResult, error) {
	var d struct {
		Actor struct {
			Account struct {
				NRQL struct {
					Results  []json.RawMessage `json:"results"`
					Metadata struct {
						Messages   []string `json:"messages"`
						TimeWindow struct {
							Begin int64 `json:"begin"`
							End   int64 `json:"end"`
						} `json:"timeWindow"`
					} `json:"metadata"`
				} `json:"nrql"`
			} `json:"account"`
		} `json:"actor"`
	}
	// A null or missing member on the way leaves the results nil; an empty
	// list does not.
	if err := json.Unmarshal(data, &d); err != nil || d.Actor.Account.NRQL.Results == nil {
		return nrtools.NRQLResult{}, &nrtools.AnswerError{}
	}
	r := d.Actor.Account.NRQL
	return nrtools.NRQLResult{
		Rows:     r.Results,
		Messages: r.Metadata.Messages,
		Begin:    r.Metadata.TimeWindow.Begin,
		End:      r.Metadata.TimeWindow.End,
	}, nil
}

// decodeEntities reads the data of entityDocument. The count and the list are
// required: without the count nobody could tell that more entities match.
func decodeEntities(data json.RawMessage) (nrtools.EntityPage, error) {
	var d struct {
		Actor struct {
			EntitySearch struct {
				Count   *int `json:"count"`
				Results struct {
					Entities []entity `json:"entities"`
				} `json:"results"`
			} `json:"entitySearch"`
		} `json:"actor"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return nrtools.EntityPage{}, &nrtools.AnswerError{}
	}
	s := d.Actor.EntitySearch
	if s.Count == nil || s.Results.Entities == nil {
		return nrtools.EntityPage{}, &nrtools.AnswerError{}
	}
	page := nrtools.EntityPage{Count: *s.Count, Entities: make([]nrtools.Entity, len(s.Results.Entities))}
	for i, e := range s.Results.Entities {
		page.Entities[i] = nrtools.Entity(e)
	}
	return page, nil
}

// entity is an entity as entityDocument asks for it. Its fields are those of
// nrtools.Entity, in the same order, so one converts to the other.
type entity struct {
	GUID          string `json:"guid"`
	Name          string `json:"name"`
	EntityType    string `json:"entityType"`
	Domain        string `json:"domain"`
	Type          string `json:"type"`
	AlertSeverity string `json:"alertSeverity"`
	AccountID     int64  `json:"accountId"`
	Reporting     *bool  `json:"reporting"`
}
