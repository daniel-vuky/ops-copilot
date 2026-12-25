package overview_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/overview"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// The types cmd/ops-copilot passes to New implement the ports.
var (
	_ overview.InvestigatorState = (*investigations.RunService)(nil)
	_ overview.CVE               = (*cve.Service)(nil)
	_ overview.Documents         = (*knowledge.Service)(nil)
	_ overview.Webhooks          = (*monitoring.Service)(nil)
	_ overview.Channels          = (*notify.Service)(nil)
	_ overview.Scheduler         = (*jobs.Scheduler)(nil)
	_ overview.Company           = (*companymcp.Proxy)(nil)
)

// testNow is the time of the fixed clock.
var testNow = time.Date(2026, 12, 25, 2, 38, 0, 0, time.UTC)

type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time { return c.now }

// fakes are the ports of these tests. reads records the parts read, in
// order; the part named fail fails with err.
type fakes struct {
	reads []string
	fail  string
	err   error

	since         time.Time
	investigation investigations.Overview
	investigating int64
	cve           cve.Overview
	urgent        int64
	documents     knowledge.Totals
	webhooks      []monitoring.SourceCalls
	channels      []notify.ChannelStatus
	scheduler     jobs.Status
}

func (f *fakes) read(part string) error {
	f.reads = append(f.reads, part)
	if part == f.fail {
		return f.err
	}
	return nil
}

type fakeInvestigations struct{ *fakes }

func (f fakeInvestigations) Overview(_ context.Context, since time.Time) (investigations.Overview, error) {
	f.since = since
	return f.investigation, f.read("investigations")
}

func (f fakeInvestigations) InvestigatingCount(context.Context) (int64, error) {
	return f.investigating, f.read("investigations")
}

type fakeInvestigator struct{}

func (fakeInvestigator) InvestigatorState() investigations.InvestigatorState {
	return investigations.InvestigatorReady
}

type fakeCVE struct{ *fakes }

func (f fakeCVE) Overview(context.Context) (cve.Overview, error) { return f.cve, f.read("cve") }

func (f fakeCVE) NewUrgentCount(context.Context) (int64, error) { return f.urgent, f.read("cve") }

type fakeDocuments struct{ *fakes }

func (f fakeDocuments) Totals(context.Context) (knowledge.Totals, error) {
	return f.documents, f.read("documents")
}

type fakeWebhooks struct{ *fakes }

func (f fakeWebhooks) Calls(context.Context) ([]monitoring.SourceCalls, error) {
	return f.webhooks, f.read("webhooks")
}

type fakeChannels struct{ *fakes }

func (f fakeChannels) Channels(context.Context) ([]notify.ChannelStatus, error) {
	return f.channels, f.read("channels")
}

type fakeScheduler struct{ *fakes }

func (f fakeScheduler) Status() jobs.Status { return f.scheduler }

type fakeCompany struct{}

func (fakeCompany) Status() companymcp.Status {
	return companymcp.Status{State: companymcp.StateReachable}
}

var testSettings = overview.Settings{
	Mode:        "cli",
	Budget:      investigations.Budget{Tokens: 200000, Turns: 30, Time: 10 * time.Minute},
	Concurrency: 2,
	DisplayTZ:   "Asia/Ho_Chi_Minh",
}

func deps(f *fakes) overview.Deps {
	return overview.Deps{
		Investigations: fakeInvestigations{f},
		Investigator:   fakeInvestigator{},
		CVE:            fakeCVE{f},
		Documents:      fakeDocuments{f},
		Webhooks:       fakeWebhooks{f},
		Channels:       fakeChannels{f},
		Scheduler:      fakeScheduler{f},
		Company:        fakeCompany{},
		Clock:          fixedClock{testNow},
		Settings:       testSettings,
	}
}

func TestNewPanicsOnANilPort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		clear func(*overview.Deps)
	}{
		{"Investigations", func(d *overview.Deps) { d.Investigations = nil }},
		{"Investigator", func(d *overview.Deps) { d.Investigator = nil }},
		{"CVE", func(d *overview.Deps) { d.CVE = nil }},
		{"Documents", func(d *overview.Deps) { d.Documents = nil }},
		{"Webhooks", func(d *overview.Deps) { d.Webhooks = nil }},
		{"Channels", func(d *overview.Deps) { d.Channels = nil }},
		{"Scheduler", func(d *overview.Deps) { d.Scheduler = nil }},
		{"Company", func(d *overview.Deps) { d.Company = nil }},
		{"Clock", func(d *overview.Deps) { d.Clock = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d := deps(&fakes{})
			tt.clear(&d)
			defer func() {
				msg, _ := recover().(string)
				if !strings.Contains(msg, tt.name) {
					t.Errorf("panic = %q, want one naming %s", msg, tt.name)
				}
			}()
			overview.New(d)
		})
	}
}

func TestStatus(t *testing.T) {
	t.Parallel()

	lastRun := testNow.Add(-time.Minute)
	f := &fakes{investigating: 1, urgent: 2, scheduler: jobs.Status{Running: true, LastRunAt: &lastRun}}
	got, err := overview.New(deps(f)).Status(t.Context())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	want := overview.Status{
		DisplayTZ:         "Asia/Ho_Chi_Minh",
		Investigator:      investigations.InvestigatorReady,
		Mode:              "cli",
		Scheduler:         jobs.Status{Running: true, LastRunAt: &lastRun},
		CompanyMCP:        companymcp.StateReachable,
		Investigating:     1,
		NewUrgentFindings: 2,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Status = %+v, want %+v", got, want)
	}
	// Every page polls it, so it reads no other part.
	if want := []string{"investigations", "cve"}; !slices.Equal(f.reads, want) {
		t.Errorf("parts read = %v, want %v", f.reads, want)
	}
}

