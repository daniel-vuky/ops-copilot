package httpapi

import (
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

// The JSON answers (ADR 0020 decision 16, ADR 0018 decision 10). The web
// client's types (web/src/api/types.ts) have the same members.

// listJSON is the answer of GET /api/cve/findings. Stack and Tiles are nil,
// and left out, when the page's offset is not 0.
type listJSON struct {
	DisplayTZ string        `json:"display_tz"`
	Scan      scanJSON      `json:"scan"`
	Stack     *stackJSON    `json:"stack,omitempty"`
	Tiles     *tilesJSON    `json:"tiles,omitempty"`
	Counts    countsJSON    `json:"counts"`
	ZeroWire  listZeroWire  `json:"zero_wire"`
	Findings  []findingJSON `json:"findings"`
	Total     int           `json:"total"`
}

// scanJSON is the scan status of the list. NextAt is null only when the
// scan kind has no next run.
type scanJSON struct {
	LastAt   *string `json:"last_at"`
	FailedAt *string `json:"failed_at"`
	NextAt   *string `json:"next_at"`
	Active   bool    `json:"active"`
}

// stackJSON is the stack summary of the first page.
type stackJSON struct {
	Projects        int              `json:"projects"`
	Packages        int              `json:"packages"`
	NotScannedTotal int              `json:"not_scanned_total"`
	NotScanned      []notScannedJSON `json:"not_scanned"`
}

// notScannedJSON is one stack entry a scan does not query.
type notScannedJSON struct {
	ProjectID int64  `json:"project_id"`
	Project   string `json:"project"`
	Ecosystem string `json:"ecosystem"`
	Name      string `json:"name"`
	Reason    string `json:"reason"`
}

// tilesJSON is the per-band counts of the first page, every band present.
type tilesJSON struct {
	Critical countsJSON `json:"critical"`
	High     countsJSON `json:"high"`
	Medium   countsJSON `json:"medium"`
	Low      countsJSON `json:"low"`
}

// countsJSON counts findings by tab.
type countsJSON struct {
	Open    int `json:"open"`
	New     int `json:"new"`
	Ignored int `json:"ignored"`
}

// listZeroWire is the Zero Wire part of the list (ADR 0018 decision 10).
type listZeroWire struct {
	Enabled    bool    `json:"enabled"`
	FetchedAt  *string `json:"fetched_at"`
	MatchCount int     `json:"match_count"`
}

// findingZeroWire is the Zero Wire part of the one-finding answer.
type findingZeroWire struct {
	Enabled   bool    `json:"enabled"`
	FetchedAt *string `json:"fetched_at"`
}

// findingJSON is one finding (ADR 0020 decision 16).
type findingJSON struct {
	ID          int64         `json:"id"`
	ProjectID   int64         `json:"project_id"`
	Project     string        `json:"project"`
	Severity    string        `json:"severity"`
	AdvisoryID  string        `json:"advisory_id"`
	Aliases     []string      `json:"aliases"`
	Summary     string        `json:"summary"`
	Ecosystem   string        `json:"ecosystem"`
	Package     string        `json:"package"`
	Installed   string        `json:"installed"`
	Guessed     bool          `json:"guessed"`
	Fixed       *string       `json:"fixed"`
	Source      string        `json:"source"`
	FirstSeenAt string        `json:"first_seen_at"`
	State       string        `json:"state"`
	New         bool          `json:"new"`
	ResolvedAt  *string       `json:"resolved_at"`
	Ignored     *ignoredJSON  `json:"ignored"`
	ZeroWire    *zeroWireMark `json:"zero_wire"`
}

// ignoredJSON is who ignored a finding, when and why.
type ignoredJSON struct {
	By     string `json:"by"`
	At     string `json:"at"`
	Reason string `json:"reason"`
}

// zeroWireMark is a finding's briefing (ADR 0018 decision 10).
type zeroWireMark struct {
	Slug       string `json:"slug"`
	Title      string `json:"title"`
	ReviewedOn string `json:"reviewed_on"`
}

// oneFindingJSON is the answer of GET /api/cve/findings/{id}.
type oneFindingJSON struct {
	DisplayTZ string          `json:"display_tz"`
	Finding   findingJSON     `json:"finding"`
	ZeroWire  findingZeroWire `json:"zero_wire"`
}

// changedJSON is the answer of ignore and reopen.
type changedJSON struct {
	DisplayTZ string      `json:"display_tz"`
	Finding   findingJSON `json:"finding"`
}

// projectsJSON is the answer of GET /api/cve/projects.
type projectsJSON struct {
	Projects []projectCountJSON `json:"projects"`
}

// projectCountJSON is one project's open and New findings.
type projectCountJSON struct {
	ProjectID int64 `json:"project_id"`
	Open      int   `json:"open"`
	New       int   `json:"new"`
}

// reviewedOnLayout is the layout of reviewed_on (ADR 0018 decision 10).
const reviewedOnLayout = "2006-01-02"

// rfc3339 formats t in UTC as RFC 3339.
func rfc3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// optTime formats t, or returns nil for null.
func optTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := rfc3339(*t)
	return &s
}

