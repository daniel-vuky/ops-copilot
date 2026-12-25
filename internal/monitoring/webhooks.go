package monitoring

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// Source is an alert source that posts to a webhook URL (ADR 0012 §5 and
// §7). Its value is stored in webhook_tokens.source and is the path
// segment after /hooks/.
type Source string

// The two alert sources of ADR 0001 §7 and ADR 0012 §5.
const (
	SourceNewRelic Source = "newrelic"
	SourceAzure    Source = "azure"
)

// Sources returns every source, in the order Settings shows them.
func Sources() []Source {
	return []Source{SourceNewRelic, SourceAzure}
}

// ParseSource returns the Source named s, exactly as stored and routed,
// and whether there is one.
func ParseSource(s string) (Source, bool) {
	switch src := Source(s); src {
	case SourceNewRelic, SourceAzure:
		return src, true
	}
	return "", false
}

// Errors of CreateOrRotate. Match them with errors.Is.
var (
	// ErrStale is returned when the last4 the admin saw is not the current
	// token's ("" when none is set): another rotation came first, so this
	// one would kill the URL just shown (ADR 0012 §8). Nothing changed.
	ErrStale = errors.New("monitoring: webhook URL already rotated")
	// ErrUnknownSource is returned for a source other than those Sources
	// returns.
	ErrUnknownSource = errors.New("monitoring: unknown webhook source")
)

// Timings of the last-used stamp (ADR 0001 §3, ADR 0012 §7).
const (
	// touchEvery is the throttle period of last_used_at per token.
	touchEvery = time.Minute
	// touchTimeout bounds the stamp's own Write (store.LastUsed).
	touchTimeout = 2 * time.Second
	// reloadTimeout bounds the read that restores a source's in-memory
	// token after a failed rotation.
	reloadTimeout = 5 * time.Second
)

// dummyHash is what a source without a token is compared against, so
// timing does not show whether a token is set (ADR 0012 §7). Its preimage
// is not a valid token, and a match is refused anyway.
var dummyHash = sha256.Sum256([]byte("ops-copilot webhook: no token set"))

// SourceStatus is one source as Settings shows it (ADR 0012 §8).
type SourceStatus struct {
	Source Source
	// Set reports whether the source has a current token.
	Set bool
	// Last4 is the current token's last 4 characters; "" when not set.
	Last4 string
	// LastAcceptedAt is the time of the last authenticated request to the
	// current token, at most a minute stale; nil when none or not set.
	LastAcceptedAt *time.Time
}

// PathHint returns the masked path of the current URL, such as
// "/hooks/azure/•••••02fe", or "" when no token is set (ADR 0012 §8).
func (s SourceStatus) PathHint() string {
	if !s.Set {
		return ""
	}
	return "/hooks/" + string(s.Source) + "/•••••" + s.Last4
}

// SourceCalls is what every member may see of one source (ADR 0031
// decision 10, amending ADR 0012 §8). It must never gain more: a path hint
// and a last 4 stay in SourceStatus, for admins; a token is never read out.
type SourceCalls struct {
	Source Source
	// Set reports whether the source has a current token.
	Set bool
	// LastAcceptedAt is the time of the last authenticated request to the
	// current token, at most a minute stale; nil when none or not set.
	LastAcceptedAt *time.Time
}

// ServiceDeps are what a Service is built from.
type ServiceDeps struct {
	Repo Repository
	// Tx runs the write transactions the Repository writes in (ADR 0005
	// §2).
	Tx store.Transactor
	// Clock gives every stored time; nil means clock.System.
	Clock clock.Clock
	// PublicURL is the external origin with no trailing slash, as config
	// normalises it; webhook URLs start with it (ADR 0012 §6).
	PublicURL string
	// Logger receives failures that callers do not see, such as a missed
	// last-used stamp, and the line of each accepted alert; nil means
	// slog.Default(). No token and no payload text but a dropped alert's
	// incident_ref ever reaches it (ADR 0015 §12).
	Logger *slog.Logger
	// Investigations keeps the investigations Ingest opens and attaches
	// events to (ADR 0015 §2). Ingest fails while it is nil.
	Investigations investigations.Repository
	// Projects matches an alert to its project when Ingest opens an
	// investigation (ADR 0015 §10). Ingest fails while it is nil.
	Projects AlertMatcher
	// Parsers holds the payload parser of each source (ADR 0015 §1);
	// NewService copies the map. Ingest fails for a source with none.
	Parsers map[Source]Parser
	// Runs queues the first run of each investigation Ingest opens, inside
	// the ingest Write (ADR 0024 §1, §7); nil queues no run.
	Runs RunQueuer
}

