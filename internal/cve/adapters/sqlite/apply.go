package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// findingColumns are the cve_findings columns of a cve.StoredFinding, in
// the order storedRow scans them, on the table aliased f.
const findingColumns = `f.id, f.project_id, f.ecosystem, f.package, f.advisory_id, f.aliases, f.summary, f.severity,
	f.installed, f.guessed, f.source, f.fixed, f.state, f.new_scan_id, f.last_seen_scan_id, f.resolved_at`

// storedFindingsQuery reads every finding for the results Write (ADR 0020
// decision 11.2).
const storedFindingsQuery = `SELECT ` + findingColumns + ` FROM cve_findings AS f ORDER BY f.id`

// The statements of Apply (ADR 0020 decisions 11 and 12, ADR 0018
// decision 7). The multi-row ones are completed by placeholders with at
// most batchSize groups.
const (
	// insertFindingsPrefix inserts open rows first and last seen in this
	// scan; RETURNING gives each row's id by its unique key, since the
	// order of RETURNING rows is not defined.
	insertFindingsPrefix = `INSERT INTO cve_findings (project_id, ecosystem, package, advisory_id, aliases, summary,
	severity, installed, guessed, source, fixed, state, first_seen_at, new_scan_id, last_seen_scan_id, updated_at) VALUES `
	insertFindingsRow    = `(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'open', ?, ?, ?, ?)`
	insertFindingsSuffix = ` RETURNING id, project_id, ecosystem, package, advisory_id`
	// updateFindingSQL refreshes one found row whose values or state
	// change. Its WHERE names the advisory id too, so an update can never
	// re-key a finding (ADR 0020 decision 9). A row reopened from resolved
	// gets state 'open' and resolved_at NULL in this same statement.
	updateFindingSQL = `UPDATE cve_findings SET aliases = ?, summary = ?, severity = ?, installed = ?, guessed = ?,
	source = ?, fixed = ?, state = ?, new_scan_id = ?, last_seen_scan_id = ?,
	resolved_at = CASE WHEN ? THEN NULL ELSE resolved_at END, updated_at = ?
WHERE id = ? AND advisory_id = ?`
	touchPrefix             = `UPDATE cve_findings SET last_seen_scan_id = ? WHERE id IN (`
	deleteFindingCVEsPrefix = `DELETE FROM finding_cves WHERE finding_id IN (`
	insertFindingCVEsPrefix = `INSERT INTO finding_cves (finding_id, cve_id) VALUES `
	// resolveSQL resolves every open row this scan did not see, with one
	// statement on the cve_findings_state index (ADR 0020 decision 11.2).
	resolveSQL = `UPDATE cve_findings SET state = 'resolved', resolved_at = ?, updated_at = ?
WHERE state = 'open' AND last_seen_scan_id <> ?`
	scanCountsSQL = `UPDATE cve_scans SET new_count = ?, resolved_count = ? WHERE id = ? AND outcome = 'ok'`
)

// insertColumnsPerRow is the number of values insertFindingsRow binds.
const insertColumnsPerRow = 15

