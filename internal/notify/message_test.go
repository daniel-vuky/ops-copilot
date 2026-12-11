package notify_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

func TestPrepareSanitisesEveryField(t *testing.T) {
	t.Parallel()
	n := notify.Notification{
		Kind:      notify.KindCVE,
		Title:     "New CVE on evil.example\nsecond line",
		Severity:  "high",
		Project:   "Payments www.evil.example",
		Summary:   "See https://evil.example/x and https://ops.example.com/cves/3.\nmail me@evil.example",
		LinkPath:  "/settings",
		CreatedBy: "admin@example.com",
	}
	got, err := notify.Prepare(n, origin)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	want := notify.Message{
		Title:    "New CVE on " + removed + " second line",
		Severity: "high",
		Project:  "Payments " + removed,
		Summary:  "See " + removed + " and https://ops.example.com/cves/3.\nmail " + removed,
		Link:     "https://ops.example.com/settings",
	}
	if got != want {
		t.Errorf("Prepare = %#v, want %#v", got, want)
	}
}

func TestPrepareTestMessageUnchanged(t *testing.T) {
	t.Parallel()
	const (
		title   = "Test notification"
		summary = "This is a test message from Ops Copilot, sent from Settings by an admin."
	)
	got, err := notify.Prepare(notify.Notification{
		Kind: notify.KindTest, Title: title, Summary: summary, LinkPath: "/settings",
	}, origin)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	want := notify.Message{Title: title, Summary: summary, Link: origin + "/settings"}
	if got != want {
		t.Errorf("Prepare = %#v, want %#v", got, want)
	}
}

func TestPrepareNoLink(t *testing.T) {
	t.Parallel()
	got, err := notify.Prepare(notify.Notification{Kind: notify.KindAdmin, Title: "t"}, origin)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if got.Link != "" {
		t.Errorf("Link = %q, want empty", got.Link)
	}
}

// The link is added after sanitising, so the sanitiser never sees it and
// never removes it, whatever the origin's port.
func TestPrepareLinkWithPortedOrigin(t *testing.T) {
	t.Parallel()
	const ported = "https://ops.example.com:8443"
	got, err := notify.Prepare(notify.Notification{
		Kind: notify.KindTest, Title: "t", LinkPath: "/investigations/12",
	}, ported)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if want := ported + "/investigations/12"; got.Link != want {
		t.Errorf("Link = %q, want %q", got.Link, want)
	}
}

// The cut happens inside Sanitize, before link replacement: an on-origin
// link that ends past the bound is never truncated into a different host
// after it was kept, and a field may end longer than its bound.
func TestPrepareCutsOnlyInsideSanitize(t *testing.T) {
	t.Parallel()
	// The title's link token starts inside the bound and ends past it. The
	// cut inside Sanitize leaves "https://ops.exam...", a look-alike host,
	// before the token stage, which removes it.
	title := strings.Repeat("x", 180) + " https://ops.example.com/investigations/12"
	got, err := notify.Prepare(notify.Notification{Kind: notify.KindCVE, Title: title}, origin)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if want := strings.Repeat("x", 180) + " " + removed + "..."; got.Title != want {
		t.Errorf("Title = %q, want %q", got.Title, want)
	}
	// Cut inside the path, the token is still on origin and kept whole.
	title = strings.Repeat("x", 170) + " https://ops.example.com/investigations/12"
	got, err = notify.Prepare(notify.Notification{Kind: notify.KindCVE, Title: title}, origin)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if want := strings.Repeat("x", 170) + " https://ops.example.com/in..."; got.Title != want {
		t.Errorf("Title = %q, want %q", got.Title, want)
	}

	// Many short links grow past the bound on replacement; Prepare does not
	// cut again.
	project := strings.Repeat("a.bc ", 80) // 400 bytes
	got, err = notify.Prepare(notify.Notification{Kind: notify.KindCVE, Title: "t", Project: project}, origin)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if wantP := strings.Repeat(removed+" ", 80); got.Project != wantP {
		t.Errorf("Project = %d bytes, want %d bytes of replacements", len(got.Project), len(wantP))
	}
	if len(got.Project) <= notify.MaxProjectBytes {
		t.Errorf("Project = %d bytes, want over the bound (no cut after Sanitize)", len(got.Project))
	}
}

