package notify

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// Test fixtures. No real host, address or token (public repository).
const (
	testFrom  = "ops@example.com"
	testAdmin = "admin@example.com"
)

// testNow is the fixed clock's time.
var testNow = time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)

// fixedClock always returns its time.
type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

// fakeTxState is the TxState fakeTx puts in a Write's context.
type fakeTxState struct {
	mu   sync.Mutex
	done bool
}

func (s *fakeTxState) Done() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done
}

// fakeTx is a store.Transactor that records its Writes: how many ran, how
// many rolled back, whether the caller's ctx was already cancelled and
// the time left on its deadline.
type fakeTx struct {
	mu         sync.Mutex
	writes     int
	rollbacks  int
	cancelled  []bool
	deadlines  []time.Duration // time left on the ctx; -1 when none
	failWrites error           // when set, Write returns it without running fn
}

func (t *fakeTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	t.mu.Lock()
	t.writes++
	t.cancelled = append(t.cancelled, ctx.Err() != nil)
	left := time.Duration(-1)
	if d, ok := ctx.Deadline(); ok {
		left = time.Until(d)
	}
	t.deadlines = append(t.deadlines, left)
	fail := t.failWrites
	t.mu.Unlock()
	if fail != nil {
		return fail
	}
	st := &fakeTxState{}
	defer func() {
		st.mu.Lock()
		st.done = true
		st.mu.Unlock()
	}()
	if err := fn(store.WithTx(ctx, st)); err != nil {
		t.mu.Lock()
		t.rollbacks++
		t.mu.Unlock()
		return err
	}
	return nil
}

func (t *fakeTx) counts() (writes, rollbacks int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.writes, t.rollbacks
}

// inTx runs fn inside a fakeTx Write, as a caller of Queue does.
func inTx(t *testing.T, tx *fakeTx, fn func(ctx context.Context) error) error {
	t.Helper()
	return tx.Write(t.Context(), fn)
}

// storedNotification is a notification row of fakeRepo.
type storedNotification struct {
	n  Notification
	at time.Time
}

// fakeRepo is an in-memory Repository. Its writes fail with
// store.ErrNoWriteTx outside a Write, as the SQLite store's do; UpdateSend
// changes a row only when it is not final.
type fakeRepo struct {
	mu            sync.Mutex
	calls         int
	notifications map[int64]storedNotification
	sends         map[int64]*Send
	nextID        int64
	updates       []SendUpdate
	updateErr     func(u SendUpdate) error
	loadErr       error
	channelRows   map[Channel]ChannelRow
	channelErr    error
	deleteCalls   [][]int64 // the ids of each DeleteReports
	deleteErr     error
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		notifications: map[int64]storedNotification{},
		sends:         map[int64]*Send{},
		channelRows:   map[Channel]ChannelRow{},
	}
}

func (r *fakeRepo) InsertNotification(ctx context.Context, n Notification, at time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if !store.InWrite(ctx) {
		return 0, store.ErrNoWriteTx
	}
	r.nextID++
	r.notifications[r.nextID] = storedNotification{n: n, at: at}
	return r.nextID, nil
}

func (r *fakeRepo) InsertSend(ctx context.Context, notificationID int64, ch Channel, recipients []string, at time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if !store.InWrite(ctx) {
		return 0, store.ErrNoWriteTx
	}
	if _, ok := r.notifications[notificationID]; !ok {
		return 0, errors.New("fake: no such notification")
	}
	r.nextID++
	r.sends[r.nextID] = &Send{
		ID: r.nextID, NotificationID: notificationID, Channel: ch,
		Recipients: slices.Clone(recipients), State: StateQueued,
		CreatedAt: at, UpdatedAt: at,
	}
	return r.nextID, nil
}

func (r *fakeRepo) LoadSend(_ context.Context, id int64) (Loaded, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.loadErr != nil {
		return Loaded{}, false, r.loadErr
	}
	s, ok := r.sends[id]
	if !ok {
		return Loaded{}, false, nil
	}
	n := r.notifications[s.NotificationID]
	cp := *s
	cp.Recipients = slices.Clone(s.Recipients)
	cp.Skipped = slices.Clone(s.Skipped)
	return Loaded{Send: cp, Notification: n.n, NotificationCreatedAt: n.at}, true, nil
}

func (r *fakeRepo) UpdateSend(ctx context.Context, u SendUpdate) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if !store.InWrite(ctx) {
		return false, store.ErrNoWriteTx
	}
	if r.updateErr != nil {
		if err := r.updateErr(u); err != nil {
			return false, err
		}
	}
	r.updates = append(r.updates, u)
	s, ok := r.sends[u.ID]
	if !ok || s.State.Final() {
		return false, nil
	}
	if u.State != "" {
		s.State = u.State
	}
	s.Attempts = u.Attempts
	if u.Skipped != nil {
		s.Skipped = slices.Clone(u.Skipped)
	}
	if u.LastError != nil {
		s.LastError = *u.LastError
	}
	s.UpdatedAt = u.At
	if s.State.Final() {
		at := u.At
		s.FinishedAt = &at
	}
	return true, nil
}

func (r *fakeRepo) ChannelState(_ context.Context, ch Channel) (ChannelRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.channelErr != nil {
		return ChannelRow{}, r.channelErr
	}
	return r.channelRows[ch], nil
}

func (r *fakeRepo) DeleteReports(ctx context.Context, ids []int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if !store.InWrite(ctx) {
		return store.ErrNoWriteTx
	}
	r.deleteCalls = append(r.deleteCalls, slices.Clone(ids))
	return r.deleteErr
}

func (r *fakeRepo) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *fakeRepo) send(id int64) Send {
	r.mu.Lock()
	defer r.mu.Unlock()
	return *r.sends[id]
}

