package notify

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

func TestNewServiceRefusesBadDeps(t *testing.T) {
	t.Parallel()
	base := func() ServiceDeps {
		return ServiceDeps{
			Repo: newFakeRepo(), Tx: &fakeTx{}, Clock: fixedClock{testNow}, Jobs: &fakeEnqueuer{},
			Notifiers:    []Notifier{newEmailNotifier(), newChatNotifier()},
			ReceivesMail: func(string) bool { return true },
			PublicURL:    testOrigin, MailFrom: testFrom,
		}
	}
	tests := []struct {
		name   string
		change func(d *ServiceDeps)
	}{
		{"nil repo", func(d *ServiceDeps) { d.Repo = nil }},
		{"nil tx", func(d *ServiceDeps) { d.Tx = nil }},
		{"nil jobs", func(d *ServiceDeps) { d.Jobs = nil }},
		{"nil receives mail", func(d *ServiceDeps) { d.ReceivesMail = nil }},
		{"nil notifier", func(d *ServiceDeps) { d.Notifiers = append(d.Notifiers, nil) }},
		{"duplicate channel", func(d *ServiceDeps) { d.Notifiers = append(d.Notifiers, newChatNotifier()) }},
		{"unknown channel", func(d *ServiceDeps) { d.Notifiers = []Notifier{&fakeNotifier{ch: "sms"}} }},
		{"bad public url", func(d *ServiceDeps) { d.PublicURL = "https://ops.example.com/" }},
		{"empty public url", func(d *ServiceDeps) { d.PublicURL = "" }},
		{"email without mail from", func(d *ServiceDeps) { d.MailFrom = "" }},
		{"email with bad mail from", func(d *ServiceDeps) { d.MailFrom = "Ops <ops@example.com>" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := base()
			tt.change(&d)
			if svc, err := NewService(d); err == nil || svc != nil {
				t.Errorf("NewService = %v, %v; want nil and an error", svc, err)
			}
		})
	}
}

func TestNewServiceDefaults(t *testing.T) {
	t.Parallel()
	svc, err := NewService(ServiceDeps{
		Repo: newFakeRepo(), Tx: &fakeTx{}, Jobs: &fakeEnqueuer{},
		Notifiers:    []Notifier{newChatNotifier()},
		ReceivesMail: func(string) bool { return true },
		PublicURL:    testOrigin,
	})
	if err != nil {
		t.Fatalf("NewService with chat only and no MailFrom, Clock or Logger: %v", err)
	}
	if svc.clock == nil || svc.log == nil || svc.filter == nil {
		t.Error("NewService left a nil clock, logger or filter")
	}
}

func TestQueueStoresNotificationAndOneSendPerChannel(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	n := testNotification()
	var nid int64
	err := inTx(t, e.tx, func(ctx context.Context) error {
		var err error
		nid, err = e.svc.Queue(ctx, n, []string{"B@Example.com", "a@example.com", "b@example.com"})
		return err
	})
	if err != nil {
		t.Fatalf("Queue: %v", err)
	}
	stored, ok := e.repo.notifications[nid]
	if !ok {
		t.Fatalf("notification %d not stored", nid)
	}
	if stored.n != n || !stored.at.Equal(testNow) {
		t.Errorf("stored %#v at %v, want %#v at %v", stored.n, stored.at, n, testNow)
	}
	ids := e.repo.sendIDs()
	if len(ids) != 2 {
		t.Fatalf("sends = %v, want 2", ids)
	}
	email, chat := e.repo.send(ids[0]), e.repo.send(ids[1])
	if email.Channel != Email || !slices.Equal(email.Recipients, []string{"b@example.com", "a@example.com"}) {
		t.Errorf("first send = %s %q, want email to the normalised, deduplicated recipients", email.Channel, email.Recipients)
	}
	if chat.Channel != Chat || chat.Recipients == nil || len(chat.Recipients) != 0 {
		t.Errorf("second send = %s %#v, want chat with an empty recipient list", chat.Channel, chat.Recipients)
	}
	got := e.jobs.list()
	want := []enqueued{
		{kind: SendKindName, payload: `{"send_id":` + strconv.FormatInt(ids[0], 10) + `}`, inWrite: true},
		{kind: SendKindName, payload: `{"send_id":` + strconv.FormatInt(ids[1], 10) + `}`, inWrite: true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Enqueue calls = %+v, want %+v", got, want)
	}
}

func TestQueueChannelSelection(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		email, chat bool
		recipients  []string
		want        []Channel
	}{
		{"email with recipients and chat", true, true, []string{"a@example.com"}, []Channel{Email, Chat}},
		{"email without recipients", true, true, nil, []Channel{Chat}},
		{"email only, no recipients", true, false, []string{}, nil},
		{"chat only with recipients", false, true, []string{"a@example.com"}, []Channel{Chat}},
		{"nothing configured", false, false, []string{"a@example.com"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, tt.email, tt.chat)
			var nid int64
			err := inTx(t, e.tx, func(ctx context.Context) error {
				var err error
				nid, err = e.svc.Queue(ctx, testNotification(), tt.recipients)
				return err
			})
			if err != nil {
				t.Fatalf("Queue: %v", err)
			}
			if _, ok := e.repo.notifications[nid]; !ok {
				t.Errorf("notification %d not stored", nid)
			}
			var got []Channel
			for _, id := range e.repo.sendIDs() {
				got = append(got, e.repo.send(id).Channel)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("send channels = %v, want %v", got, tt.want)
			}
			if len(e.jobs.list()) != len(tt.want) {
				t.Errorf("Enqueue calls = %d, want %d", len(e.jobs.list()), len(tt.want))
			}
		})
	}
}

