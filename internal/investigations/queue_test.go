package investigations_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// queueFullSummary is the summary of ADR 0024 §8 with N = testConcurrency.
const queueFullSummary = "The investigation queue was full (2 running, 20 waiting), so this alert was not investigated. Anyone can run it again from its page."

// fillQueue queues first runs until the run kind's queue is full:
// MaxWaitingRuns waiting plus testConcurrency free slots, as the
// scheduler is not running. It returns the last run queued.
func (e *runEnv) fillQueue(t *testing.T) investigations.Run {
	t.Helper()
	var last investigations.Run
	for i := range investigations.MaxWaitingRuns + testConcurrency {
		_, last = e.openWithRun(t, "fill-"+strconv.Itoa(i), "Filler")
		if last.State != investigations.RunQueued || last.JobID == 0 {
			t.Fatalf("filler run %d = %s job %d, want queued with a job", i, last.State, last.JobID)
		}
	}
	return last
}

// payloadOf is the job payload of run id.
func payloadOf(id int64) string {
	return `{"run_id":` + strconv.FormatInt(id, 10) + `}`
}

func TestQueueFirstRun(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	inv := newInv("first", "Disk full")
	var eventID int64
	var run investigations.Run
	e.write(t, func(ctx context.Context) error {
		var err error
		inv.ID, eventID, err = e.st.Open(ctx, inv, firingEvent())
		if err != nil {
			return err
		}
		run, err = e.svc.QueueFirstRun(ctx, inv, eventID)
		return err
	})

	if run.Number != 1 || run.InvestigationID != inv.ID || run.State != investigations.RunQueued ||
		run.Origin != investigations.OriginAlert || run.AlertEventID != eventID || run.RequestedBy != "" ||
		run.JobID == 0 || !run.CreatedAt.Equal(runT0) || run.FinishedAt != nil {
		t.Errorf("run = %+v, want run 1 queued, origin alert, event %d, a job", run, eventID)
	}
	if got := e.mustRun(t, run.ID); got.JobID != run.JobID || got.State != investigations.RunQueued {
		t.Errorf("stored run = %+v, want %+v", got, run)
	}
	row := e.job(t, run.JobID)
	if string(row.Payload) != payloadOf(run.ID) || row.State != jobs.StateQueued {
		t.Errorf("job = %s %s, want queued with %s", row.State, row.Payload, payloadOf(run.ID))
	}
	if n := e.notify.list(); len(n) != 0 {
		t.Errorf("notifications = %v, want none", n)
	}
	if out := e.logs.String(); out != "" {
		t.Errorf("QueueFirstRun logged:\n%s", out)
	}
}

