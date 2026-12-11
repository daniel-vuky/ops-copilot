package notify

import (
	"errors"
	"strings"
	"testing"
	"unicode"
)

func FuzzPrepare(f *testing.F) {
	f.Add("New CVE on evil.example", "high", "Payments", "See https://ops.example.com/cves/3.", "/settings")
	f.Add("x\r\nBcc: evil@example.org", "", "", "", "")
	f.Add(strings.Repeat("x", 180)+" https://ops.example.com/investigations/12", "", "", "", "")
	f.Add("ｅｖｉｌ．ｅｘａｍｐｌｅ", "low", "exa\u200bmple.com", "https://ops.example.com/<https://evil.example>", "//evil.example")
	f.Add("a", "b", "c", "d", "/a?b")
	f.Fuzz(func(t *testing.T, title, severity, project, summary, linkPath string) {
		n := Notification{
			Kind: KindCVE, Title: title, Severity: severity, Project: project,
			Summary: summary, LinkPath: linkPath,
		}
		m, err := Prepare(n, testOrigin)
		if err != nil {
			if !errors.Is(err, ErrSanitize) || m != (Message{}) {
				t.Fatalf("Prepare error = %v with %#v, want ErrSanitize and the zero Message", err, m)
			}
			return
		}
		fields := map[string]string{
			"title": m.Title, "severity": m.Severity, "project": m.Project, "summary": m.Summary,
		}
		for name, v := range fields {
			for _, tok := range strings.FieldsFunc(v, unicode.IsSpace) {
				_, core, _ := splitPunct(tok)
				if isLink(tok) && !keepLink(core, testOrigin) {
					t.Fatalf("Prepare(%#v).%s = %q, keeps link token %q", n, name, v, tok)
				}
			}
		}
		for name, v := range map[string]string{"title": m.Title, "severity": m.Severity, "project": m.Project} {
			if strings.ContainsAny(v, "\r\n") {
				t.Fatalf("Prepare(%#v).%s = %q, holds CR or LF", n, name, v)
			}
		}
		switch {
		case linkPath == "":
			if m.Link != "" {
				t.Fatalf("Prepare(%#v).Link = %q, want none", n, m.Link)
			}
		case m.Link != testOrigin+linkPath || !ValidLinkPath(linkPath) || !keepLink(m.Link, testOrigin):
			t.Fatalf("Prepare(%#v).Link = %q, want a kept on-origin link", n, m.Link)
		}
	})
}