func (r *fakeRepo) sendIDs() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]int64, 0, len(r.sends))
	for id := range r.sends {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (r *fakeRepo) updateList() []SendUpdate {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.updates)
}

// addSend stores a notification and one send of it on ch, as Queue would,
// and returns the send id.
func (r *fakeRepo) addSend(n Notification, ch Channel, recipients []string, state State) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	nid := r.nextID
	r.notifications[nid] = storedNotification{n: n, at: testNow.Add(-time.Minute)}
	r.nextID++
	r.sends[r.nextID] = &Send{
		ID: r.nextID, NotificationID: nid, Channel: ch,
		Recipients: slices.Clone(recipients), State: state,
	}
	return r.nextID
}

// enqueued is one Enqueue call.
type enqueued struct {
	kind    string
	payload string
	opts    int
	inWrite bool
}

// fakeEnqueuer records Enqueue calls and returns err.
type fakeEnqueuer struct {
	mu    sync.Mutex
	calls []enqueued
	err   error
}

func (e *fakeEnqueuer) Enqueue(ctx context.Context, kind string, payload []byte, opts ...jobs.EnqueueOption) (int64, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, enqueued{kind: kind, payload: string(payload), opts: len(opts), inWrite: store.InWrite(ctx)})
	if e.err != nil {
		return 0, e.err
	}
	return int64(len(e.calls)), nil
}

func (e *fakeEnqueuer) list() []enqueued {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.calls)
}

// fakeJobStore is a jobs.Store that only inserts: it records each NewJob
// and refuses one whose UniqueKey is in active. Other methods are not used
// by Enqueue and panic through the nil embedded interface.
type fakeJobStore struct {
	jobs.Store
	mu       sync.Mutex
	inserted []jobs.NewJob
	active   map[string]bool
}

func (s *fakeJobStore) Insert(ctx context.Context, j jobs.NewJob) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !store.InWrite(ctx) {
		return 0, false, store.ErrNoWriteTx
	}
	if j.UniqueKey != "" && s.active[j.UniqueKey] {
		return 0, false, nil
	}
	s.inserted = append(s.inserted, j)
	return int64(len(s.inserted)), true, nil
}

// fakeNotifier records Deliveries and answers with refusals and err. When
// onSend is set it runs first, with the Send ctx.
type fakeNotifier struct {
	ch       Channel
	target   string
	mu       sync.Mutex
	sent     []Delivery
	refusals []Refusal
	err      error
	onSend   func(ctx context.Context)
}

func (n *fakeNotifier) Channel() Channel { return n.ch }
func (n *fakeNotifier) Target() string   { return n.target }

func (n *fakeNotifier) Send(ctx context.Context, d Delivery) ([]Refusal, error) {
	if n.onSend != nil {
		n.onSend(ctx)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sent = append(n.sent, Delivery{SendID: d.SendID, Recipients: slices.Clone(d.Recipients), Body: bytes.Clone(d.Body)})
	return slices.Clone(n.refusals), n.err
}

func (n *fakeNotifier) deliveries() []Delivery {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.sent)
}

func newEmailNotifier() *fakeNotifier {
	return &fakeNotifier{ch: Email, target: "smtp.example.com:587 · " + testFrom}
}

func newChatNotifier() *fakeNotifier {
	return &fakeNotifier{ch: Chat, target: "space AAAA"}
}

// env is a Service on fakes.
type env struct {
	svc   *Service
	repo  *fakeRepo
	tx    *fakeTx
	jobs  *fakeEnqueuer
	email *fakeNotifier
	chat  *fakeNotifier
	log   *bytes.Buffer
	// allowed lists the addresses ReceivesMail admits.
	allowed map[string]bool
}

// newEnv returns an env with the given channels configured.
func newEnv(t *testing.T, email, chat bool) *env {
	t.Helper()
	e := &env{
		repo:    newFakeRepo(),
		tx:      &fakeTx{},
		jobs:    &fakeEnqueuer{},
		log:     &bytes.Buffer{},
		allowed: map[string]bool{testAdmin: true, "a@example.com": true, "b@example.com": true, "c@example.org": true},
	}
	var notifiers []Notifier
	if email {
		e.email = newEmailNotifier()
		notifiers = append(notifiers, e.email)
	}
	if chat {
		e.chat = newChatNotifier()
		notifiers = append(notifiers, e.chat)
	}
	svc, err := NewService(ServiceDeps{
		Repo:         e.repo,
		Tx:           e.tx,
		Clock:        fixedClock{testNow},
		Jobs:         e.jobs,
		Notifiers:    notifiers,
		ReceivesMail: func(s string) bool { return e.allowed[s] },
		PublicURL:    testOrigin,
		MailFrom:     testFrom,
		Logger:       slog.New(slog.NewTextHandler(&lockedWriter{b: e.log}, nil)),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	e.svc = svc
	return e
}

// lockedWriter makes a bytes.Buffer safe for concurrent log writes.
type lockedWriter struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

// testNotification is a valid notification with every field set.
func testNotification() Notification {
	return Notification{
		Kind:      KindCVE,
		Title:     "New CVE in payments",
		Severity:  "high",
		Project:   "Payments",
		Summary:   "Two packages are affected.",
		LinkPath:  "/cves/3",
		CreatedBy: testAdmin,
	}
}

// job returns the job of attempt for send id, with 4 attempts.
func job(id int64, attempt int) jobs.Job {
	return jobs.Job{
		ID: 99, Kind: SendKindName, Payload: payloadFor(id),
		Attempt: attempt, MaxAttempts: 4,
	}
}

// payloadFor returns the job payload of send id.
func payloadFor(id int64) []byte {
	return []byte(`{"send_id":` + strconv.FormatInt(id, 10) + `}`)
}