func TestQueueFirstRunQueueFull(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	lastQueued := e.fillQueue(t)

	secretName := "Checkout ghp_" + strings.Repeat("aB3", 10)
	redacted, err := secretfilter.Text(secretName, secretfilter.Options{})
	if err != nil || redacted == secretName || strings.Contains(redacted, "ghp_") {
		t.Fatalf("secretfilter.Text(secret name) = %q, %v; want it redacted", redacted, err)
	}
	tooLong := strings.Repeat("n", secretfilter.MaxInput+1)

	tests := []struct {
		name      string
		source    string
		title     string
		severity  investigations.Severity
		project   string
		wantTitle string
		// wantProject "" means "project <id>".
		wantProject string
	}{
		{"title", "newrelic", "Disk full on db-1", investigations.SeverityHigh, "Checkout",
			"Not investigated: Disk full on db-1", "Checkout"},
		{"empty title new relic", "newrelic", "", investigations.SeverityCritical, "Checkout",
			"Not investigated: alert from New Relic", "Checkout"},
		{"empty title azure", "azure", "", investigations.SeverityLow, "Checkout",
			"Not investigated: alert from Azure Monitor", "Checkout"},
		{"secret in project name", "newrelic", "Disk full", investigations.SeverityMedium, secretName,
			"Not investigated: Disk full", redacted},
		{"filter failure", "newrelic", "Disk full", investigations.SeverityHigh, tooLong,
			"Not investigated: Disk full", ""},
		{"empty project name", "azure", "Disk full", investigations.SeverityHigh, "",
			"Not investigated: Disk full", ""},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e.projects.mu.Lock()
			e.projects.name = tt.project
			e.projects.mu.Unlock()
			before := len(e.notify.list())

			inv := newInv("full-"+strconv.Itoa(i), tt.title)
			inv.Source, inv.Severity = tt.source, tt.severity
			var eventID int64
			var run investigations.Run
			e.write(t, func(ctx context.Context) error {
				var err error
				inv.ID, eventID, err = e.st.Open(ctx, inv, firingEvent())
				if err != nil {
					return err
				}
				run, err = e.svc.QueueFirstRun(ctx, inv, eventID)
				return err
			})

			if run.State != investigations.RunSkipped || run.EndReason != investigations.ReasonQueueFull ||
				run.JobID != 0 || run.FinishedAt == nil || !run.FinishedAt.Equal(runT0) ||
				run.Origin != investigations.OriginAlert || run.Number != 1 || run.AlertEventID != eventID {
				t.Errorf("run = %+v, want run 1 skipped, queue_full, no job, finished", run)
			}
			calls := e.notify.list()[before:]
			if len(calls) != 1 {
				t.Fatalf("got %d notifications, want 1", len(calls))
			}
			c := calls[0]
			wantProject := tt.wantProject
			if wantProject == "" {
				wantProject = "project " + strconv.Itoa(unassignedProject)
			}
			want := notify.Notification{
				Kind:     notify.KindQueueFull,
				Title:    tt.wantTitle,
				Severity: string(tt.severity),
				Project:  wantProject,
				Summary:  queueFullSummary,
				LinkPath: "/investigations/" + strconv.FormatInt(inv.ID, 10),
			}
			if c.n != want {
				t.Errorf("notification = %+v,\nwant %+v", c.n, want)
			}
			if !slices.Equal(c.recipients, []string{"oncall@example.com", "lead@example.com"}) || !c.inWrite {
				t.Errorf("recipients = %q in write %v, want the project's, in the Write", c.recipients, c.inWrite)
			}
		})
	}

	if got := e.mustRun(t, lastQueued.ID); got.State != investigations.RunQueued || got.JobID != lastQueued.JobID {
		t.Errorf("last queued run = %s job %d, want still queued", got.State, got.JobID)
	}
	e.projects.mu.Lock()
	ids := slices.Clone(e.projects.ids)
	e.projects.mu.Unlock()
	if len(ids) != len(tests) || slices.ContainsFunc(ids, func(id int64) bool { return id != unassignedProject }) {
		t.Errorf("NameAndRecipients ids = %v, want %d calls for project %d", ids, len(tests), unassignedProject)
	}
}

func TestQueueFirstRunNotifyFailureRollsBack(t *testing.T) {
	t.Parallel()
	const (
		title       = "SentinelTitle-7f3a"
		projectName = "SentinelProject-91c2"
		recipient   = "sentinel-rcpt@example.com"
	)
	tests := []struct {
		name  string
		setup func(e *runEnv)
	}{
		{"notification refused", func(e *runEnv) { e.notify.err = errors.New("notify: store notification: disk I/O error") }},
		{"project lookup failed", func(e *runEnv) { e.projects.err = errors.New("projects: lookup failed") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newRunEnv(t)
			e.fillQueue(t)
			e.projects.name, e.projects.recipients = projectName, []string{recipient}
			tt.setup(e)

			inv := newInv("rollback", title)
			err := e.db.Write(t.Context(), func(ctx context.Context) error {
				var eventID int64
				var err error
				inv.ID, eventID, err = e.st.Open(ctx, inv, firingEvent())
				if err != nil {
					return err
				}
				_, err = e.svc.QueueFirstRun(ctx, inv, eventID)
				return err
			})
			if err == nil {
				t.Fatal("Write = nil, want the queue error")
			}
			for _, s := range []string{title, projectName, recipient} {
				if strings.Contains(err.Error(), s) {
					t.Errorf("error %q holds %q", err, s)
				}
			}
			if _, found, err := e.st.FindRecent(t.Context(), inv.DedupeKey, runT0.AddDate(0, 0, -1)); err != nil || found {
				t.Errorf("FindRecent = %v, %v; want no investigation stored", found, err)
			}
			if _, found, err := e.st.LatestRun(t.Context(), inv.ID); err != nil || found {
				t.Errorf("LatestRun = %v, %v; want no run stored", found, err)
			}
		})
	}
}