// RunQueuer queues the first run of an investigation Ingest opens (ADR
// 0024 §1, §7). *investigations.RunService implements it.
type RunQueuer interface {
	// QueueFirstRun runs inside the ingest Write, with its ctx; an error
	// rolls the Write back. Its error text holds no payload text.
	QueueFirstRun(ctx context.Context, inv investigations.Investigation, firstEventID int64) (investigations.Run, error)
	// Created logs the run's creation; Ingest calls it after the Write
	// commits.
	Created(ctx context.Context, r investigations.Run)
}

// Service creates, rotates and checks the webhook tokens of ADR 0002 §14
// and ADR 0012 §5–§8. The current hash of each source is held in memory,
// so Authenticate never reads the database; call Load once at start. An
// accepted request is stamped with Touch, given the row id Authenticate
// returned. A source whose token is unknown after a failed rotation
// refuses every request until Load, or the next Status or CreateOrRotate,
// reads its token again. Ingest (ingest.go) records the alert events the
// authenticated requests carry.
type Service struct {
	repo      Repository
	tx        store.Transactor
	clock     clock.Clock
	publicURL string
	log       *slog.Logger
	lastUsed  *store.LastUsed

	// sources has one entry per Source. It is built by NewService and
	// never changes, so reads need no lock.
	sources map[Source]*sourceState

	investigations investigations.Repository
	projects       AlertMatcher
	// runs queues first runs; nil queues none.
	runs RunQueuer
	// parsers is NewService's copy of ServiceDeps.Parsers; it never
	// changes, so reads need no lock.
	parsers map[Source]Parser
	// filter is the secret filter every alert payload passes (ADR 0012
	// §10): secretfilter.JSON with zero Options. Only tests replace it.
	filter func([]byte) ([]byte, error)
}

// sourceState is the in-memory token of one source.
type sourceState struct {
	// mu is held over a rotation's Write and the swap of cur, and over a
	// Load of the source, so two of them cannot leave a replaced hash in
	// cur (ADR 0012 §7). Authenticate never takes it.
	mu sync.Mutex
	// cur is the current token; nil when the source has none.
	cur atomic.Pointer[currentToken]
	// unknown is set when a failed rotation could not read the source's
	// current row back, so cur is nil whatever the database holds. It is
	// written under mu; Status reads it without mu to skip the lock in the
	// common case.
	unknown atomic.Bool
}

// currentToken is the part of a source's current row held in memory.
type currentToken struct {
	id   int64
	hash []byte
}

// NewService returns a Service on d. Every source starts without a
// token until Load.
func NewService(d ServiceDeps) *Service {
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	sources := make(map[Source]*sourceState, len(Sources()))
	for _, src := range Sources() {
		sources[src] = &sourceState{}
	}
	return &Service{
		repo:      d.Repo,
		tx:        d.Tx,
		clock:     d.Clock,
		publicURL: d.PublicURL,
		log:       d.Logger,
		lastUsed:  store.NewLastUsed(d.Clock, touchEvery),
		sources:   sources,

		investigations: d.Investigations,
		projects:       d.Projects,
		runs:           d.Runs,
		parsers:        maps.Clone(d.Parsers),
		filter:         filterPayload,
	}
}

// Load reads the current token of every source into memory (ADR 0012
// §7). Call it once at start, before the hook routes serve.
func (s *Service) Load(ctx context.Context) error {
	for _, src := range Sources() {
		st := s.sources[src]
		st.mu.Lock()
		err := s.loadLocked(ctx, src, st)
		st.mu.Unlock()
		if err != nil {
			return fmt.Errorf("monitoring: load %s webhook token: %w", src, err)
		}
	}
	return nil
}

// loadLocked reads src's current row into st.cur and, on success, clears
// st.unknown. st.mu must be held.
func (s *Service) loadLocked(ctx context.Context, src Source, st *sourceState) error {
	t, ok, err := s.repo.Current(ctx, src)
	if err != nil {
		return err
	}
	if !ok {
		st.cur.Store(nil)
	} else {
		st.cur.Store(&currentToken{id: t.ID, hash: t.Hash})
	}
	s.markKnown(src, st)
	return nil
}

