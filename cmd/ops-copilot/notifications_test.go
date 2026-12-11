package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	authsqlite "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	notifysqlite "github.com/daniel-vuky/ops-copilot/internal/notify/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

func TestHeloName(t *testing.T) {
	tests := []struct{ publicURL, want string }{
		{"https://ops.example.com", "ops.example.com"},
		{"https://ops.example.com:8443", "ops.example.com"},
		{"https://10.0.0.1", "[10.0.0.1]"},
		{"https://10.0.0.1:8443", "[10.0.0.1]"},
		{"https://[::1]", "[IPv6:::1]"},
		{"https://[2001:db8::1]:8443", "[IPv6:2001:db8::1]"},
	}
	for _, tt := range tests {
		got, err := heloName(tt.publicURL)
		if err != nil || got != tt.want {
			t.Errorf("heloName(%q) = %q, %v; want %q", tt.publicURL, got, err, tt.want)
		}
	}
	for _, bad := range []string{"", "http://ops.example.com", "https://ops.example.com/", "https://OPS.example.com"} {
		if got, err := heloName(bad); err == nil {
			t.Errorf("heloName(%q) = %q, nil; want an error", bad, got)
		}
	}
}

// notifyConfig is a configuration with both channels set; only example
// hosts, addresses and a synthetic key and token appear here.
func notifyConfig(dir string) config.Config {
	cfg := stackConfig(dir)
	cfg.SMTPHost = "smtp.example.com"
	cfg.SMTPPort = 587
	cfg.SMTPTLS = "starttls"
	cfg.SMTPUsername = "notify"
	cfg.SMTPPassword = config.NewSecret("example-smtp-password")
	cfg.SMTPFrom = "notify@example.test"
	cfg.GoogleChatWebhookURL = config.NewSecret(
		"https://chat.googleapis.com/v1/spaces/AAAAexample/messages?key=example-key&token=example-token")
	cfg.GoogleChatSpace = "AAAAexample"
	return cfg
}