func TestRerun(t *testing.T) {
	t.Parallel()
	const member = "member@example.com"

	t.Run("conflict while queued or investigating", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		inv, run := e.openWithRun(t, "rerun-busy", "Disk full")
		if _, err := e.svc.Rerun(t.Context(), inv.ID, member); !errors.Is(err, investigations.ErrConflict) {
			t.Errorf("Rerun while queued = %v, want ErrConflict", err)
		}
		e.write(t, func(ctx context.Context) error {
			_, err := e.st.Start(ctx, run.ID, runT0)
			return err
		})
		if _, err := e.svc.Rerun(t.Context(), inv.ID, member); !errors.Is(err, investigations.ErrConflict) {
			t.Errorf("Rerun while investigating = %v, want ErrConflict", err)
		}
		if latest, _, _ := e.st.LatestRun(t.Context(), inv.ID); latest.Number != 1 {
			t.Errorf("latest run = %d, want 1", latest.Number)
		}
	})

	t.Run("after a final run", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		inv, run := e.openWithRun(t, "rerun-final", "Disk full")
		e.write(t, func(ctx context.Context) error {
			if err := e.st.Attach(ctx, inv.ID, firingEvent()); err != nil {
				return err
			}
			_, err := e.st.Finish(ctx, run.ID, investigations.Finish{
				State: investigations.RunFailed, Reason: investigations.ReasonInvestigatorOff, At: runT0,
			})
			return err
		})
		wantEvent, err := e.st.RerunEvent(t.Context(), inv.ID)
		if err != nil {
			t.Fatalf("RerunEvent: %v", err)
		}
		if wantEvent == run.AlertEventID {
			t.Fatal("RerunEvent gave the first event; the test needs a later one")
		}

		got, err := e.svc.Rerun(t.Context(), inv.ID, member)
		if err != nil {
			t.Fatalf("Rerun: %v", err)
		}
		if got.Number != 2 || got.Origin != investigations.OriginRerun || got.RequestedBy != member ||
			got.AlertEventID != wantEvent || got.State != investigations.RunQueued || got.JobID == 0 {
			t.Errorf("run = %+v, want run 2, rerun by %s, event %d, queued with a job", got, member, wantEvent)
		}
		if row := e.job(t, got.JobID); string(row.Payload) != payloadOf(got.ID) {
			t.Errorf("job payload = %s, want %s", row.Payload, payloadOf(got.ID))
		}
		if _, err := e.svc.Rerun(t.Context(), inv.ID, member); !errors.Is(err, investigations.ErrConflict) {
			t.Errorf("second Rerun = %v, want ErrConflict", err)
		}
	})

	t.Run("investigation with no run", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		inv, eventID := e.openInvestigation(t, newInv("rerun-none", "Disk full"))
		got, err := e.svc.Rerun(t.Context(), inv.ID, member)
		if err != nil {
			t.Fatalf("Rerun: %v", err)
		}
		if got.Number != 1 || got.Origin != investigations.OriginRerun || got.AlertEventID != eventID ||
			got.State != investigations.RunQueued {
			t.Errorf("run = %+v, want run 1 rerun on event %d, queued", got, eventID)
		}
	})

	t.Run("unknown investigation", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		if _, err := e.svc.Rerun(t.Context(), 987654, member); !errors.Is(err, investigations.ErrNotFound) {
			t.Errorf("Rerun = %v, want ErrNotFound", err)
		}
	})

	t.Run("no email", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		inv, _ := e.openInvestigation(t, newInv("rerun-noemail", "Disk full"))
		if _, err := e.svc.Rerun(t.Context(), inv.ID, ""); err == nil {
			t.Error("Rerun with no email = nil, want an error")
		}
		if _, found, _ := e.st.LatestRun(t.Context(), inv.ID); found {
			t.Error("a run was stored")
		}
	})

	t.Run("full queue", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		e.fillQueue(t)
		inv, _ := e.openInvestigation(t, newInv("rerun-full", "Disk full"))
		got, err := e.svc.Rerun(t.Context(), inv.ID, member)
		if err != nil {
			t.Fatalf("Rerun: %v", err)
		}
		if got.State != investigations.RunSkipped || got.EndReason != investigations.ReasonQueueFull ||
			got.JobID != 0 || got.FinishedAt == nil || got.RequestedBy != member {
			t.Errorf("run = %+v, want skipped queue_full with no job", got)
		}
		if n := e.notify.list(); len(n) != 0 {
			t.Errorf("notifications = %v, want none", n)
		}
	})
}