func TestQueueCutsText(t *testing.T) {
	t.Parallel()
	e := newEnv(t, false, true)
	n := testNotification()
	n.Title = strings.Repeat("t", 300)
	n.Project = strings.Repeat("é", 300) // 600 bytes
	n.Summary = strings.Repeat("s", 5000)
	var nid int64
	err := inTx(t, e.tx, func(ctx context.Context) error {
		var err error
		nid, err = e.svc.Queue(ctx, n, nil)
		return err
	})
	if err != nil {
		t.Fatalf("Queue refused long text: %v", err)
	}
	got := e.repo.notifications[nid].n
	if want := strings.Repeat("t", 197) + "..."; got.Title != want {
		t.Errorf("title = %q (%d bytes), want 197 t and ...", got.Title, len(got.Title))
	}
	if want := strings.Repeat("é", 198) + "..."; got.Project != want {
		t.Errorf("project = %d bytes, want 198 é and ... (399 bytes)", len(got.Project))
	}
	if want := strings.Repeat("s", 3997) + "..."; got.Summary != want {
		t.Errorf("summary = %d bytes, want 4000", len(got.Summary))
	}
}

func TestQueueReplacesInvalidUTF8BeforeTheCut(t *testing.T) {
	t.Parallel()
	e := newEnv(t, false, true)
	n := testNotification()
	n.Title = strings.Repeat("\xff", 200)
	n.Project = "pay\xc3ments"
	n.Summary = "a\xe2\x82b"
	var nid int64
	err := inTx(t, e.tx, func(ctx context.Context) error {
		var err error
		nid, err = e.svc.Queue(ctx, n, nil)
		return err
	})
	if err != nil {
		t.Fatalf("Queue refused invalid UTF-8: %v", err)
	}
	got := e.repo.notifications[nid].n
	if !utf8.ValidString(got.Title) || len(got.Title) > MaxTitleBytes {
		t.Errorf("title = %q (%d bytes), want valid UTF-8 within %d bytes", got.Title, len(got.Title), MaxTitleBytes)
	}
	if want := strings.Repeat("\uFFFD", 65) + "..."; got.Title != want {
		t.Errorf("title = %q, want 65 U+FFFD and ...", got.Title)
	}
	if got.Project != "pay\uFFFDments" {
		t.Errorf("project = %q, want pay\\uFFFDments", got.Project)
	}
	if got.Summary != "a\uFFFD\uFFFDb" {
		t.Errorf("summary = %q, want a, two U+FFFD, b", got.Summary)
	}
}

func TestQueueKeepsNUL(t *testing.T) {
	t.Parallel()
	e := newEnv(t, false, true)
	n := testNotification()
	n.Title = "a\x00b"
	n.Project = "p\x00"
	n.Summary = "\x00s"
	var nid int64
	err := inTx(t, e.tx, func(ctx context.Context) error {
		var err error
		nid, err = e.svc.Queue(ctx, n, nil)
		return err
	})
	if err != nil {
		t.Fatalf("Queue: %v", err)
	}
	if got := e.repo.notifications[nid].n; got != n {
		t.Errorf("stored %#v, want %#v", got, n)
	}
	if len(e.repo.sendIDs()) != 1 {
		t.Error("no send queued for a notification holding NUL")
	}
}