// toFinding returns the JSON form of f.
func toFinding(f cve.FindingView) findingJSON {
	out := findingJSON{
		ID:          f.ID,
		ProjectID:   f.ProjectID,
		Project:     f.Project,
		Severity:    string(f.Severity),
		AdvisoryID:  f.AdvisoryID,
		Aliases:     append(make([]string, 0, len(f.Aliases)), f.Aliases...),
		Summary:     f.Summary,
		Ecosystem:   string(f.Ecosystem),
		Package:     f.Package,
		Installed:   f.Installed,
		Guessed:     f.Guessed,
		Fixed:       f.Fixed,
		Source:      f.Source,
		FirstSeenAt: rfc3339(f.FirstSeenAt),
		State:       string(f.State),
		New:         f.New,
		ResolvedAt:  optTime(f.ResolvedAt),
	}
	if f.IgnoredAt != nil {
		out.Ignored = &ignoredJSON{By: f.IgnoredBy, At: rfc3339(*f.IgnoredAt), Reason: f.IgnoreReason}
	}
	if f.ZeroWire != nil {
		out.ZeroWire = &zeroWireMark{
			Slug:       f.ZeroWire.Slug,
			Title:      f.ZeroWire.Title,
			ReviewedOn: f.ZeroWire.ReviewedAt.UTC().Format(reviewedOnLayout),
		}
	}
	return out
}

// toFindings returns the JSON form of fs, never nil.
func toFindings(fs []cve.FindingView) []findingJSON {
	out := make([]findingJSON, 0, len(fs))
	for _, f := range fs {
		out = append(out, toFinding(f))
	}
	return out
}

// toCounts returns the JSON form of c.
func toCounts(c cve.StateCounts) countsJSON {
	return countsJSON{Open: c.Open, New: c.New, Ignored: c.Ignored}
}

// toList returns the JSON form of r; zeroWire is ZERO_WIRE_ENABLED and
// first whether the page's offset is 0, the only page with stack and
// tiles (ADR 0020 decision 16).
func toList(r cve.ListResult, displayTZ string, zeroWire, first bool) listJSON {
	out := listJSON{
		DisplayTZ: displayTZ,
		Scan: scanJSON{
			LastAt:   optTime(r.Scan.LastAt),
			FailedAt: optTime(r.Scan.FailedAt),
			Active:   r.Scan.Active,
		},
		Counts: toCounts(r.Counts),
		ZeroWire: listZeroWire{
			Enabled:    zeroWire,
			FetchedAt:  optTime(r.ZeroWireFetchedAt),
			MatchCount: r.ZeroWireMatch,
		},
		Findings: toFindings(r.Findings),
		Total:    r.Total,
	}
	if !r.Scan.NextAt.IsZero() {
		out.Scan.NextAt = optTime(&r.Scan.NextAt)
	}
	if first {
		var stack cve.StackSummary
		if r.Stack != nil {
			stack = *r.Stack
		}
		out.Stack = toStack(stack)
		out.Tiles = &tilesJSON{
			Critical: toCounts(r.Tiles[cve.Critical]),
			High:     toCounts(r.Tiles[cve.High]),
			Medium:   toCounts(r.Tiles[cve.Medium]),
			Low:      toCounts(r.Tiles[cve.Low]),
		}
	}
	return out
}

// toStack returns the JSON form of s, its list never nil.
func toStack(s cve.StackSummary) *stackJSON {
	st := &stackJSON{
		Projects:        s.Projects,
		Packages:        s.Packages,
		NotScannedTotal: s.NotScannedTotal,
		NotScanned:      make([]notScannedJSON, 0, len(s.NotScanned)),
	}
	for _, n := range s.NotScanned {
		st.NotScanned = append(st.NotScanned, notScannedJSON{
			ProjectID: n.ProjectID,
			Project:   n.Project,
			Ecosystem: string(n.Ecosystem),
			Name:      n.Name,
			Reason:    n.Reason,
		})
	}
	return st
}
