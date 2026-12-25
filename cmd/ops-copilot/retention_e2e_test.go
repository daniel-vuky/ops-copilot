package main

import (
	"database/sql"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/retention"
)

// TestRunAppliesRetention: the first start of the program deletes what is
// older than the default periods, 90 days for investigations and
// notifications and 30 for payloads and credentials, and nothing else, and
// says how much in one line (ADR 0032 §5, §6, §9 and §10).
func TestRunAppliesRetention(t *testing.T) {
	keepDefaultLogger(t)
	dir := t.TempDir()
	findings := seedForRetention(t, dir)

	fixture, err := sql.Open("sqlite", filepath.Join(dir, sqlite.FileName)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	t.Cleanup(func() { _ = fixture.Close() })
	code, stdout, stderr := serveUntilHealthyThen(t, envOf(runRunsEnv(t, dir)), func(*http.Client) {
		// Allowed poll: the job runs on the scheduler's own goroutine.
		deadline := time.Now().Add(20 * time.Second)
		for {
			var done bool
			err := fixture.QueryRowContext(t.Context(),
				"SELECT EXISTS (SELECT 1 FROM jobs WHERE kind = ? AND state = 'succeeded')", retention.KindRetention).Scan(&done)
			if err != nil {
				t.Errorf("read the jobs: %v", err)
				return
			}
			if done {
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("no %s job succeeded within 20s", retention.KindRetention)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
	if code != exitOK {
		t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr)
	}

	for _, tt := range []struct {
		table, query string
		want         []string
	}{
		{"investigations", "SELECT title FROM investigations ORDER BY id", []string{"busy", "89 days", "40 days", "29 days", "fresh"}},
		{
			"alert_events", `SELECT i.title || iif(e.payload IS NULL, '', ' with payload')
				FROM alert_events e LEFT JOIN investigations i ON i.id = e.investigation_id ORDER BY e.id`,
			[]string{"busy", "89 days", "40 days", "29 days with payload", "fresh with payload"},
		},
		{
			"investigation_runs", `SELECT i.title || ' ' || r.state FROM investigation_runs r
				LEFT JOIN investigations i ON i.id = r.investigation_id ORDER BY r.id`,
			[]string{"busy queued", "89 days reported"},
		},
		{
			"investigation_steps", `SELECT i.title FROM investigation_steps s
				LEFT JOIN investigation_runs r ON r.id = s.run_id
				LEFT JOIN investigations i ON i.id = r.investigation_id ORDER BY s.id`,
			[]string{"89 days"},
		},
		{
			"investigation_deliveries", `SELECT n.title FROM investigation_deliveries d
				LEFT JOIN notifications n ON n.id = d.notification_id ORDER BY d.id`,
			[]string{"89 days"},
		},
		{"notifications", "SELECT title FROM notifications ORDER BY id", []string{"89 days", "queue full 89", "test 40"}},
		{
			"notification_sends", `SELECT n.title || ' ' || s.channel FROM notification_sends s
				LEFT JOIN notifications n ON n.id = s.notification_id ORDER BY s.id`,
			[]string{
				"89 days email", "89 days chat", "queue full 89 email", "queue full 89 chat", "test 40 email", "test 40 chat",
			},
		},
		{"oauth_clients", "SELECT name FROM oauth_clients ORDER BY id", []string{"client", "client with nothing left"}},
		{
			"oauth_connections", "SELECT substr(email, 1, instr(email, '@') - 1) FROM oauth_connections ORDER BY id",
			[]string{"expired29", "revoked29", "live"},
		},
		{
			"oauth_tokens", "SELECT trim(substr(CAST(token_hash AS TEXT), 6)) FROM oauth_tokens ORDER BY token_hash",
			[]string{"refresh gone 29", "rotated", "access live"},
		},
		{"api_keys", "SELECT name FROM api_keys ORDER BY id", []string{"expired 29", "revoked 29", "live"}},
		{
			"webhook_tokens", "SELECT substr(created_by, 1, instr(created_by, '@') - 1) FROM webhook_tokens ORDER BY id",
			[]string{"replaced29", "current"},
		},
		{
			"sessions", "SELECT substr(email, 1, instr(email, '@') - 1) FROM sessions ORDER BY expires_at",
			[]string{"expired29", "live"},
		},
		{"cve_findings", "SELECT CAST(id AS TEXT) FROM cve_findings ORDER BY id", findings},
	} {
		if got := retentionRows(t, fixture, tt.query); !slices.Equal(got, tt.want) {
			t.Errorf("%s holds %q, want %q", tt.table, got, tt.want)
		}
	}

	logs := stdout.String()
	lines := runLines(t, logs, "retention: deleted")
	if len(lines) != 1 {
		t.Fatalf("%d lines %q, want 1", len(lines), "retention: deleted")
	}
	line := lines[0]
	if ms, ok := line["duration_ms"].(float64); !ok || ms < 0 {
		t.Errorf("duration_ms = %v, want a number", line["duration_ms"])
	}
	// The whole line, so it holds nothing else; what a cascade took is in
	// no count.
	if want := map[string]any{
		"time": line["time"], "level": "INFO", "msg": "retention: deleted", "duration_ms": line["duration_ms"],
		"payloads": 4.0, "investigations": 1.0, "notifications": 1.0, "oauth_connections": 2.0,
		"oauth_tokens": 2.0, "api_keys": 2.0, "webhook_tokens": 1.0, "sessions": 1.0,
	}; !maps.Equal(line, want) {
		t.Errorf("line = %v, want %v", line, want)
	}
	wantNoErrorLine(t, logs)
	assertLogOmits(t, logs, map[string]string{"title": retentionMark, "email": retentionDomain})
}

// seedForRetention opens the store in dir, stores rows on both sides of
// each default period and closes it. It returns the ids of the CVE
// findings.
func seedForRetention(t *testing.T, dir string) (findings []string) {
	t.Helper()
	db, err := sqlite.Open(t.Context(), sqlite.Options{Dir: dir, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()
	seedRetention(t, db, time.Now(), func(s *retentionSeed) {
		s.investigations()
		s.notification(notify.KindQueueFull, "queue full 91", 91)
		s.notification(notify.KindQueueFull, "queue full 89", 89)
		s.notification(notify.KindTest, "test 40", 40)
		s.oauth()
		s.credentials()
		findings = s.findings()
	})
	return findings
}

// investigations stores an old investigation with all it can own, an old
// one still at work, and younger ones.
func (s *retentionSeed) investigations() {
	s.t.Helper()
	id, eventID := s.investigation("old", 91)
	s.reported("old", 91, id, eventID)

	id, eventID = s.investigation("busy", 95)
	runID := s.insert(`INSERT INTO investigation_runs (investigation_id, number, alert_event_id, origin, requested_by,
		state, created_at) VALUES (?, 1, ?, 'rerun', ?, 'queued', ?)`, id, eventID, "member@"+retentionDomain, s.ago(0))
	// The job is not due, so the run stays queued.
	jobID := s.insert(`INSERT INTO jobs (kind, payload, state, run_after_at, created_at, updated_at) VALUES (?, ?, 'queued', ?, ?, ?)`,
		investigations.RunKind, []byte(`{"run_id":`+strconv.FormatInt(runID, 10)+`}`), s.ago(-1), s.ago(0), s.ago(0))
	s.insert("UPDATE investigation_runs SET job_id = ? WHERE id = ?", jobID, runID)

	id, eventID = s.investigation("89 days", 89)
	s.reported("89 days", 89, id, eventID)
	s.investigation("40 days", 40)
	s.investigation("29 days", 29)
	s.investigation("fresh", 0)
}

// oauth stores two clients that completed an authorization, connections
// that ended on either side of the period, and tokens.
func (s *retentionSeed) oauth() {
	s.t.Helper()
	client := func(name string) int64 {
		s.n++
		return s.insert(`INSERT INTO oauth_clients (client_id, auth_method, name, redirect_uris, created_at, completed_at)
			VALUES (printf('%043d', ?), 'none', ?, '["http://127.0.0.1/callback"]', ?, ?)`, s.n, name, s.ago(400), s.ago(400))
	}
	connection := func(client int64, name string, expiresAt int64, revokedAt any) int64 {
		return s.insert(`INSERT INTO oauth_connections (client_row_id, code_hash, redirect_uri, email, resource, scope,
			created_at, expires_at, revoked_at) VALUES (?, ?, 'http://127.0.0.1/callback', ?, ?, 'docs:read', ?, ?, ?)`,
			client, s.hash("code"), name+"@"+retentionDomain, stackOrigin+"/mcp", s.ago(300), expiresAt, revokedAt)
	}
	token := func(connection int64, name, kind string, expiresAt int64, rotatedAt any) {
		s.insert(`INSERT INTO oauth_tokens (token_hash, connection_id, kind, created_at, expires_at, rotated_at)
			VALUES (?, ?, ?, ?, ?, ?)`, s.hash(name), connection, kind, s.ago(200), expiresAt, rotatedAt)
	}
	used, unused := client("client"), client("client with nothing left")
	// The tokens of these two go by cascade: one is still valid.
	token(connection(unused, "expired31", s.ago(31), nil), "of expired 31", "refresh", s.ago(31), nil)
	token(connection(used, "revoked31", s.ago(-60), s.ago(31)), "of revoked 31", "refresh", s.ago(-60), nil)
	connection(used, "expired29", s.ago(29), nil)
	connection(used, "revoked29", s.ago(-60), s.ago(29))
	live := connection(used, "live", s.ago(-60), nil)
	token(live, "access gone 31", "access", s.ago(31), nil)
	token(live, "rotated gone 31", "refresh", s.ago(31), s.ago(61))
	token(live, "refresh gone 29", "refresh", s.ago(29), nil)
	// A rotated token stays until its own expiry (ADR 0011 §12).
	token(live, "rotated", "refresh", s.ago(-1), s.ago(61))
	token(live, "access live", "access", s.ago(-1), nil)
}

// credentials stores API keys, webhook tokens and sessions that ended on
// either side of the period, and live ones.
func (s *retentionSeed) credentials() {
	s.t.Helper()
	for _, k := range []struct {
		name      string
		expiresAt int64
		revokedAt any
	}{
		{"expired 31", s.ago(31), nil},
		{"expired 29", s.ago(29), nil},
		{"revoked 31", s.ago(-60), s.ago(31)},
		{"revoked 29", s.ago(-60), s.ago(29)},
		{"live", s.ago(-60), nil},
	} {
		s.insert(`INSERT INTO api_keys (key_hash, prefix, name, owner, scope, created_at, expires_at, revoked_at)
			VALUES (?, 'oc_abcd', ?, ?, 'docs:read', ?, ?, ?)`,
			s.hash("key"), k.name, "owner@"+retentionDomain, s.ago(300), k.expiresAt, k.revokedAt)
	}
	for _, w := range []struct {
		name       string
		replacedAt any
	}{{"replaced31", s.ago(31)}, {"replaced29", s.ago(29)}, {"current", nil}} {
		s.insert(`INSERT INTO webhook_tokens (source, token_hash, last4, created_at, created_by, replaced_at)
			VALUES ('newrelic', ?, 'abcd', ?, ?, ?)`, s.hash("hook"), s.ago(400), w.name+"@"+retentionDomain, w.replacedAt)
	}
	for _, x := range []struct {
		name      string
		expiresAt int64
	}{{"expired31", s.ago(31)}, {"expired29", s.ago(29)}, {"live", s.ago(-1)}} {
		s.insert("INSERT INTO sessions (id_hash, email, name, created_at, expires_at) VALUES (?, ?, 'Example Person', ?, ?)",
			s.hash("session"), x.name+"@"+retentionDomain, s.ago(200), x.expiresAt)
	}
}

// findings stores an open, an ignored and a resolved CVE finding of 400
// days and returns their ids. The scan of the same start may resolve them,
// but nothing deletes them.
func (s *retentionSeed) findings() []string {
	s.t.Helper()
	at := s.ago(400)
	projectID := s.insert("INSERT INTO projects (name, builtin, created_at, updated_at) VALUES ('Example shop', 0, ?, ?)", at, at)
	// Its job id is one the jobs of this start do not reach.
	scanID := s.insert(`INSERT INTO cve_scans (job_id, started_at, finished_at, outcome, projects, packages, advisories,
		new_count, resolved_count) VALUES (1000000, ?, ?, 'ok', 1, 3, 3, 3, 0)`, at, at)
	ids := make([]string, 0, 3)
	for _, f := range []struct {
		state                                          string
		resolvedAt, ignoredAt, ignoredBy, ignoreReason any
	}{
		{state: "open"},
		{state: "ignored", ignoredAt: at, ignoredBy: "admin@" + retentionDomain, ignoreReason: "Not reachable"},
		{state: "resolved", resolvedAt: at},
	} {
		id := s.insert(`INSERT INTO cve_findings (project_id, ecosystem, package, advisory_id, aliases, summary, severity,
			installed, guessed, source, state, first_seen_at, new_scan_id, last_seen_scan_id, resolved_at, ignored_at,
			ignored_by, ignore_reason, updated_at)
			VALUES (?, 'npm', ?, 'GHSA-aaaa', '[]', 'Invented flaw', 'high', '1.0.0', 0, 'by_hand', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			projectID, "package-"+f.state, f.state, at, scanID, scanID, f.resolvedAt, f.ignoredAt, f.ignoredBy, f.ignoreReason, at)
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	return ids
}
