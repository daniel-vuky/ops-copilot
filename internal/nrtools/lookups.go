package nrtools

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// Limits of the lookups (ADR 0022 decision 4).
const (
	// maxNameBytes is the longest part of an entity's name to search for.
	maxNameBytes = 200
	// defaultSpan is how far before until a lookup starts without since.
	defaultSpan = 24 * time.Hour
	// maxSpan is the longest time between since and until.
	maxSpan = 31 * 24 * time.Hour
	// lookupRows is the LIMIT of the templates below.
	lookupRows = 100
	// entityPage is how many matches the first page of a search holds.
	entityPage = 200
)

// The fixed texts that refuse an input of a lookup. None repeats the value.
const (
	textNameOrGUID    = "Give exactly one of name and guid"
	textBadName       = "name must be 1 to 200 bytes of text, not blank, with no quote, backtick, backslash or control character"
	textBadGUID       = "An entity GUID is 1 to 512 letters, digits or characters of +/=_-"
	textBadIncidentID = "incident_id must be 1 to 64 letters, digits or hyphens"
	textBadTime       = "since and until must be RFC 3339 times, such as 2026-01-31T09:00:00Z"
	textTimeOrder     = "since must be before until; until is now when it is left out"
	textTimeSpan      = "since and until may be at most 31 days apart; until is now when it is left out"
)

// The patterns of the ids that go into a template (ADR 0022 decision 4). No
// character of them can end a string.
var (
	guidPattern       = regexp.MustCompile(`\A[A-Za-z0-9+/=_-]{1,512}\z`)
	incidentIDPattern = regexp.MustCompile(`\A[A-Za-z0-9-]{1,64}\z`)
)

// The fixed parts of the lookups' NRQL (ADR 0022 decision 4). The AS is the
// binary's own, so it does not take the identifier exemption away (decision
// 6).
const (
	deploymentsHead = "SELECT timestamp, eventType() AS 'event_type', entity.guid, entity.name, version, commit, " +
		"description, shortDescription, changelog, deepLink, deploymentType " +
		"FROM ChangeTrackingEvent, Deployment " +
		"WHERE (eventType() = 'Deployment' OR (eventType() = 'ChangeTrackingEvent' AND category = 'Deployment'))"
	incidentsHead = "SELECT timestamp, event, incidentId, title, priority, conditionName, conditionId, " +
		"policyName, policyId, entity.guid, entity.name, entity.type, targetName, nrqlQuery, operator, threshold, " +
		"thresholdDuration, thresholdOccurrences, evaluationType, openTime, closeTime, closeCause, muted, description " +
		"FROM NrAiIncident"
)

// span is the time a lookup reads, in epoch milliseconds. New Relic gets
// milliseconds and the answer shows them, so the times of an answer asked
// again are the same question.
type span struct{ since, until int64 }

// newSpan checks the times of a lookup and fills in the ones left out: until
// is now, and since is 24 hours before until (ADR 0022 decision 4).
func newSpan(since, until *string, now time.Time) (span, error) {
	s := span{until: now.UnixMilli()}
	var err error
	if until != nil {
		if s.until, err = parseMillis(*until); err != nil {
			return span{}, err
		}
	}
	s.since = s.until - defaultSpan.Milliseconds()
	if since != nil {
		if s.since, err = parseMillis(*since); err != nil {
			return span{}, err
		}
	}
	switch {
	case s.since >= s.until:
		return span{}, &UserError{Text: textTimeOrder}
	case s.until-s.since > maxSpan.Milliseconds():
		return span{}, &UserError{Text: textTimeSpan}
	}
	return s, nil
}

// parseMillis reads an RFC 3339 time as epoch milliseconds.
func parseMillis(s string) (int64, error) {
	if !timePattern.MatchString(s) {
		return 0, &UserError{Text: textBadTime}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0, &UserError{Text: textBadTime} // the cause quotes s
	}
	return t.UnixMilli(), nil
}

// timePattern is the form of an RFC 3339 time. time.Parse checks the numbers,
// but alone it also takes an hour of one digit and a comma for the point.
var timePattern = regexp.MustCompile(`\A\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)\z`)

