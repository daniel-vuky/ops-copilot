package investigator

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/daniel-vuky/ops-copilot/internal/nrtools"
)

// repeatTimesNote is in the description of the lookups over a time. Their
// times default to now, so the next page of an answer is only the rest of it
// when the times of the answer are given again (ADR 0022 decision 4).
const repeatTimesNote = " To read on, pass the since and until of the answer again with offset set to its next_offset."

// The input schemas of the New Relic tools, with the inputs of ADR 0022
// decisions 3 and 4. The types below decode them. What a value may be is
// checked by nrtools, which answers a text that says what is wrong.
const (
	newRelicNRQLSchema = `{
  "type": "object",
  "properties": {
    "query": {
      "type": "string",
      "description": "one NRQL query of at most 4,000 bytes that starts with SELECT, FROM, SHOW or WITH"
    },
    "offset": {
      "type": "integer", "minimum": 0,
      "description": "the first row to return, from next_offset of the previous answer to the same query; 0 when left out"
    }
  },
  "required": ["query"],
  "additionalProperties": false
}`
	newRelicEntitiesSchema = `{
  "type": "object",
  "properties": {
    "name": {
      "type": "string",
      "description": "a part of the entity's name, at most 200 bytes, with no quote, backtick or backslash"
    },
    "guid": {
      "type": "string",
      "description": "the GUID of one entity"
    },
    "offset": {
      "type": "integer", "minimum": 0,
      "description": "the first entity to return, from next_offset of the previous answer; 0 when left out"
    }
  },
  "additionalProperties": false
}`
	newRelicDeploymentsSchema = `{
  "type": "object",
  "properties": {
    "entity_guid": {
      "type": "string",
      "description": "the GUID of one entity, from newrelic_entities; every entity when left out"
    },
    "since": {
      "type": "string",
      "description": "the start as an RFC 3339 time, such as 2026-01-31T09:00:00Z, at most 31 days before until; 24 hours before until when left out"
    },
    "until": {
      "type": "string",
      "description": "the end as an RFC 3339 time; now when left out"
    },
    "offset": {
      "type": "integer", "minimum": 0,
      "description": "the first row to return, from next_offset of the previous answer for the same times; 0 when left out"
    }
  },
  "additionalProperties": false
}`
	newRelicIncidentsSchema = `{
  "type": "object",
  "properties": {
    "entity_guid": {
      "type": "string",
      "description": "the GUID of one entity, from newrelic_entities; every entity when left out"
    },
    "incident_id": {
      "type": "string",
      "description": "the incidentId of one incident, from an earlier answer; never the issue id of an alert"
    },
    "since": {
      "type": "string",
      "description": "the start as an RFC 3339 time, such as 2026-01-31T09:00:00Z, at most 31 days before until; 24 hours before until when left out"
    },
    "until": {
      "type": "string",
      "description": "the end as an RFC 3339 time; now when left out"
    },
    "offset": {
      "type": "integer", "minimum": 0,
      "description": "the first row to return, from next_offset of the previous answer for the same times; 0 when left out"
    }
  },
  "additionalProperties": false
}`
)

// newRelicNRQLArgs are the arguments of newrelic_nrql.
type newRelicNRQLArgs struct {
	Query  string `json:"query"`
	Offset *int   `json:"offset"`
}

// newRelicEntitiesArgs are the arguments of newrelic_entities.
type newRelicEntitiesArgs struct {
	Name   *string `json:"name"`
	GUID   *string `json:"guid"`
	Offset *int    `json:"offset"`
}

// newRelicDeploymentsArgs are the arguments of newrelic_deployments.
type newRelicDeploymentsArgs struct {
	EntityGUID *string `json:"entity_guid"`
	Since      *string `json:"since"`
	Until      *string `json:"until"`
	Offset     *int    `json:"offset"`
}

// newRelicIncidentsArgs are the arguments of newrelic_incidents.
type newRelicIncidentsArgs struct {
	EntityGUID *string `json:"entity_guid"`
	IncidentID *string `json:"incident_id"`
	Since      *string `json:"since"`
	Until      *string `json:"until"`
	Offset     *int    `json:"offset"`
}

