package overview

import (
	"context"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
)

// The parts of a PartError: fixed names, which a log line may hold.
const (
	partInvestigations = "investigations"
	partCVE            = "cve"
	partDocuments      = "documents"
	partWebhooks       = "webhooks"
	partChannels       = "channels"
)

// PartError is why Status or Dashboard failed: the first part that could
// not be read (ADR 0031 decision 2).
type PartError struct {
	// Part is investigations, cve, documents, webhooks or channels.
	Part string
	// Err is the part's error. Its text may hold an adapter's, so only its
	// class and type are logged.
	Err error
}

// Error returns the part's name and the text of its error.
func (e *PartError) Error() string { return "overview: read " + e.Part + ": " + e.Err.Error() }

// Unwrap returns the part's error.
func (e *PartError) Unwrap() error { return e.Err }

// Settings are the values of the configuration the views show, passed in
// by cmd/ops-copilot (ADR 0031 decision 1).
type Settings struct {
	// Mode is cli or api, or "" when the server has no investigator; the
	// Status shows "" as ModeOff.
	Mode string
	// Budget is the budget of a run.
	Budget investigations.Budget
	// Concurrency is INVESTIGATION_CONCURRENCY.
	Concurrency int
	// DisplayTZ is DISPLAY_TZ.
	DisplayTZ string
}

// Deps are what a Service is built from. Every port is required.
type Deps struct {
	Investigations investigations.OverviewReader
	Investigator   InvestigatorState
	CVE            CVE
	Documents      Documents
	Webhooks       Webhooks
	Channels       Channels
	Scheduler      Scheduler
	// Company may hold a nil *companymcp.Proxy, which means that the
	// company MCP is not configured.
	Company  Company
	Clock    clock.Clock
	Settings Settings
}

// Service fills the views. It keeps no state, so it is safe for concurrent
// use as long as its ports are.
type Service struct {
	d Deps
}

// New returns a Service over d. It panics when a port of d is a nil
// interface.
func New(d Deps) *Service {
	for _, port := range []struct {
		name    string
		missing bool
	}{
		{"Investigations", d.Investigations == nil},
		{"Investigator", d.Investigator == nil},
		{"CVE", d.CVE == nil},
		{"Documents", d.Documents == nil},
		{"Webhooks", d.Webhooks == nil},
		{"Channels", d.Channels == nil},
		{"Scheduler", d.Scheduler == nil},
		{"Company", d.Company == nil},
		{"Clock", d.Clock == nil},
	} {
		if port.missing {
			panic("overview: New needs Deps." + port.name)
		}
	}
	if d.Settings.Mode == "" {
		d.Settings.Mode = ModeOff
	}
	return &Service{d: d}
}

// Status returns what the shell shows (ADR 0031 decision 3). It fails with
// a *PartError when a part cannot be read, and then reads no further.
func (s *Service) Status(ctx context.Context) (Status, error) {
	investigating, err := s.d.Investigations.InvestigatingCount(ctx)
	if err != nil {
		return Status{}, &PartError{Part: partInvestigations, Err: err}
	}
	urgent, err := s.d.CVE.NewUrgentCount(ctx)
	if err != nil {
		return Status{}, &PartError{Part: partCVE, Err: err}
	}
	return Status{
		DisplayTZ:         s.d.Settings.DisplayTZ,
		Investigator:      s.d.Investigator.InvestigatorState(),
		Mode:              s.d.Settings.Mode,
		Scheduler:         s.d.Scheduler.Status(),
		CompanyMCP:        s.d.Company.Status().State,
		Investigating:     investigating,
		NewUrgentFindings: urgent,
	}, nil
}

// Dashboard returns what the dashboard shows (ADR 0031 decision 4), its
// parts read one after another. It fails with a *PartError when a part
// cannot be read, and then reads no further.
func (s *Service) Dashboard(ctx context.Context) (Dashboard, error) {
	now := s.d.Clock.Now()
	runs, err := s.d.Investigations.Overview(ctx, now.Add(-alertsWindow))
	if err != nil {
		return Dashboard{}, &PartError{Part: partInvestigations, Err: err}
	}
	findings, err := s.d.CVE.Overview(ctx)
	if err != nil {
		return Dashboard{}, &PartError{Part: partCVE, Err: err}
	}
	documents, err := s.d.Documents.Totals(ctx)
	if err != nil {
		return Dashboard{}, &PartError{Part: partDocuments, Err: err}
	}
	webhooks, err := s.d.Webhooks.Calls(ctx)
	if err != nil {
		return Dashboard{}, &PartError{Part: partWebhooks, Err: err}
	}
	channels, err := s.d.Channels.Channels(ctx)
	if err != nil {
		return Dashboard{}, &PartError{Part: partChannels, Err: err}
	}
	return Dashboard{
		DisplayTZ:      s.d.Settings.DisplayTZ,
		Now:            now,
		Investigations: runs,
		Limit:          s.d.Settings.Concurrency,
		Budget:         s.d.Settings.Budget,
		CVE:            findings,
		Documents:      documents,
		Webhooks:       webhooks,
		Channels:       withoutTargets(channels),
	}, nil
}

// withoutTargets returns channels as the dashboard shows them, without
// their targets (ADR 0031 decision 11).
func withoutTargets(channels []notify.ChannelStatus) []Channel {
	out := make([]Channel, 0, len(channels))
	for _, c := range channels {
		out = append(out, Channel{
			Channel:        c.Channel,
			State:          c.State,
			FailedAttempts: c.FailedAttempts,
			LastAt:         c.LastAt,
		})
	}
	return out
}