// formatMillis writes epoch milliseconds as an RFC 3339 time in UTC, with as
// many decimals as it needs.
func formatMillis(ms int64) string {
	return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
}

// tail ends a template.
func (s span) tail() string {
	return " SINCE " + strconv.FormatInt(s.since, 10) +
		" UNTIL " + strconv.FormatInt(s.until, 10) +
		" LIMIT " + strconv.Itoa(lookupRows)
}

// deploymentsNRQL returns the query of newrelic_deployments, of one entity
// when guid is given.
func deploymentsNRQL(guid *string, s span) (string, error) {
	query := deploymentsHead
	if guid != nil {
		condition, err := guidCondition(*guid)
		if err != nil {
			return "", err
		}
		query += " AND " + condition
	}
	return query + s.tail(), nil
}

// incidentsNRQL returns the query of newrelic_incidents with the conditions
// that are given.
func incidentsNRQL(guid, incidentID *string, s span) (string, error) {
	var conditions []string
	if guid != nil {
		condition, err := guidCondition(*guid)
		if err != nil {
			return "", err
		}
		conditions = append(conditions, condition)
	}
	if incidentID != nil {
		if !incidentIDPattern.MatchString(*incidentID) {
			return "", &UserError{Text: textBadIncidentID}
		}
		conditions = append(conditions, "incidentId = '"+*incidentID+"'")
	}
	query := incidentsHead
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	return query + s.tail(), nil
}

// guidCondition returns the NRQL condition for the entity guid.
func guidCondition(guid string) (string, error) {
	if !guidPattern.MatchString(guid) {
		return "", &UserError{Text: textBadGUID}
	}
	return "entity.guid = '" + guid + "'", nil
}

// entitySearch returns the search text of newrelic_entities, limited to the
// account, for exactly one of name and guid.
func entitySearch(accountID int64, name, guid *string) (string, error) {
	account := "accountId = " + strconv.FormatInt(accountID, 10)
	switch {
	case (name == nil) == (guid == nil):
		return "", &UserError{Text: textNameOrGUID}
	case name != nil:
		if !validName(*name) {
			return "", &UserError{Text: textBadName}
		}
		return account + " AND name LIKE '" + *name + "'", nil
	case !guidPattern.MatchString(*guid):
		return "", &UserError{Text: textBadGUID}
	}
	return account + " AND id = '" + *guid + "'", nil
}

// validName reports whether name may stand in a string of the search text.
// New Relic documents no escape there, so a quote or a backslash is refused
// (ADR 0022 decision 4).
func validName(name string) bool {
	if len(name) > maxNameBytes || strings.TrimSpace(name) == "" || !utf8.ValidString(name) {
		return false
	}
	return !strings.ContainsFunc(name, func(r rune) bool {
		return r == '\'' || r == '"' || r == '`' || r == '\\' || unicode.IsControl(r)
	})
}

// entityRows returns the entities of the account as rows. An entity of
// another account is left out (ADR 0022 decision 4).
func entityRows(entities []Entity, accountID int64) []json.RawMessage {
	var rows []json.RawMessage
	for _, e := range entities {
		if e.AccountID == accountID {
			rows = append(rows, entityRow(e))
		}
	}
	return rows
}

// entityRow returns the JSON object of e, not filtered yet, without the
// members New Relic left empty.
func entityRow(e Entity) json.RawMessage {
	row := []byte{'{'}
	member := func(key string) {
		if len(row) > 1 {
			row = append(row, ',')
		}
		row = secretfilter.AppendJSONString(row, key)
		row = append(row, ':')
	}
	text := func(key, value string) {
		if value != "" {
			member(key)
			row = secretfilter.AppendJSONString(row, value)
		}
	}
	text("guid", e.GUID)
	text("name", e.Name)
	text("entity_type", e.EntityType)
	text("domain", e.Domain)
	text("type", e.Type)
	if e.Reporting != nil {
		member("reporting")
		row = strconv.AppendBool(row, *e.Reporting)
	}
	text("alert_severity", e.AlertSeverity)
	return append(row, '}')
}