// markKnown clears st.unknown and, when it was set, logs that src's token
// is known again. st.mu must be held.
func (s *Service) markKnown(src Source, st *sourceState) {
	if st.unknown.Swap(false) {
		s.log.Info("monitoring: webhook token restored after a failed rotation", "source", string(src))
	}
}

// restoreLocked reloads src's token when a failed rotation left it
// unknown. It does nothing inside a write transaction, whose uncommitted
// row may yet roll back. The read is bounded by reloadTimeout and not
// cancelled with ctx, which also bounds how long st.mu is held. A failure
// is logged and leaves the source refusing every request; the caller goes
// on. st.mu must be held.
func (s *Service) restoreLocked(ctx context.Context, src Source, st *sourceState) {
	if !st.unknown.Load() || store.InWrite(ctx) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reloadTimeout)
	defer cancel()
	if err := s.loadLocked(ctx, src, st); err != nil {
		s.log.Error("monitoring: webhook token still unknown; the source refuses every request",
			"source", string(src), "err", err)
	}
}

// Status returns every source, in the order of Sources, read from the
// database (ADR 0012 §8). Outside a write transaction, it first reloads
// any source whose token a failed rotation left unknown, under that
// source's lock.
func (s *Service) Status(ctx context.Context) ([]SourceStatus, error) {
	out := make([]SourceStatus, 0, len(s.sources))
	for _, src := range Sources() {
		if st := s.sources[src]; st.unknown.Load() && !store.InWrite(ctx) {
			st.mu.Lock()
			s.restoreLocked(ctx, src, st)
			st.mu.Unlock()
		}
		t, ok, err := s.repo.Current(ctx, src)
		if err != nil {
			return nil, fmt.Errorf("monitoring: webhook status of %s: %w", src, err)
		}
		st := SourceStatus{Source: src}
		if ok {
			st.Set = true
			st.Last4 = t.Last4
			st.LastAcceptedAt = t.LastUsedAt
		}
		out = append(out, st)
	}
	return out, nil
}

// Calls returns, for every source in the order of Sources, whether it is set
// and when its current token last accepted a call, read from the database
// (ADR 0031 decision 10). Any member's poll reaches it, so unlike Status it
// takes no lock and never reloads a token a failed rotation left unknown. So
// after a failed rotation Set can be true while the source refuses every
// request, until Status, CreateOrRotate or Load reads the token again; the
// time is the only sign (ADR 0031, Consequences).
func (s *Service) Calls(ctx context.Context) ([]SourceCalls, error) {
	out := make([]SourceCalls, 0, len(s.sources))
	for _, src := range Sources() {
		t, ok, err := s.repo.Current(ctx, src)
		if err != nil {
			return nil, fmt.Errorf("monitoring: webhook calls of %s: %w", src, err)
		}
		c := SourceCalls{Source: src}
		if ok {
			c.Set = true
			c.LastAcceptedAt = t.LastUsedAt
		}
		out = append(out, c)
	}
	return out, nil
}