// StoredFindings implements cve.Repository: every row, by id, in the
// caller's Write.
func (s *Store) StoredFindings(ctx context.Context) ([]cve.StoredFinding, error) {
	q, err := s.writeTx(ctx)
	if err != nil {
		return nil, fmt.Errorf("cve store: stored findings: %w", err)
	}
	rows, err := q.QueryContext(ctx, storedFindingsQuery)
	if err != nil {
		return nil, fmt.Errorf("cve store: stored findings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []cve.StoredFinding{}
	for rows.Next() {
		var r storedRow
		if err := rows.Scan(r.dest()...); err != nil {
			return nil, fmt.Errorf("cve store: stored findings: %w", err)
		}
		f, err := r.finding()
		if err != nil {
			return nil, fmt.Errorf("cve store: stored findings: %w", err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("cve store: stored findings: %w", err)
	}
	return out, nil
}

// storedRow holds the scanned columns of findingColumns.
type storedRow struct {
	f                             cve.StoredFinding
	eco, aliases, severity, state string
	fixed                         sql.NullString
	resolvedAt                    sql.NullInt64
}

// dest returns the scan destinations of findingColumns.
func (r *storedRow) dest() []any {
	return []any{&r.f.ID, &r.f.ProjectID, &r.eco, &r.f.Package, &r.f.AdvisoryID, &r.aliases, &r.f.Summary,
		&r.severity, &r.f.Installed, &r.f.Guessed, &r.f.Source, &r.fixed, &r.state, &r.f.NewScanID,
		&r.f.LastSeenScanID, &r.resolvedAt}
}

// finding converts the scanned row. An unknown ecosystem, severity or
// state, or aliases that are not a JSON array of strings, fail; the error
// names the row id only.
func (r *storedRow) finding() (cve.StoredFinding, error) {
	f := r.f
	eco, ok := stacks.ParseEcosystem(r.eco)
	if !ok || !eco.Scanned() {
		return cve.StoredFinding{}, fmt.Errorf("finding %d has an unknown ecosystem", f.ID)
	}
	f.Ecosystem = eco
	f.Severity = cve.Severity(r.severity)
	if f.Severity.Rank() == 0 {
		return cve.StoredFinding{}, fmt.Errorf("finding %d has an unknown severity", f.ID)
	}
	f.State = cve.State(r.state)
	if f.State != cve.Open && f.State != cve.Resolved && f.State != cve.Ignored {
		return cve.StoredFinding{}, fmt.Errorf("finding %d has an unknown state", f.ID)
	}
	f.Aliases = []string{}
	if err := json.Unmarshal([]byte(r.aliases), &f.Aliases); err != nil || f.Aliases == nil {
		return cve.StoredFinding{}, fmt.Errorf("finding %d has invalid aliases", f.ID)
	}
	if r.fixed.Valid {
		fixed := r.fixed.String
		f.Fixed = &fixed
	}
	f.ResolvedAt = timeOf(r.resolvedAt)
	return f, nil
}

// Apply implements cve.Repository (ADR 0020 decisions 11 and 12): inserts,
// then single-row updates, then touches, then finding_cves for inserted
// rows and rows with ReplaceCVEs; then one statement resolves every open
// row not seen in scanID, which must resolve len(c.Resolve) rows; then the
// scan's new_count (the sum of c.New) and resolved_count are set.
func (s *Store) Apply(ctx context.Context, scanID int64, at time.Time, c cve.Changes) error {
	if at.IsZero() {
		return errors.New("cve store: apply: at must be set")
	}
	q, err := s.writeTx(ctx)
	if err != nil {
		return fmt.Errorf("cve store: apply: %w", err)
	}
	if err := applyChanges(ctx, q, scanID, at, c); err != nil {
		return fmt.Errorf("cve store: apply: %w", err)
	}
	return nil
}

// findingCVE is one finding_cves row.
type findingCVE struct {
	findingID int64
	cveID     string
}

// applyChanges writes c with q; see Store.Apply.
func applyChanges(ctx context.Context, q platformsqlite.Querier, scanID int64, at time.Time, c cve.Changes) error {
	var cves []findingCVE
	for start := 0; start < len(c.Insert); start += batchSize {
		batch := c.Insert[start:min(start+batchSize, len(c.Insert))]
		inserted, err := insertFindings(ctx, q, scanID, at, batch)
		if err != nil {
			return err
		}
		cves = append(cves, inserted...)
	}

	var replaced []int64
	for _, u := range c.Update {
		if err := updateFinding(ctx, q, scanID, at, u); err != nil {
			return err
		}
		if u.ReplaceCVEs {
			replaced = append(replaced, u.ID)
			for _, id := range cve.CVEIDs(u.AdvisoryID, u.Aliases) {
				cves = append(cves, findingCVE{u.ID, id})
			}
		}
	}

	for start := 0; start < len(c.Touch); start += batchSize {
		batch := c.Touch[start:min(start+batchSize, len(c.Touch))]
		if err := touch(ctx, q, scanID, batch); err != nil {
			return err
		}
	}

	for start := 0; start < len(replaced); start += batchSize {
		batch := replaced[start:min(start+batchSize, len(replaced))]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		if _, err := q.ExecContext(ctx, deleteFindingCVEsPrefix+placeholders(len(batch), "?")+")", args...); err != nil {
			return fmt.Errorf("delete finding_cves: %w", err)
		}
	}
	for start := 0; start < len(cves); start += batchSize {
		batch := cves[start:min(start+batchSize, len(cves))]
		args := make([]any, 0, 2*len(batch))
		for _, fc := range batch {
			args = append(args, fc.findingID, fc.cveID)
		}
		if _, err := q.ExecContext(ctx, insertFindingCVEsPrefix+placeholders(len(batch), "(?, ?)"), args...); err != nil {
			return fmt.Errorf("insert finding_cves: %w", err)
		}
	}

	res, err := q.ExecContext(ctx, resolveSQL, at, at, scanID)
	if err != nil {
		return fmt.Errorf("resolve: %w", err)
	}
	resolved, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("resolve: %w", err)
	}
	if resolved != int64(len(c.Resolve)) {
		return fmt.Errorf("resolve: %d rows resolved, want %d", resolved, len(c.Resolve))
	}

	newCount := 0
	for _, bands := range c.New {
		for _, n := range bands {
			newCount += n
		}
	}
	res, err = q.ExecContext(ctx, scanCountsSQL, newCount, resolved, scanID)
	if err != nil {
		return fmt.Errorf("scan counts: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("scan counts: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("scan counts: scan %d is not an ok scan", scanID)
	}
	return nil
}

// insertKey is a finding's unique key (ADR 0020 decision 9).
type insertKey struct {
	project    int64
	ecosystem  string
	pkg        string
	advisoryID string
}

// insertFindings inserts batch, at most batchSize rows, with one
// statement, and returns the finding_cves rows of the inserted findings.
func insertFindings(ctx context.Context, q platformsqlite.Querier, scanID int64, at time.Time,
	batch []cve.NewFinding,
) (cves []findingCVE, err error) {
	args := make([]any, 0, len(batch)*insertColumnsPerRow)
	index := make(map[insertKey]int, len(batch))
	for i, n := range batch {
		if !n.Ecosystem.Scanned() || n.Severity.Rank() == 0 {
			return nil, errors.New("insert findings: unknown ecosystem or severity")
		}
		aliases, err := aliasesJSON(n.Aliases)
		if err != nil {
			return nil, fmt.Errorf("insert findings: %w", err)
		}
		index[insertKey{n.ProjectID, string(n.Ecosystem), n.Package, n.AdvisoryID}] = i
		args = append(args, n.ProjectID, string(n.Ecosystem), n.Package, n.AdvisoryID, aliases, n.Summary,
			string(n.Severity), n.Installed, n.Guessed, n.Source, nullString(n.Fixed), at, scanID, scanID, at)
	}
	if len(index) != len(batch) {
		return nil, errors.New("insert findings: a finding is listed twice")
	}
	query := insertFindingsPrefix + placeholders(len(batch), insertFindingsRow) + insertFindingsSuffix
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("insert findings: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("insert findings: %w", cerr)
		}
	}()
	seen := 0
	for rows.Next() {
		var (
			id  int64
			key insertKey
		)
		if err := rows.Scan(&id, &key.project, &key.ecosystem, &key.pkg, &key.advisoryID); err != nil {
			return nil, fmt.Errorf("insert findings: %w", err)
		}
		i, ok := index[key]
		if !ok {
			return nil, fmt.Errorf("insert findings: row %d is not one inserted", id)
		}
		seen++
		for _, cveID := range cve.CVEIDs(batch[i].AdvisoryID, batch[i].Aliases) {
			cves = append(cves, findingCVE{id, cveID})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("insert findings: %w", err)
	}
	if seen != len(batch) {
		return nil, fmt.Errorf("insert findings: %d rows returned, want %d", seen, len(batch))
	}
	return cves, nil
}

// updateFinding writes one found row whose values or state change. A
// found row is open or ignored (ADR 0020 decision 12).
func updateFinding(ctx context.Context, q platformsqlite.Querier, scanID int64, at time.Time, u cve.FindingUpdate) error {
	if (u.State != cve.Open && u.State != cve.Ignored) || u.Severity.Rank() == 0 {
		return fmt.Errorf("update finding %d: a found row must be open or ignored, with a known severity", u.ID)
	}
	aliases, err := aliasesJSON(u.Aliases)
	if err != nil {
		return fmt.Errorf("update finding %d: %w", u.ID, err)
	}
	res, err := q.ExecContext(ctx, updateFindingSQL, aliases, u.Summary, string(u.Severity), u.Installed, u.Guessed,
		u.Source, nullString(u.Fixed), string(u.State), u.NewScanID, scanID, u.ClearResolved, at, u.ID, u.AdvisoryID)
	if err != nil {
		return fmt.Errorf("update finding %d: %w", u.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update finding %d: %w", u.ID, err)
	}
	if n != 1 {
		return fmt.Errorf("update finding %d: no row with that id and advisory id", u.ID)
	}
	return nil
}

// touch sets last_seen_scan_id on batch, at most batchSize ids, each of
// which must exist.
func touch(ctx context.Context, q platformsqlite.Querier, scanID int64, batch []int64) error {
	args := make([]any, 0, len(batch)+1)
	args = append(args, scanID)
	for _, id := range batch {
		args = append(args, id)
	}
	res, err := q.ExecContext(ctx, touchPrefix+placeholders(len(batch), "?")+")", args...)
	if err != nil {
		return fmt.Errorf("touch: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("touch: %w", err)
	}
	if n != int64(len(batch)) {
		return fmt.Errorf("touch: %d rows changed, want %d", n, len(batch))
	}
	return nil
}

// aliasesJSON encodes aliases as a JSON array; nil is the empty array.
func aliasesJSON(aliases []string) (string, error) {
	if aliases == nil {
		return "[]", nil
	}
	b, err := json.Marshal(aliases)
	if err != nil {
		return "", errors.New("encode aliases")
	}
	return string(b), nil
}

// nullString binds s, or NULL when nil.
func nullString(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}