// NewRelicTools returns the investigator's newrelic_nrql, newrelic_entities,
// newrelic_deployments and newrelic_incidents over t (ADR 0022 decision 1).
// Each has a budget of nrtools.CallTimeout, which is also what bounds the
// request to New Relic, and answers the JSON document t gives. What nrtools
// says to Claude is a *UserError, with the same text; every other error is
// passed on, so a failure of the secret filter in t still drops the result
// (ADR 0021 decision 3) and the log names the type of a fault (ADR 0022
// decision 7).
func NewRelicTools(t *nrtools.Tools) []Tool {
	return []Tool{
		{
			Name:  "newrelic_nrql",
			Title: "Query New Relic",
			Description: "Run one read-only NRQL query on the New Relic account. It takes NRQL only and does " +
				"not accept GraphQL. A query without LIMIT, except SHOW, gets LIMIT 100. The answer holds the " +
				"rows, and messages of New Relic when there are any; a last message of … says that the list " +
				"is not whole. When more rows follow, pass its next_offset as offset with the same query. " +
				"Each page runs the query again, so fix the times with absolute SINCE and UNTIL before " +
				"paging. With AS in the query, trace ids and entity GUIDs may be masked too." + maskedNote,
			InputSchema: json.RawMessage(newRelicNRQLSchema),
			Identifiers: nrtools.Identifiers(),
			Timeout:     nrtools.CallTimeout,
			Call: func(ctx context.Context, _ RunInfo, raw json.RawMessage) (Result, error) {
				var args newRelicNRQLArgs
				if err := DecodeArgs(raw, &args, "query"); err != nil {
					return Result{}, err
				}
				return newRelicResult(t.NRQL(ctx, nrtools.NRQLInput{Query: args.Query, Offset: args.Offset}))
			},
		},
		{
			Name:  "newrelic_entities",
			Title: "Find New Relic entities",
			Description: "Find the applications, hosts and other entities of the New Relic account by a part " +
				"of their name, or one by its GUID: give exactly one of name and guid. Each row has the GUID " +
				"that the other New Relic tools take, the name, the type, the domain, whether the entity " +
				"reports, and its alert severity. When more rows follow, pass the next_offset of the answer " +
				"as offset with the same name." + maskedNote,
			InputSchema: json.RawMessage(newRelicEntitiesSchema),
			Identifiers: nrtools.Identifiers(),
			Timeout:     nrtools.CallTimeout,
			Call: func(ctx context.Context, _ RunInfo, raw json.RawMessage) (Result, error) {
				var args newRelicEntitiesArgs
				if err := DecodeArgs(raw, &args); err != nil {
					return Result{}, err
				}
				return newRelicResult(t.Entities(ctx, nrtools.EntitiesInput{
					Name: args.Name, GUID: args.GUID, Offset: args.Offset,
				}))
			},
		},
		{
			Name:  "newrelic_deployments",
			Title: "List New Relic deployments",
			Description: "List the deployments New Relic recorded in a time, of one entity or of all: time, " +
				"entity, version, commit, description, changelog and link. It reads at most 100, over at most " +
				"31 days, and the last 24 hours when no time is given." + repeatTimesNote + maskedNote,
			InputSchema: json.RawMessage(newRelicDeploymentsSchema),
			Identifiers: nrtools.Identifiers(),
			Timeout:     nrtools.CallTimeout,
			Call: func(ctx context.Context, _ RunInfo, raw json.RawMessage) (Result, error) {
				var args newRelicDeploymentsArgs
				if err := DecodeArgs(raw, &args); err != nil {
					return Result{}, err
				}
				return newRelicResult(t.Deployments(ctx, nrtools.DeploymentsInput{
					EntityGUID: args.EntityGUID, Since: args.Since, Until: args.Until, Offset: args.Offset,
				}))
			},
		},
		{
			Name:  "newrelic_incidents",
			Title: "List New Relic incidents",
			Description: "List the open and close events of New Relic alert incidents in a time, of one " +
				"entity, of one incident or of all: time, incident id, title, priority, condition, policy, " +
				"entity, query, threshold and close cause. The id in an alert is an issue id, not an incident " +
				"id, so start from the entity and the time of the alert. It reads at most 100 events, over at " +
				"most 31 days, and the last 24 hours when no time is given." + repeatTimesNote + maskedNote,
			InputSchema: json.RawMessage(newRelicIncidentsSchema),
			Identifiers: nrtools.Identifiers(),
			Timeout:     nrtools.CallTimeout,
			Call: func(ctx context.Context, _ RunInfo, raw json.RawMessage) (Result, error) {
				var args newRelicIncidentsArgs
				if err := DecodeArgs(raw, &args); err != nil {
					return Result{}, err
				}
				return newRelicResult(t.Incidents(ctx, nrtools.IncidentsInput{
					EntityGUID: args.EntityGUID, IncidentID: args.IncidentID,
					Since: args.Since, Until: args.Until, Offset: args.Offset,
				}))
			},
		},
	}
}

// newRelicResult turns what nrtools.Tools answers into what a tool answers.
func newRelicResult(raw json.RawMessage, err error) (Result, error) {
	var userErr *nrtools.UserError
	switch {
	case err == nil:
		return JSONResult(raw), nil
	case filterFailed(err): // first, so it also wins over a *UserError beside it
		return Result{}, err
	case errors.As(err, &userErr):
		return Result{}, &UserError{Text: userErr.Text}
	default:
		return Result{}, err
	}
}