func TestQueueRefusals(t *testing.T) {
	t.Parallel()
	many := make([]string, 0, 52)
	for i := range 51 {
		many = append(many, "user"+strconv.Itoa(i)+"@example.com")
	}
	many = append(many, "USER0@example.com") // a duplicate: still 51 after dedupe
	fifty := many[:50]
	tests := []struct {
		name       string
		change     func(n *Notification)
		recipients []string
		secret     string // must not appear in Error()
	}{
		{"unknown kind", func(n *Notification) { n.Kind = "weekly" }, nil, "weekly"},
		{"empty kind", func(n *Notification) { n.Kind = "" }, nil, ""},
		{"empty title", func(n *Notification) { n.Title = "" }, nil, ""},
		{"severity urgent", func(n *Notification) { n.Severity = "urgent" }, nil, "urgent"},
		{"severity upper case", func(n *Notification) { n.Severity = "High" }, nil, "High"},
		{"bad link path", func(n *Notification) { n.LinkPath = "/a?secret-path" }, nil, "secret-path"},
		{"relative link path", func(n *Notification) { n.LinkPath = "settings" }, nil, "settings"},
		{"bad recipient", nil, []string{"a@example.com", "Bob <bob-secret@example.com>"}, "bob-secret"},
		{"51 recipients after dedupe", nil, many, "user"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, true, true)
			n := testNotification()
			n.Title = "title-secret"
			if tt.change != nil {
				tt.change(&n)
			}
			var err error
			_ = inTx(t, e.tx, func(ctx context.Context) error {
				_, err = e.svc.Queue(ctx, n, tt.recipients)
				return nil
			})
			var inv *InvalidError
			if !errors.As(err, &inv) {
				t.Fatalf("Queue = %v, want *InvalidError", err)
			}
			if inv.Reason == "" {
				t.Error("InvalidError has an empty Reason")
			}
			msg := err.Error()
			for _, s := range []string{"title-secret", "@example.com", tt.secret} {
				if s != "" && strings.Contains(msg, s) {
					t.Errorf("Error() = %q holds %q", msg, s)
				}
			}
			if c := e.repo.callCount(); c != 0 {
				t.Errorf("repository called %d times, want 0", c)
			}
			if c := len(e.jobs.list()); c != 0 {
				t.Errorf("Enqueue called %d times, want 0", c)
			}
		})
	}
	t.Run("50 recipients", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, true, false)
		err := inTx(t, e.tx, func(ctx context.Context) error {
			_, err := e.svc.Queue(ctx, testNotification(), fifty)
			return err
		})
		if err != nil {
			t.Fatalf("Queue with 50 recipients: %v", err)
		}
	})
}

func TestQueueOutsideWrite(t *testing.T) {
	t.Parallel()
	for _, configured := range []bool{true, false} {
		e := newEnv(t, configured, configured)
		_, err := e.svc.Queue(t.Context(), testNotification(), []string{"a@example.com"})
		if !errors.Is(err, store.ErrNoWriteTx) {
			t.Errorf("configured=%v: Queue outside a Write = %v, want store.ErrNoWriteTx", configured, err)
		}
		if c := e.repo.callCount(); c != 0 {
			t.Errorf("configured=%v: repository called %d times, want 0", configured, c)
		}
	}
	// A context whose transaction already ended counts as outside.
	e := newEnv(t, true, true)
	var done context.Context
	_ = inTx(t, e.tx, func(ctx context.Context) error { done = ctx; return nil })
	if _, err := e.svc.Queue(done, testNotification(), nil); !errors.Is(err, store.ErrNoWriteTx) {
		t.Errorf("Queue with an ended transaction = %v, want store.ErrNoWriteTx", err)
	}
}

func TestQueueReturnsEnqueueError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, false, true)
	e.jobs.err = jobs.ErrQueueFull
	err := inTx(t, e.tx, func(ctx context.Context) error {
		_, err := e.svc.Queue(ctx, testNotification(), nil)
		return err
	})
	if !errors.Is(err, jobs.ErrQueueFull) {
		t.Errorf("Queue = %v, want the Enqueue error", err)
	}
}

func TestDeleteReports(t *testing.T) {
	t.Parallel()
	errDelete := errors.New("disk full")
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{name: "deleted"},
		{name: "repository error", err: errDelete, want: "notify: delete reports: disk full"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, false, false)
			e.repo.deleteErr = tt.err
			err := inTx(t, e.tx, func(ctx context.Context) error {
				return e.svc.DeleteReports(ctx, []int64{4, 9})
			})
			if !errors.Is(err, tt.err) || (err != nil && err.Error() != tt.want) {
				t.Errorf("DeleteReports = %v, want %q wrapping the cause", err, tt.want)
			}
			if got := e.repo.deleteCalls; len(got) != 1 || !slices.Equal(got[0], []int64{4, 9}) {
				t.Errorf("repository calls = %v, want one with 4 and 9", got)
			}
			// The caller's Write is the only one.
			if writes, _ := e.tx.counts(); writes != 1 {
				t.Errorf("Writes = %d, want 1", writes)
			}
		})
	}
}

func TestDeleteReportsOutsideWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t, false, false)
	if err := e.svc.DeleteReports(t.Context(), []int64{4}); !errors.Is(err, store.ErrNoWriteTx) {
		t.Errorf("DeleteReports = %v, want store.ErrNoWriteTx", err)
	}
}