func TestLogLines(t *testing.T) {
	t.Parallel()
	const (
		email   = "sentinel-member@example.com"
		title   = "SentinelTitle-3b9d"
		project = "SentinelProject-5e1f"
	)
	e := newRunEnv(t)
	e.projects.name = project
	e.projects.recipients = []string{"sentinel-rcpt@example.com"}

	inv, run := e.openWithRun(t, "logs", title)
	e.svc.Created(t.Context(), run)
	stopped, err := e.svc.Stop(t.Context(), inv.ID, run.Number, email)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	rerun, err := e.svc.Rerun(t.Context(), inv.ID, email)
	if err != nil {
		t.Fatalf("Rerun: %v", err)
	}

	out := e.logs.String()
	for _, s := range []string{email, title, project, "sentinel-rcpt", "ACTIVATED"} {
		if strings.Contains(out, s) {
			t.Errorf("logs hold %q:\n%s", s, out)
		}
	}
	lines := e.logs.lines(t)
	if len(lines) < 3 {
		t.Fatalf("got %d log lines, want at least 3:\n%s", len(lines), out)
	}
	created := lines[0]
	want := map[string]any{
		"investigation_id": float64(inv.ID), "run_id": float64(run.ID), "state": "queued",
		"end_reason": "", "attempt": float64(0), "tokens": float64(0), "turns": float64(0),
		"running_ms": float64(0),
	}
	for k, v := range want {
		if created[k] != v {
			t.Errorf("created line %q = %v, want %v (%v)", k, created[k], v, created)
		}
	}
	allowed := map[string]bool{
		"time": true, "level": true, "msg": true, "investigation_id": true, "run_id": true,
		"state": true, "end_reason": true, "attempt": true, "tokens": true, "turns": true,
		"running_ms": true, "number": true,
	}
	var sawStop, sawRerun bool
	for _, rec := range lines {
		for k := range rec {
			if !allowed[k] {
				t.Errorf("log line %v has attribute %q", rec, k)
			}
		}
		if rec["run_id"] == float64(stopped.ID) && strings.Contains(rec["msg"].(string), "stop") {
			sawStop = true
		}
		if rec["run_id"] == float64(rerun.ID) && strings.Contains(rec["msg"].(string), "again") {
			sawRerun = true
		}
	}
	if !sawStop || !sawRerun {
		t.Errorf("stop line %v, run again line %v; want both:\n%s", sawStop, sawRerun, out)
	}
}
