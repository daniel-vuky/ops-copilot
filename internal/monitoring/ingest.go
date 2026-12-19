package monitoring

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// Outcome is what Ingest did with an alert event (ADR 0015 §9).
type Outcome string

// The four outcomes of ADR 0015 §9.
const (
	// OutcomeOpened: no recent investigation had the alert's dedupe key
	// and the event fires, so an investigation was opened.
	OutcomeOpened Outcome = "opened"
	// OutcomeAttached: a firing event was attached to a recent
	// investigation.
	OutcomeAttached Outcome = "attached"
	// OutcomeResolved: a resolved event was attached to a recent
	// investigation.
	OutcomeResolved Outcome = "resolved"
	// OutcomeDropped: a resolved event matched no recent investigation, so
	// nothing was written (ADR 0004 §3).
	OutcomeDropped Outcome = "dropped"
)

// Result is what Ingest did with one alert event (ADR 0015 §1).
type Result struct {
	Outcome Outcome
	// InvestigationID is the investigation opened or attached to; 0 for
	// OutcomeDropped.
	InvestigationID int64
}

// AlertMatcher returns the project an alert belongs to from its resource
// names (ADR 0015 §10). *projects.Service implements it; it runs inside
// the caller's Write, with that Write's ctx, and its error text never
// holds a name.
type AlertMatcher interface {
	MatchAlert(ctx context.Context, kind projects.ResourceKind, names []string) (int64, error)
}

// Bounds of ingest (ADR 0015 §2, §7, §8 and §12).
const (
	// dedupeWindow is how far back an event looks for an investigation
	// with its dedupe key.
	dedupeWindow = 24 * time.Hour
	// maxTitleChars bounds the stored title, in characters.
	maxTitleChars = 200
	// maxIncidentRefBytes bounds the stored incident_ref.
	maxIncidentRefBytes = 256
	// maxLoggedRefBytes bounds the incident_ref of a dropped line.
	maxLoggedRefBytes = 128
)

// memberBody is the member an *InvalidPayloadError names when the secret
// filter refuses the whole body.
const memberBody = "body"

// Fixed errors of Ingest that are not the payload's fault: the service is
// not wired for the source. Neither matches ErrInvalidPayload.
var (
	errNoParser = errors.New("monitoring: ingest: no parser for the alert source")
	errNotWired = errors.New("monitoring: ingest: no investigations repository or alert matcher")
)

// filterPayload is the secret filter of every alert payload: ADR 0012 §10
// with zero Options, as alert payloads take no exemption.
func filterPayload(raw []byte) ([]byte, error) {
	return secretfilter.JSON(raw, secretfilter.Options{})
}

// ingestEvent is one alert event as Ingest prepared it for its Write.
type ingestEvent struct {
	src  Source
	kind projects.ResourceKind
	// key is the dedupe key over the raw incident id (ADR 0015 §8).
	key      string
	state    State
	severity Severity
	// resources are the raw resource names; they go to MatchAlert only.
	resources []string
	// title and ref are the display text, from the filtered payload.
	title, ref string
	// payload is the filtered JSON stored with the event.
	payload []byte
}

// Ingest records one alert event of src from its raw payload (ADR 0015
// §7 step 4 to §9). It parses raw; passes it through the secret filter;
// reads the title and incident_ref from the filtered bytes only, with
// every Unicode Cc, Cf, Zl and Zp character replaced by a space and cut to
// 200 characters and 256 bytes; then, in one Write that reads "now" from
// the clock, opens an investigation, attaches the event to the newest one
// with the same dedupe key opened in the last 24 hours, or drops a
// resolved event that has none. Opening an investigation also queues its
// first run through Runs, when set, in the same Write; Runs.Created is
// called after the Write commits (ADR 0024 §7). An accepted event logs one
// info line.
//
// An error matching ErrInvalidPayload is permanent: the parser refused the
// payload, or the filter refused it with secretfilter.ErrInput (then an
// *InvalidPayloadError names "body" and the error matches ErrInput too).
// Any other error may pass on a retry: a filter secretfilter.ErrInternal
// (wrapped, so errors.Is finds it), a store, run queue or context error, or
// a service not wired for src. No error holds text taken from raw, and Ingest logs
// none of them: the caller does.
func (s *Service) Ingest(ctx context.Context, src Source, raw []byte) (Result, error) {
	parse := s.parsers[src]
	kind, known := resourceKind(src)
	if parse == nil || !known {
		return Result{}, errNoParser
	}
	if s.investigations == nil || s.projects == nil {
		return Result{}, errNotWired
	}

	// The Alert a parser returns beside an error holds raw payload text;
	// it is dropped here, never logged or stored.
	alert, err := parse(raw)
	if err != nil {
		return Result{}, fmt.Errorf("monitoring: ingest %s alert: %w", src, err)
	}
	payload, err := s.filter(raw)
	if errors.Is(err, secretfilter.ErrInput) {
		return Result{}, fmt.Errorf("monitoring: ingest %s alert: %w: %w",
			src, &InvalidPayloadError{Member: memberBody}, err)
	}
	if err != nil {
		return Result{}, fmt.Errorf("monitoring: ingest %s alert: %w", src, err)
	}
	// The display text comes from the filtered bytes only (ADR 0012 §11).
	// This parse never fails the event: a member it cannot read gives "",
	// and the parsers fill IncidentID and Title even beside an error, such
	// as an id the filter made longer than its bound.
	shown, _ := parse(payload)

	ev := ingestEvent{
		src:       src,
		kind:      kind,
		key:       dedupeKey(src, alert.IncidentID),
		state:     alert.State,
		severity:  alert.Severity,
		resources: alert.Resources,
		title:     cutChars(displayText(shown.Title), maxTitleChars),
		ref:       cutBytes(displayText(shown.IncidentID), maxIncidentRefBytes),
		payload:   payload,
	}
	var (
		res Result
		run *investigations.Run
	)
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		r, queued, err := s.apply(ctx, ev)
		res, run = r, queued
		return err
	})
	if err != nil {
		return Result{}, fmt.Errorf("monitoring: ingest %s alert: %w", src, err)
	}
	s.logIngested(ctx, ev, res)
	if run != nil {
		s.runs.Created(ctx, *run)
	}
	return res, nil
}