// CreateOrRotate gives src a new token and returns its URL, PUBLIC_URL +
// "/hooks/" + src + "/" + token (ADR 0012 §6 and §8). It is the only place
// the token is ever returned. seenLast4 is the last4 the admin saw, "" when
// none was set; when it is not the current token's, nothing changes and
// the error is ErrStale. by is the admin's email. The old token stops
// authenticating as soon as the rotation commits.
//
// The rotation's Write and the swap of the in-memory hash run under src's
// lock (ADR 0012 §7). ctx must not carry a write transaction: the swap
// must follow this rotation's own commit.
func (s *Service) CreateOrRotate(ctx context.Context, src Source, seenLast4, by string) (string, error) {
	st, ok := s.sources[src]
	if !ok {
		return "", ErrUnknownSource
	}
	if store.InWrite(ctx) {
		return "", errors.New("monitoring: create or rotate webhook: called inside a write transaction")
	}
	token, err := auth.NewToken()
	if err != nil {
		return "", fmt.Errorf("monitoring: create or rotate %s webhook: %w", src, err)
	}
	next := Token{
		Source:    src,
		Hash:      auth.HashToken(token),
		Last4:     token[len(token)-4:],
		CreatedBy: by,
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	// Restore first, so a stale rotation that changes nothing still mends
	// a source a failed rotation left unknown.
	s.restoreLocked(ctx, src, st)
	// Taken under the lock, so rotations of a source are stamped in the
	// order they commit: a replaced_at never precedes its row's created_at.
	next.CreatedAt = s.clock.Now()

	var id int64
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		cur, ok, err := s.repo.Current(ctx, src)
		if err != nil {
			return err
		}
		have := ""
		if ok {
			have = cur.Last4
		}
		if have != seenLast4 {
			return ErrStale
		}
		id, err = s.repo.Replace(ctx, next)
		return err
	})
	if errors.Is(err, ErrStale) {
		return "", ErrStale
	}
	if err != nil {
		s.reloadAfterFailure(ctx, src, st)
		return "", fmt.Errorf("monitoring: create or rotate %s webhook: %w", src, err)
	}
	st.cur.Store(&currentToken{id: id, hash: next.Hash})
	s.markKnown(src, st)
	return s.publicURL + "/hooks/" + string(src) + "/" + token, nil
}

// reloadAfterFailure re-reads src's current row after a rotation whose
// Write failed, in case the commit happened anyway, so memory never keeps
// a replaced hash. If the read fails too, the source is marked unknown and
// refuses every token, failing closed, until Load or the next Status or
// CreateOrRotate reads it again; Authenticate never does (ADR 0012 §7).
// st.mu must be held.
func (s *Service) reloadAfterFailure(ctx context.Context, src Source, st *sourceState) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reloadTimeout)
	defer cancel()
	if err := s.loadLocked(ctx, src, st); err != nil {
		st.cur.Store(nil)
		st.unknown.Store(true)
		s.log.Error("monitoring: webhook token unknown after a failed rotation; the source refuses every request",
			"source", string(src), "err", err)
	}
}

// Authenticate reports whether token is the current token of src (ADR
// 0012 §7) and, when it is, returns that token's row id for Touch; a
// refusal returns 0. It reads memory only, never the database. The
// presented token is hashed and compared in constant time with the hash of
// src only, or with a fixed dummy hash when src has no token; a malformed
// token, a replaced one, one of the other source, or an unknown source is
// refused.
func (s *Service) Authenticate(src Source, token string) (id int64, ok bool) {
	var cur *currentToken
	if st, ok := s.sources[src]; ok {
		cur = st.cur.Load()
	}
	want := dummyHash[:]
	if cur != nil {
		want = cur.hash
	}
	valid := auth.ValidToken(token)
	if !valid {
		// Hash a fixed value, so a long malformed token costs no more.
		token = ""
	}
	match := subtle.ConstantTimeCompare(auth.HashToken(token), want) == 1
	if !valid || cur == nil || !match {
		return 0, false
	}
	return cur.id, true
}

// Touch stamps the last authenticated request on the token of row id, the
// id Authenticate returned for it, at most once a minute per token, keyed
// "webhook:<id>" (ADR 0001 §3, ADR 0012 §7). Taking the row id rather than
// the source means a request accepted just before a rotation stamps its
// own, now replaced, row, which the store leaves unchanged, never the new
// one. An id of 0 or less (a refused request) does nothing.
//
// Call it outside any Write. The stamp runs its own Write, bounded by 2 s
// and not cancelled with ctx; a failure is logged and ignored, as a missed
// stamp must not fail the request.
func (s *Service) Touch(ctx context.Context, id int64) {
	if id <= 0 {
		return
	}
	if store.InWrite(ctx) {
		s.log.Error("monitoring: webhook last-use stamp skipped: called inside a write transaction",
			"token_id", id)
		return
	}
	key := "webhook:" + strconv.FormatInt(id, 10)
	err := s.lastUsed.Touch(ctx, key, func(ctx context.Context, at time.Time) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), touchTimeout)
		defer cancel()
		return s.tx.Write(ctx, func(ctx context.Context) error {
			return s.repo.MarkUsed(ctx, id, at, at.Add(-touchEvery))
		})
	})
	if err != nil {
		s.log.Warn("monitoring: webhook last-use stamp failed", "token_id", id, "err", err)
	}
}