func TestPrepareBoundsPerField(t *testing.T) {
	t.Parallel()
	got, err := notify.Prepare(notify.Notification{
		Kind:     notify.KindCVE,
		Title:    strings.Repeat("t", 300),
		Severity: strings.Repeat("s", 300),
		Project:  strings.Repeat("p", 500),
		Summary:  strings.Repeat("y", 5000),
	}, origin)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if want := strings.Repeat("t", 197) + "..."; got.Title != want {
		t.Errorf("Title = %d bytes, want 200 ending in ...", len(got.Title))
	}
	if want := strings.Repeat("s", 300); got.Severity != want {
		t.Errorf("Severity = %d bytes, want 300 (no bound)", len(got.Severity))
	}
	if want := strings.Repeat("p", 397) + "..."; got.Project != want {
		t.Errorf("Project = %d bytes, want 400 ending in ...", len(got.Project))
	}
	if want := strings.Repeat("y", 3997) + "..."; got.Summary != want {
		t.Errorf("Summary = %d bytes, want 4000 ending in ...", len(got.Summary))
	}
}

func TestPrepareOneLineFields(t *testing.T) {
	t.Parallel()
	got, err := notify.Prepare(notify.Notification{
		Kind:     notify.KindCVE,
		Title:    "a\nb\r\nBcc: x",
		Severity: "hi\ngh",
		Project:  "p\nq",
		Summary:  "line 1\nline 2",
	}, origin)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if got.Title != "a b  Bcc: x" || got.Severity != "hi gh" || got.Project != "p q" {
		t.Errorf("one-line fields = %q, %q, %q", got.Title, got.Severity, got.Project)
	}
	if got.Summary != "line 1\nline 2" {
		t.Errorf("Summary = %q, want its LF kept", got.Summary)
	}
}

func TestPrepareFailsClosed(t *testing.T) {
	t.Parallel()
	ok := notify.Notification{Kind: notify.KindCVE, Title: "t", Summary: "s", LinkPath: "/settings"}
	tests := []struct {
		name      string
		edit      func(*notify.Notification)
		publicURL string
	}{
		{"protocol-relative link path", func(n *notify.Notification) { n.LinkPath = "//evil.example" }, origin},
		{"link path with query", func(n *notify.Notification) { n.LinkPath = "/a?b" }, origin},
		{"link path without slash", func(n *notify.Notification) { n.LinkPath = "settings" }, origin},
		{"invalid UTF-8 title", func(n *notify.Notification) { n.Title = "a\xffb" }, origin},
		{"invalid UTF-8 severity", func(n *notify.Notification) { n.Severity = "\xff" }, origin},
		{"invalid UTF-8 project", func(n *notify.Notification) { n.Project = "\xff" }, origin},
		{"invalid UTF-8 summary", func(n *notify.Notification) { n.Summary = "\xff" }, origin},
		{"summary over the field bound", func(n *notify.Notification) {
			n.Summary = strings.Repeat("y", notify.MaxSanitizeField+1)
		}, origin},
		{"non-canonical PUBLIC_URL", func(*notify.Notification) {}, "https://ops.example.com/"},
		{"http PUBLIC_URL", func(*notify.Notification) {}, "http://ops.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			n := ok
			tt.edit(&n)
			got, err := notify.Prepare(n, tt.publicURL)
			if !errors.Is(err, notify.ErrSanitize) {
				t.Fatalf("Prepare error = %v, want ErrSanitize", err)
			}
			if got != (notify.Message{}) {
				t.Errorf("Prepare = %#v, want the zero Message", got)
			}
		})
	}
}