// apply runs ADR 0015 §8–§10 for ev inside the caller's Write, with its
// ctx. When it opens an investigation and runs are wired, it queues the
// first run in the same Write (ADR 0024 §7) and returns it.
func (s *Service) apply(ctx context.Context, ev ingestEvent) (Result, *investigations.Run, error) {
	now := s.clock.Now()
	event := investigations.Event{
		State:    ev.state,
		Severity: ev.severity,
		At:       now,
		Payload:  ev.payload,
	}
	inv, found, err := s.investigations.FindRecent(ctx, ev.key, now.Add(-dedupeWindow))
	if err != nil {
		return Result{}, nil, err
	}
	if found {
		if err := s.investigations.Attach(ctx, inv.ID, event); err != nil {
			return Result{}, nil, err
		}
		out := OutcomeAttached
		if ev.state == StateResolved {
			out = OutcomeResolved
		}
		return Result{Outcome: out, InvestigationID: inv.ID}, nil, nil
	}
	if ev.state == StateResolved {
		return Result{Outcome: OutcomeDropped}, nil, nil
	}

	projectID, err := s.projects.MatchAlert(ctx, ev.kind, ev.resources)
	if err != nil {
		return Result{}, nil, err
	}
	opened := investigations.Investigation{
		ProjectID:   projectID,
		Source:      string(ev.src),
		DedupeKey:   ev.key,
		Severity:    ev.severity,
		Title:       ev.title,
		IncidentRef: ev.ref,
		OpenedAt:    now,
		LastEventAt: now,
	}
	id, firstEventID, err := s.investigations.Open(ctx, opened, event)
	if err != nil {
		return Result{}, nil, err
	}
	res := Result{Outcome: OutcomeOpened, InvestigationID: id}
	if s.runs == nil {
		return res, nil, nil
	}
	opened.ID = id
	run, err := s.runs.QueueFirstRun(ctx, opened, firstEventID)
	if err != nil {
		return Result{}, nil, err
	}
	return res, &run, nil
}

// logIngested writes the one info line of an accepted event (ADR 0015
// §12): source and outcome, then the investigation id, or for a dropped
// event the dedupe key and the filtered incident_ref cut to 128 bytes.
// No other payload text is logged.
func (s *Service) logIngested(ctx context.Context, ev ingestEvent, res Result) {
	const msg = "monitoring: alert ingested"
	if res.Outcome == OutcomeDropped {
		s.log.InfoContext(ctx, msg,
			"source", string(ev.src),
			"outcome", string(res.Outcome),
			"dedupe_key", ev.key,
			"incident_ref", cutBytes(ev.ref, maxLoggedRefBytes))
		return
	}
	s.log.InfoContext(ctx, msg,
		"source", string(ev.src),
		"outcome", string(res.Outcome),
		"investigation_id", res.InvestigationID)
}

// resourceKind returns the kind of resource names src's alerts carry
// (ADR 0015 §10).
func resourceKind(src Source) (projects.ResourceKind, bool) {
	switch src {
	case SourceNewRelic:
		return projects.KindNewRelicApp, true
	case SourceAzure:
		return projects.KindResourceGroup, true
	}
	return 0, false
}

// dedupeKey is hex(SHA-256(src + "\x00" + id)) over the raw incident id,
// byte for byte (ADR 0015 §8).
func dedupeKey(src Source, id string) string {
	sum := sha256.Sum256([]byte(string(src) + "\x00" + id))
	return hex.EncodeToString(sum[:])
}

// displayText returns s with every Unicode Cc, Cf, Zl and Zp character
// replaced by a space (ADR 0015 §7), so stored text holds no NUL, line
// break or invisible character.
func displayText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, s)
}

// cutChars returns s cut to its first n characters.
func cutChars(s string, n int) string {
	chars := 0
	for i := range s {
		if chars == n {
			return s[:i]
		}
		chars++
	}
	return s
}

// cutBytes returns s cut to at most n bytes, at a character boundary.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