func TestStatusWithoutInvestigatorOrCompany(t *testing.T) {
	t.Parallel()

	d := deps(&fakes{})
	d.Settings.Mode = ""
	d.Company = (*companymcp.Proxy)(nil)
	got, err := overview.New(d).Status(t.Context())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if got.Mode != "off" {
		t.Errorf("Mode = %q, want off", got.Mode)
	}
	if got.CompanyMCP != companymcp.StateOff {
		t.Errorf("CompanyMCP = %q, want off", got.CompanyMCP)
	}
}

func TestDashboard(t *testing.T) {
	t.Parallel()

	at := testNow.Add(-time.Hour)
	f := &fakes{
		investigation: investigations.Overview{NewRelic: 3, Azure: 1, Investigating: 1, Queued: 4},
		cve:           cve.Overview{New: cve.NewCounts{High: 2}},
		documents:     knowledge.Totals{Count: 128, SizeBytes: 77594624, WithoutText: 3},
		webhooks:      []monitoring.SourceCalls{{Source: monitoring.SourceNewRelic, Set: true, LastAcceptedAt: &at}},
		channels: []notify.ChannelStatus{{
			Channel: notify.Email, Configured: true, Target: "smtp.example.com", State: notify.StatusRetrying,
			FailedAttempts: 2, LastAt: &at, Pending: true,
		}},
	}
	got, err := overview.New(deps(f)).Dashboard(t.Context())
	if err != nil {
		t.Fatalf("Dashboard: %v", err)
	}
	want := overview.Dashboard{
		DisplayTZ:      "Asia/Ho_Chi_Minh",
		Now:            testNow,
		Investigations: f.investigation,
		Limit:          2,
		Budget:         testSettings.Budget,
		CVE:            f.cve,
		Documents:      f.documents,
		Webhooks:       f.webhooks,
		Channels: []overview.Channel{{
			Channel: notify.Email, State: notify.StatusRetrying, FailedAttempts: 2, LastAt: &at,
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Dashboard = %+v, want %+v", got, want)
	}
	if want := testNow.Add(-24 * time.Hour); !f.since.Equal(want) {
		t.Errorf("alerts counted since %v, want %v", f.since, want)
	}
	if want := []string{"investigations", "cve", "documents", "webhooks", "channels"}; !slices.Equal(f.reads, want) {
		t.Errorf("parts read = %v, want %v", f.reads, want)
	}
}

// TestFirstFailingPartStopsTheRest checks that a part that fails is named
// and that nothing after it is read: there is no partial answer (ADR 0031
// decision 2).
func TestFirstFailingPartStopsTheRest(t *testing.T) {
	t.Parallel()

	status := func(s *overview.Service, ctx context.Context) (any, error) { return s.Status(ctx) }
	dashboard := func(s *overview.Service, ctx context.Context) (any, error) { return s.Dashboard(ctx) }
	tests := []struct {
		name  string
		read  func(*overview.Service, context.Context) (any, error)
		zero  any
		parts []string
	}{
		{"Status", status, overview.Status{}, []string{"investigations", "cve"}},
		{"Dashboard", dashboard, overview.Dashboard{}, []string{"investigations", "cve", "documents", "webhooks", "channels"}},
	}
	for _, tt := range tests {
		for i, part := range tt.parts {
			t.Run(tt.name+"/"+part, func(t *testing.T) {
				t.Parallel()

				cause := errors.New("database is locked")
				f := &fakes{fail: part, err: cause}
				got, err := tt.read(overview.New(deps(f)), t.Context())
				partErr, ok := errors.AsType[*overview.PartError](err)
				if !ok {
					t.Fatalf("err = %v, want a *PartError", err)
				}
				if partErr.Part != part {
					t.Errorf("Part = %q, want %q", partErr.Part, part)
				}
				if !errors.Is(err, cause) {
					t.Errorf("err = %v does not wrap the cause", err)
				}
				if want := tt.parts[:i+1]; !slices.Equal(f.reads, want) {
					t.Errorf("parts read = %v, want %v", f.reads, want)
				}
				if !reflect.DeepEqual(got, tt.zero) {
					t.Errorf("answer = %+v, want the zero value", got)
				}
			})
		}
	}
}

// TestViewsHaveNoSecretField walks the view types: none has a field for a
// path hint, a last 4, a target or an error text (ADR 0031 decision 1).
func TestViewsHaveNoSecretField(t *testing.T) {
	t.Parallel()

	banned := []string{"hint", "last4", "target", "err", "token", "recipient", "email"}
	allowed := map[string]bool{
		// Token counts, not a token.
		"Spend.Tokens":  true,
		"Budget.Tokens": true,
	}
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(typ reflect.Type) {
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice:
			walk(typ.Elem())
			return
		case reflect.Struct:
		default:
			return
		}
		if seen[typ] || typ == reflect.TypeFor[time.Time]() {
			return
		}
		seen[typ] = true
		for f := range typ.Fields() {
			name := typ.Name() + "." + f.Name
			for _, b := range banned {
				if strings.Contains(strings.ToLower(f.Name), b) && !allowed[name] {
					t.Errorf("%s: a view must not have such a field", name)
				}
			}
			walk(f.Type)
		}
	}
	walk(reflect.TypeFor[overview.Status]())
	walk(reflect.TypeFor[overview.Dashboard]())
	if !seen[reflect.TypeFor[overview.Channel]()] {
		t.Error("the walk did not reach Channel")
	}
}
