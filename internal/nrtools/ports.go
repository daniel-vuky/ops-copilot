package nrtools

import (
	"context"
	"encoding/json"
	"time"
)

// CallTimeout is the budget of one call of each tool (ADR 0022 decision 2).
const CallTimeout = 30 * time.Second

// API is New Relic as the tools need it: no method takes a document (ADR
// 0022 decision 2). Its errors are the adapter's error types of this package,
// or the context's.
type API interface {
	// NRQL runs query on the configured account with timeout at New Relic:
	// a whole number of seconds from 5 to 25. The adapter sends
	// int(timeout / time.Second) and does not check it again.
	NRQL(ctx context.Context, query string, timeout time.Duration) (NRQLResult, error)
	// SearchEntities returns the first page (at most 200) for a search text.
	SearchEntities(ctx context.Context, search string) (EntityPage, error)
}

// NRQLResult is New Relic's answer to a query (ADR 0022 decision 2). Nothing
// in it is filtered yet.
type NRQLResult struct {
	Rows       []json.RawMessage // in New Relic's order
	Messages   []string
	Begin, End int64 // epoch milliseconds, 0 when absent
}

// EntityPage is the first page of an entity search (ADR 0022 decision 4).
type EntityPage struct {
	Count    int // matches in all, not only on this page
	Entities []Entity
}

// Entity is one entity of a search, of any account the key can read (ADR
// 0022 decision 4). Nothing in it is filtered yet.
type Entity struct {
	GUID, Name, EntityType, Domain, Type, AlertSeverity string

	AccountID int64
	Reporting *bool // nil when New Relic does not say
}
