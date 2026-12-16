package cve_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

// passFilter returns its text unchanged.
func passFilter(s string) (string, error) { return s, nil }

func TestNotificationText(t *testing.T) {
	t.Run("several findings", func(t *testing.T) {
		n := cve.NotificationFor(7, "shop", map[cve.Severity]int{cve.High: 2, cve.Low: 1}, passFilter)
		want := notify.Notification{
			Kind:     notify.KindCVE,
			Title:    "New CVE findings in shop",
			Severity: "high",
			Project:  "shop",
			Summary:  "3 new findings: 2 high, 1 low.",
			LinkPath: "/cve/projects/7",
		}
		if n != want {
			t.Errorf("notification = %+v, want %+v", n, want)
		}
	})

	t.Run("one finding", func(t *testing.T) {
		n := cve.NotificationFor(7, "shop", map[cve.Severity]int{cve.Critical: 1}, passFilter)
		if n.Summary != "1 new finding: 1 critical." || n.Severity != "critical" {
			t.Errorf("summary %q severity %q", n.Summary, n.Severity)
		}
	})

	t.Run("every band, in order; zero counts left out", func(t *testing.T) {
		counts := map[cve.Severity]int{cve.Low: 4, cve.Medium: 3, cve.High: 0, cve.Critical: 1}
		n := cve.NotificationFor(12, "shop", counts, passFilter)
		if n.Summary != "8 new findings: 1 critical, 3 medium, 4 low." || n.Severity != "critical" || n.LinkPath != "/cve/projects/12" {
			t.Errorf("notification = %+v", n)
		}
		if !notify.ValidLinkPath(n.LinkPath) {
			t.Errorf("link path %q is not valid", n.LinkPath)
		}
	})

	t.Run("the name passes the filter", func(t *testing.T) {
		var seen string
		filter := func(s string) (string, error) {
			seen = s
			return strings.ReplaceAll(s, "sk_live_x", "[redacted]"), nil
		}
		n := cve.NotificationFor(7, "shop sk_live_x", map[cve.Severity]int{cve.Low: 1}, filter)
		if seen != "shop sk_live_x" {
			t.Errorf("filter saw %q", seen)
		}
		if n.Title != "New CVE findings in shop [redacted]" || n.Project != "shop [redacted]" {
			t.Errorf("title %q project %q", n.Title, n.Project)
		}
	})

	t.Run("a filter error names the project by id", func(t *testing.T) {
		filter := func(string) (string, error) { return "leak", errors.New("filter failed") }
		n := cve.NotificationFor(7, "shop", map[cve.Severity]int{cve.Low: 1}, filter)
		if n.Title != "New CVE findings in project 7" || n.Project != "project 7" {
			t.Errorf("title %q project %q", n.Title, n.Project)
		}
	})

	t.Run("no filter names the project by id", func(t *testing.T) {
		n := cve.NotificationFor(7, "shop", map[cve.Severity]int{cve.Low: 1}, nil)
		if n.Title != "New CVE findings in project 7" || n.Project != "project 7" {
			t.Errorf("title %q project %q", n.Title, n.Project)
		}
	})

	t.Run("a name the filter empties names the project by id", func(t *testing.T) {
		filter := func(string) (string, error) { return "", nil }
		n := cve.NotificationFor(7, "shop", map[cve.Severity]int{cve.Low: 1}, filter)
		if n.Title != "New CVE findings in project 7" || n.Project != "project 7" {
			t.Errorf("title %q project %q", n.Title, n.Project)
		}
	})

	t.Run("kind cve and no author", func(t *testing.T) {
		n := cve.NotificationFor(7, "shop", map[cve.Severity]int{cve.Low: 1}, passFilter)
		if n.Kind != notify.KindCVE || n.CreatedBy != "" {
			t.Errorf("kind %q created by %q", n.Kind, n.CreatedBy)
		}
	})
}
