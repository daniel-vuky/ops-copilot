package cve

import (
	"strconv"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

// bandsDescending lists the bands from the highest, the order the
// notification names them in.
var bandsDescending = [...]Severity{Critical, High, Medium, Low}

// NotificationFor returns the new-findings notification of project
// projectID (ADR 0020 decision 13, ADR 0004 §5), counts being its New
// findings by band. The name first passes filter (secretfilter.Text with
// no exemptions); a filter error, a nil filter or an empty result names
// the project "project <id>" instead. Nothing from OSV or Zero Wire goes
// into it (ADR 0018 decision 1); the notify sanitiser of ADR 0017 decision
// 14 runs later, when the message is built. counts holds at least one
// positive band; the caller queues only for projects in Changes.New.
func NotificationFor(projectID int64, name string, counts map[Severity]int, filter func(string) (string, error)) notify.Notification {
	id := strconv.FormatInt(projectID, 10)
	label := "project " + id
	if filter != nil {
		if out, err := filter(name); err == nil && out != "" {
			label = out
		}
	}

	total := 0
	var top Severity
	var parts []string
	for _, b := range bandsDescending {
		n := counts[b]
		if n <= 0 {
			continue
		}
		if top == "" {
			top = b
		}
		total += n
		parts = append(parts, strconv.Itoa(n)+" "+string(b))
	}
	noun := "findings"
	if total == 1 {
		noun = "finding"
	}

	return notify.Notification{
		Kind:     notify.KindCVE,
		Title:    "New CVE findings in " + label,
		Severity: string(top),
		Project:  label,
		Summary:  strconv.Itoa(total) + " new " + noun + ": " + strings.Join(parts, ", ") + ".",
		LinkPath: "/cve/projects/" + id,
	}
}