// TestNotifyDeps: notifyDeps builds a Notifier for each channel the
// configuration sets, with its non-secret target, and registers the
// notify.send kind; with neither set, both channels are not configured.
func TestNotifyDeps(t *testing.T) {
	tests := []struct {
		name string
		cfg  func(dir string) config.Config
		want []notify.ChannelStatus
	}{
		{"both", notifyConfig, []notify.ChannelStatus{
			{Channel: notify.Email, Configured: true, Target: "smtp.example.com:587 · notify@example.test", State: notify.StatusNone},
			{Channel: notify.Chat, Configured: true, Target: "space AAAAexample", State: notify.StatusNone},
		}},
		{"none", stackConfig, []notify.ChannelStatus{
			{Channel: notify.Email, State: notify.StatusNotConfigured},
			{Channel: notify.Chat, State: notify.StatusNotConfigured},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			ctx := context.Background()
			logger := slog.New(slog.DiscardHandler)
			db, err := sqlite.Open(ctx, sqlite.Options{Dir: dir, Logger: logger})
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })
			sched := newScheduler(db, clock.System{}, logger)
			svc, err := notifyDeps(tt.cfg(dir), db, clock.System{}, sched, logger)
			if err != nil {
				t.Fatalf("notifyDeps: %v", err)
			}
			got, err := svc.Channels(ctx)
			if err != nil {
				t.Fatalf("Channels: %v", err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("Channels = %+v, want %+v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("channel %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
			// The kind is registered: a second registration is refused.
			if err := sched.Register(svc.SendKind()); err == nil {
				t.Error("notify.send registered twice without an error")
			}
		})
	}
}

// TestRunSendsQueuedNotificationsAtStart: run registers the notify.send
// kind before the scheduler's Recover, so a send a previous run left
// queued is dispatched. Its email channel is not configured in this
// environment, so the send fails permanently with "channel not
// configured" and nothing dials out. The notifications routes answer for a
// signed-in admin.
func TestRunSendsQueuedNotificationsAtStart(t *testing.T) {
	keepDefaultLogger(t)
	dataDir := t.TempDir()
	const owner = "owner@example.com"

	// Leave a queued email send and its job, as a previous run would, and
	// a session for owner.
	ctx := context.Background()
	db, err := sqlite.Open(ctx, sqlite.Options{Dir: dataDir})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	session, err := auth.NewToken()
	if err != nil {
		_ = db.Close()
		t.Fatalf("NewToken: %v", err)
	}
	now := time.Now()
	var sendID, jobID int64
	err = db.Write(ctx, func(ctx context.Context) error {
		st := notifysqlite.NewStore(db)
		nid, err := st.InsertNotification(ctx, notify.Notification{
			Kind: notify.KindTest, Title: notify.TestTitle, Summary: notify.TestSummary,
			LinkPath: notify.TestLinkPath, CreatedBy: owner,
		}, now)
		if err != nil {
			return err
		}
		if sendID, err = st.InsertSend(ctx, nid, notify.Email, []string{owner}, now); err != nil {
			return err
		}
		payload, err := json.Marshal(map[string]int64{"send_id": sendID})
		if err != nil {
			return err
		}
		var inserted bool
		jobID, inserted, err = sqlite.NewJobStore(db).Insert(ctx, jobs.NewJob{
			Kind: notify.SendKindName, Payload: payload, RunAfter: now, Now: now,
		})
		if err != nil {
			return err
		}
		if !inserted {
			return errors.New("job not inserted")
		}
		return authsqlite.NewSessionStore(db).CreateSession(ctx, auth.Session{
			IDHash: auth.HashToken(session), Email: owner, Name: "Owner Example",
			CreatedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour),
		})
	})
	if err != nil {
		_ = db.Close()
		t.Fatalf("seed: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	env := envOf(map[string]string{
		"PUBLIC_URL":           "https://ops.example.test",
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       owner,
		"ADMIN_EMAILS":         owner,
		"LISTEN_ADDR":          freeAddr(t),
		"DATA_DIR":             dataDir,
	})
	base := "http://" + env("LISTEN_ADDR")
	var sendState, sendError, jobState, jobError string
	var channels, testCode string
	var testStatus int
	code, stdout, stderr := serveUntilHealthyThen(t, env, func(client *http.Client) {
		sendState, sendError, jobState, jobError = waitSendFinal(t, dataDir, sendID, jobID)

		req, _ := http.NewRequest(http.MethodGet, base+"/api/notifications/channels", nil)
		req.Header.Set("Cookie", "__Host-oc_session="+session)
		status, body := doRequest(t, client, req)
		if status != http.StatusOK {
			t.Errorf("GET channels: status %d, body %s", status, body)
		}
		channels = body

		req, _ = http.NewRequest(http.MethodPost, base+"/api/notifications/test", strings.NewReader(`{"channel":"email"}`))
		req.Header.Set("Cookie", "__Host-oc_session="+session)
		req.Header.Set("X-CSRF-Token", auth.CSRFToken(session))
		req.Header.Set("Content-Type", "application/json")
		status, body = doRequest(t, client, req)
		testStatus = status
		var envl struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal([]byte(body), &envl)
		testCode = envl.Error.Code
	})
	if code != 0 {
		t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr.String())
	}

	if sendState != string(notify.StateFailed) || sendError != "channel not configured" {
		t.Errorf("send = %s, %q; want failed, %q", sendState, sendError, "channel not configured")
	}
	if jobState != string(jobs.StateFailed) || jobError != "channel not configured" {
		t.Errorf("job = %s, %q; want failed, %q", jobState, jobError, "channel not configured")
	}
	wantChannels := `{"channels":[` +
		`{"channel":"email","configured":false,"target":null,"state":"not_configured","failed_attempts":0,"last_at":null,"pending":false},` +
		`{"channel":"chat","configured":false,"target":null,"state":"not_configured","failed_attempts":0,"last_at":null,"pending":false}` +
		`],"display_tz":"Asia/Ho_Chi_Minh"}`
	if channels != wantChannels {
		t.Errorf("channels =\n%s\nwant\n%s", channels, wantChannels)
	}
	if testStatus != http.StatusConflict || testCode != "duplicate" {
		t.Errorf("test send on an unconfigured channel = %d %q, want 409 duplicate", testStatus, testCode)
	}

	lines := jsonLines(t, stdout)
	if w, ok := findLine(lines, "queued jobs of unregistered kinds"); ok {
		t.Errorf("run warned about unregistered kinds %v: notify.send must be registered before Recover", w["kinds"])
	}
	l, ok := findLine(lines, "config loaded")
	if !ok || l["email_configured"] != false || l["chat_configured"] != false {
		t.Errorf("config loaded line = %v, want email_configured and chat_configured false", l)
	}
	if strings.Contains(stdout.String(), owner) {
		t.Errorf("logs hold the recipient: %s", stdout.String())
	}
}

// doRequest sends req with client and returns its status and body.
func doRequest(t *testing.T, client *http.Client, req *http.Request) (int, string) {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Errorf("%s %s: %v", req.Method, req.URL.Path, err)
		return 0, ""
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Errorf("%s %s: read body: %v", req.Method, req.URL.Path, err)
	}
	return resp.StatusCode, string(body)
}

// waitSendFinal polls the database in dataDir, beside the running server,
// until send sendID is final, for up to 5 s (the scheduler's tick is a
// second), and returns the send's and job jobID's states and last errors.
func waitSendFinal(t *testing.T, dataDir string, sendID, jobID int64) (sendState, sendError, jobState, jobError string) {
	t.Helper()
	fixture, err := sql.Open("sqlite", filepath.Join(dataDir, sqlite.FileName)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Errorf("open fixture: %v", err)
		return
	}
	defer func() { _ = fixture.Close() }()
	ctx := context.Background()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var se, je sql.NullString
		err := fixture.QueryRowContext(ctx,
			"SELECT state, last_error FROM notification_sends WHERE id = ?", sendID).Scan(&sendState, &se)
		if err == nil {
			err = fixture.QueryRowContext(ctx,
				"SELECT state, last_error FROM jobs WHERE id = ?", jobID).Scan(&jobState, &je)
		}
		if err != nil {
			t.Errorf("read send and job: %v", err)
			return
		}
		sendError, jobError = se.String, je.String
		if notify.State(sendState).Final() {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("send %d still %s after 5 s", sendID, sendState)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
