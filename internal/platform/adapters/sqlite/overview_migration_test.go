package sqlite

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
)

// overviewMigration is the migration under test (ADR 0031 decision 13).
const overviewMigration = "0015_overview.sql"

// indexColumns returns the columns of index name, in order; none when
// there is no such index.
func indexColumns(t *testing.T, db *DB, name string) []string {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(), "SELECT name FROM pragma_index_info(?) ORDER BY seqno", name)
	if err != nil {
		t.Fatalf("index_info %s: %v", name, err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			t.Fatalf("index_info %s: %v", name, err)
		}
		out = append(out, column)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("index_info %s: %v", name, err)
	}
	return out
}

func TestOverviewMigration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old, err := Open(t.Context(), Options{Dir: dir, Migrations: migrationsBefore(t, overviewMigration),
		Clock: fixedClock{testNow}, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("Open at version 14: %v", err)
	}
	if got := userVersion(t, old); got != 14 {
		t.Fatalf("user_version = %d, want 14", got)
	}
	// Events and findings to carry across the migration.
	mustExec(t, old, "INSERT INTO projects (id, name, builtin, created_at, updated_at) VALUES (2, 'storefront', 0, 1, 1)")
	mustExec(t, old, `INSERT INTO investigations
		(id, project_id, source, dedupe_key, severity, title, incident_ref, opened_at, last_event_at)
		VALUES (1, 2, 'newrelic', ?, 'high', 'A title', '', 1, 3)`, strings.Repeat("0", 64))
	for at, state := range []string{"firing", "firing", "resolved"} {
		mustExec(t, old, `INSERT INTO alert_events (investigation_id, state, severity, received_at, payload)
			VALUES (1, ?, 'high', ?, '{}')`, state, at+1)
	}
	mustExec(t, old, `INSERT INTO cve_scans (id, job_id, started_at, finished_at, outcome, projects, packages, advisories,
		new_count, resolved_count) VALUES (1, 10, 1, 2, 'ok', 1, 1, 1, 2, 0)`)
	mustExec(t, old, insertFinding, findingArgs(map[string]any{})...)
	mustExec(t, old, insertFinding, findingArgs(map[string]any{
		"id": 2, "advisory_id": "GHSA-dddd-eeee-ffff", "state": "resolved", "resolved_at": 5,
	})...)
	mustClose(t, old)

	db := openEmbedded(t, dir)
	if got, want := userVersion(t, db), latestVersion(t); got != want {
		t.Errorf("user_version = %d, want %d", got, want)
	}
	for query, want := range map[string]int{
		"SELECT count(*) FROM alert_events WHERE payload = '{}'": 3,
		"SELECT count(*) FROM cve_findings":                      2,
		// Each index holds the rows stored before it.
		"SELECT count(*) FROM alert_events INDEXED BY alert_events_firing WHERE state = 'firing'": 2,
		"SELECT count(*) FROM cve_findings INDEXED BY cve_findings_new WHERE new_scan_id = 1":     2,
	} {
		if got := countRows(t, db, query); got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
	for name, want := range map[string][]string{
		"alert_events_firing": {"received_at", "investigation_id"},
		"cve_findings_new":    {"new_scan_id", "state", "severity"},
	} {
		if got := indexColumns(t, db, name); !slices.Equal(got, want) {
			t.Errorf("index %s has columns %q, want %q", name, got, want)
		}
	}
	if n := foreignKeyProblems(t, db); n != 0 {
		t.Errorf("foreign_key_check has %d rows, want 0", n)
	}
}
