package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/retention"
)

// Every title, name and address the retention tests store holds one of
// these, so a test can look for them in the log.
const (
	retentionMark   = "RETENTIONNUMBAT"
	retentionDomain = "retention.example.test"
)

// retentionSeed stores rows whose times are days before now, in one Write.
type retentionSeed struct {
	t   *testing.T
	ctx context.Context
	q   sqlite.Querier
	now time.Time
	n   int // makes the values that must be unique
}

// seedRetention runs fn on a seed in one Write of db.
func seedRetention(t *testing.T, db *sqlite.DB, now time.Time, fn func(s *retentionSeed)) {
	t.Helper()
	err := db.Write(t.Context(), func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		fn(&retentionSeed{t: t, ctx: ctx, q: q, now: now})
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
}

// insert runs a statement and returns the id of the row it stored.
func (s *retentionSeed) insert(query string, args ...any) int64 {
	s.t.Helper()
	res, err := s.q.ExecContext(s.ctx, query, args...)
	if err != nil {
		s.t.Fatalf("%s: %v", query, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		s.t.Fatalf("%s: %v", query, err)
	}
	return id
}

// ago is the time days before now, or after it for a negative days, as the
// store keeps it.
func (s *retentionSeed) ago(days int) int64 {
	return s.now.Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
}

// hash is a unique value of 32 bytes: four digits, a space and name, padded
// with spaces. Values sort in the order they were made.
func (s *retentionSeed) hash(name string) []byte {
	s.t.Helper()
	s.n++
	h := fmt.Sprintf("%04d %-27s", s.n, name)
	if len(h) != 32 {
		s.t.Fatalf("name %q is too long for a hash", name)
	}
	return []byte(h)
}

// investigation stores an investigation of days with one event that has a
// payload, and returns both ids.
func (s *retentionSeed) investigation(name string, days int) (id, eventID int64) {
	s.t.Helper()
	s.n++
	at := s.ago(days)
	id = s.insert(`INSERT INTO investigations (project_id, source, dedupe_key, severity, title, incident_ref,
		opened_at, last_event_at) VALUES (1, 'newrelic', ?, 'high', ?, '', ?, ?)`,
		fmt.Sprintf("%064x", s.n), retentionMark+" "+name, at, at)
	eventID = s.insert(`INSERT INTO alert_events (investigation_id, state, severity, received_at, payload)
		VALUES (?, 'firing', 'high', ?, ?)`, id, at, `{"title":"`+retentionMark+`"}`)
	return id, eventID
}

// reported stores a reported run of an investigation of days, with a step
// and a sent report of the same name.
func (s *retentionSeed) reported(name string, days int, id, eventID int64) {
	s.t.Helper()
	at := s.ago(days)
	runID := s.insert(`INSERT INTO investigation_runs (investigation_id, number, alert_event_id, origin, state,
		created_at, started_at, finished_at, summary) VALUES (?, 1, ?, 'alert', 'reported', ?, ?, ?, ?)`,
		id, eventID, at, at, at, retentionMark)
	s.insert(`INSERT INTO investigation_steps (run_id, seq, tool, arguments, outcome, answer, duration_ms, called_at)
		VALUES (?, 1, 'search_documents', '{}', 'ok', ?, 1, ?)`, runID, retentionMark, at)
	s.insert("INSERT INTO investigation_deliveries (run_id, notification_id, created_at) VALUES (?, ?, ?)",
		runID, s.notification(notify.KindReport, name, days), at)
}

// notification stores a notification of days that was sent on both
// channels, and returns its id.
func (s *retentionSeed) notification(kind, name string, days int) int64 {
	s.t.Helper()
	at := s.ago(days)
	id := s.insert("INSERT INTO notifications (kind, title, summary, created_at) VALUES (?, ?, ?, ?)",
		kind, retentionMark+" "+name, retentionMark, at)
	for _, channel := range []notify.Channel{notify.Email, notify.Chat} {
		s.insert(`INSERT INTO notification_sends (notification_id, channel, recipients, skipped_recipients, state,
			attempts, created_at, updated_at, finished_at) VALUES (?, ?, ?, '[]', 'sent', 1, ?, ?, ?)`,
			id, string(channel), `["recipient@`+retentionDomain+`"]`, at, at, at)
	}
	return id
}

// retentionRows returns the one column of query, a text, in its order and
// without the mark.
func retentionRows(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		out = append(out, strings.TrimPrefix(v, retentionMark+" "))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

// retentionConfig is a configuration with three different periods.
func retentionConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := stackConfig(t.TempDir())
	cfg.DisplayLocation = time.UTC
	cfg.InvestigationRetentionDays = 70
	cfg.WebhookPayloadRetentionDays = 20
	cfg.TokenRetentionDays = 5
	return cfg
}

// retentionNotify returns the notifications service on db.
func retentionNotify(t *testing.T, cfg config.Config, db *sqlite.DB) *notify.Service {
	t.Helper()
	logger := slog.New(slog.DiscardHandler)
	svc, err := notifyDeps(cfg, db, clock.System{}, newScheduler(db, clock.System{}, logger), logger)
	if err != nil {
		t.Fatalf("notifyDeps: %v", err)
	}
	return svc
}

// TestRetentionRules: the rules, their order, periods and batch sizes (ADR
// 0032 §5 and §7).
func TestRetentionRules(t *testing.T) {
	cfg, db := retentionConfig(t), openE2EDB(t)
	rules, err := retentionRules(cfg, db, retentionNotify(t, cfg, db))
	if err != nil {
		t.Fatalf("retentionRules: %v", err)
	}
	const day = 24 * time.Hour
	want := []retention.Rule{
		{Name: "payloads", Keep: 20 * day, Batch: 50},
		{Name: "investigations", Keep: 70 * day, Batch: 10},
		{Name: "notifications", Keep: 70 * day, Batch: 500},
		{Name: "oauth_connections", Keep: 5 * day, Batch: 500},
		{Name: "oauth_tokens", Keep: 5 * day, Batch: 500},
		{Name: "api_keys", Keep: 5 * day, Batch: 500},
		{Name: "webhook_tokens", Keep: 5 * day, Batch: 500},
		{Name: "sessions", Keep: 5 * day, Batch: 500},
	}
	if len(rules) != len(want) {
		t.Fatalf("%d rules, want %d", len(rules), len(want))
	}
	for i, r := range rules {
		if r.Name != want[i].Name || r.Keep != want[i].Keep || r.Batch != want[i].Batch || r.Delete == nil {
			t.Errorf("rule %d = %s, %v, %d, with a delete %t; want %s, %v, %d", i,
				r.Name, r.Keep, r.Batch, r.Delete != nil, want[i].Name, want[i].Keep, want[i].Batch)
		}
	}

	if _, err := retentionRules(cfg, db, nil); err == nil {
		t.Error("retentionRules without the report notifications: no error")
	}
}

// TestRetentionDeps: the kind is registered, and each failure is a start
// error with its own message.
func TestRetentionDeps(t *testing.T) {
	cfg, db := retentionConfig(t), openE2EDB(t)
	logger := slog.New(slog.DiscardHandler)
	notifySvc := retentionNotify(t, cfg, db)
	sched := newScheduler(db, clock.System{}, logger)
	if err := retentionDeps(cfg, db, sched, logger, notifySvc); err != nil {
		t.Fatalf("retentionDeps: %v", err)
	}
	if _, ok := sched.NextRun(retention.KindRetention, time.Now()); !ok {
		t.Errorf("%s is not a recurring kind of the scheduler", retention.KindRetention)
	}

	noPeriod := cfg
	noPeriod.TokenRetentionDays = 0
	for _, tt := range []struct {
		name, want string
		cfg        config.Config
	}{
		{"a period of 0 days", "retention setup failed", noPeriod},
		{"a second registration", "job kind registration failed", cfg},
	} {
		var se *startError
		if err := retentionDeps(tt.cfg, db, sched, logger, notifySvc); !errors.As(err, &se) || se.msg != tt.want {
			t.Errorf("%s: %v, want a start error %q", tt.name, err, tt.want)
		}
	}
}

// failingReports deletes the reports and then fails, as a store that fails
// at its last statement does.
type failingReports struct {
	investigations.ReportNotifications
	err error
}

func (f failingReports) DeleteReports(ctx context.Context, ids []int64) error {
	return errors.Join(f.ReportNotifications.DeleteReports(ctx, ids), f.err)
}

// TestInvestigationsRuleRollsBack: the investigations rule deletes an old
// investigation, its report notification and its sends in one Write, or
// none of them (ADR 0032 §6).
func TestInvestigationsRuleRollsBack(t *testing.T) {
	cfg, db := retentionConfig(t), openE2EDB(t)
	notifySvc := retentionNotify(t, cfg, db)
	now := time.Now()
	seedRetention(t, db, now, func(s *retentionSeed) {
		id, eventID := s.investigation("old", 71)
		s.reported("old", 71, id, eventID)
		id, eventID = s.investigation("recent", 69)
		s.reported("recent", 69, id, eventID)
	})
	// apply runs one batch of the rule, as the job does.
	apply := func(reports investigations.ReportNotifications) (n int, err error) {
		t.Helper()
		rules, err := retentionRules(cfg, db, reports)
		if err != nil {
			t.Fatalf("retentionRules: %v", err)
		}
		rule := rules[1]
		if rule.Name != "investigations" {
			t.Fatalf("rule 1 is %s, want investigations", rule.Name)
		}
		err = db.Write(t.Context(), func(ctx context.Context) error {
			var err error
			n, err = rule.Delete(ctx, now.Add(-rule.Keep), rule.Batch)
			return err
		})
		return n, err
	}
	wantLeft := func(what, investigations, sends string) {
		t.Helper()
		for query, want := range map[string]string{
			"SELECT title FROM investigations ORDER BY id": investigations,
			"SELECT title FROM notifications ORDER BY id":  investigations,
			`SELECT n.title FROM notification_sends s LEFT JOIN notifications n ON n.id = s.notification_id
				ORDER BY s.id`: sends,
		} {
			if got := strings.Join(retentionRows(t, db.Reader(), query), " "); got != want {
				t.Errorf("%s: %s = %q, want %q", what, query, got, want)
			}
		}
	}

	cause := errors.New("synthetic delete failure")
	if _, err := apply(failingReports{notifySvc, cause}); !errors.Is(err, cause) {
		t.Fatalf("the Write = %v, want the cause of the failed delete", err)
	}
	wantLeft("after a failed delete", "old recent", "old old recent recent")

	if n, err := apply(notifySvc); err != nil || n != 1 {
		t.Fatalf("the Write = %d, %v; want 1 investigation", n, err)
	}
	wantLeft("after the delete", "recent", "recent recent")
}