// newSchedulerEnv returns an env whose Jobs is a real jobs.Scheduler on a
// fakeJobStore, so the unique key Enqueue receives can be read back.
func newSchedulerEnv(t *testing.T, email, chat bool) (*env, *fakeJobStore) {
	t.Helper()
	e := newEnv(t, email, chat)
	st := &fakeJobStore{active: map[string]bool{}}
	sched := jobs.New(st, e.tx, jobs.Options{Clock: fixedClock{testNow}, Logger: slog.New(slog.DiscardHandler)})
	e.svc.jobs = sched
	if err := sched.Register(e.svc.SendKind()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	return e, st
}

func TestQueueTest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		ch         Channel
		recipients []string
	}{
		{Email, []string{testAdmin}},
		{Chat, []string{}},
	}
	for _, tt := range tests {
		t.Run(string(tt.ch), func(t *testing.T) {
			t.Parallel()
			e, st := newSchedulerEnv(t, true, true)
			id, err := e.svc.QueueTest(t.Context(), tt.ch, testAdmin)
			if err != nil {
				t.Fatalf("QueueTest: %v", err)
			}
			if w, rb := e.tx.counts(); w != 1 || rb != 0 {
				t.Errorf("writes = %d, rollbacks = %d; want 1 and 0", w, rb)
			}
			ids := e.repo.sendIDs()
			if len(ids) != 1 || ids[0] != id {
				t.Fatalf("sends = %v, want only %d", ids, id)
			}
			s := e.repo.send(id)
			if s.Channel != tt.ch || !slices.Equal(s.Recipients, tt.recipients) || s.Recipients == nil {
				t.Errorf("send = %s %#v, want %s %#v", s.Channel, s.Recipients, tt.ch, tt.recipients)
			}
			n := e.repo.notifications[s.NotificationID].n
			want := Notification{
				Kind: KindTest, Title: "Test notification",
				Summary:   "This is a test message from Ops Copilot, sent from Settings by an admin.",
				LinkPath:  "/settings",
				CreatedBy: testAdmin,
			}
			if n != want {
				t.Errorf("notification = %#v, want %#v", n, want)
			}
			if len(st.inserted) != 1 {
				t.Fatalf("jobs inserted = %d, want 1", len(st.inserted))
			}
			j := st.inserted[0]
			if j.Kind != SendKindName || j.UniqueKey != "test:"+string(tt.ch) || string(j.Payload) != string(payloadFor(id)) {
				t.Errorf("job = %s key %q payload %s; want %s key test:%s payload %s",
					j.Kind, j.UniqueKey, j.Payload, SendKindName, tt.ch, payloadFor(id))
			}
		})
	}
}

func TestQueueTestAlreadyActiveRollsBack(t *testing.T) {
	t.Parallel()
	e, st := newSchedulerEnv(t, true, true)
	st.active["test:email"] = true
	_, err := e.svc.QueueTest(t.Context(), Email, testAdmin)
	if !errors.Is(err, ErrTestActive) {
		t.Fatalf("QueueTest = %v, want ErrTestActive", err)
	}
	if w, rb := e.tx.counts(); w != 1 || rb != 1 {
		t.Errorf("writes = %d, rollbacks = %d; want 1 and 1", w, rb)
	}
	// The chat key is free.
	if _, err := e.svc.QueueTest(t.Context(), Chat, testAdmin); err != nil {
		t.Errorf("QueueTest on chat: %v", err)
	}
}

func TestQueueTestNotConfigured(t *testing.T) {
	t.Parallel()
	e := newEnv(t, false, true)
	for _, ch := range []Channel{Email, "sms"} {
		if _, err := e.svc.QueueTest(t.Context(), ch, testAdmin); !errors.Is(err, ErrNotConfigured) {
			t.Errorf("QueueTest(%s) = %v, want ErrNotConfigured", ch, err)
		}
	}
	if w, _ := e.tx.counts(); w != 0 {
		t.Errorf("writes = %d, want 0", w)
	}
}

func TestQueueTestOtherErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	e.jobs.err = errors.New("boom")
	if _, err := e.svc.QueueTest(t.Context(), Chat, testAdmin); err == nil || errors.Is(err, ErrTestActive) {
		t.Errorf("QueueTest = %v, want a plain error", err)
	}
	if _, rb := e.tx.counts(); rb != 1 {
		t.Errorf("rollbacks = %d, want 1", rb)
	}
	e.tx.failWrites = store.ErrWriterBusy
	if _, err := e.svc.QueueTest(t.Context(), Chat, testAdmin); !errors.Is(err, store.ErrWriterBusy) {
		t.Errorf("QueueTest = %v, want the Write error", err)
	}
}
