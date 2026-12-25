package deploytest

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// deployNotes and restoreNotes are read by an admin during an incident. Their
// paths are from this package's directory.
const (
	deployNotes  = "../../docs/deploy.md"
	restoreNotes = "../../docs/restore-a-backup.md"
)

func readNotes(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // G304: one of the constants above
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestDeployNotes checks that the notes tell the admin what the proxy, Google
// and the alert sources need, and quote only messages the scripts print.
func TestDeployNotes(t *testing.T) {
	notes := readNotes(t, deployNotes)
	for _, want := range []string{
		"TLS belongs to the proxy",
		"/hooks/",
		"PUBLIC_URL",
		"/oauth/google/callback",
		"TRUSTED_IP_HEADER",
		"azureMonitorCommonAlertSchema",
		"ops-copilot-update.timer",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("docs/deploy.md does not mention %s", want)
		}
	}

	scripts := readDeployFile(t, "update.sh") + readDeployFile(t, "snapshots.sh") + readDeployFile(t, "install.sh")
	for _, message := range []string{
		"up to date",
		"back on",
		"failed too; it stays in place",
		"was not started",
		"the failed image made no snapshot",
		"cannot stop the container",
		"the database was not restored",
		"no room to restore",
		"is later than the clock",
		"a docker compose up was cut off",
		"is damaged",
		"cannot delete the snapshots",
		"an update is not finished",
		"the update failed",
		"can be changed by someone other than root",
		"does not belong to root",
	} {
		if !strings.Contains(notes, message) {
			t.Errorf("docs/deploy.md does not explain %q", message)
		}
		if !strings.Contains(scripts, message) {
			t.Errorf("no script says %q, which docs/deploy.md explains", message)
		}
	}
}

// notesSection returns the text below a heading of the notes, up to the next
// heading of its level or a higher one.
func notesSection(t *testing.T, notes, heading string) string {
	t.Helper()
	_, text, found := strings.Cut(notes, "\n"+heading+"\n")
	if !found {
		t.Fatalf("docs/deploy.md has no heading %q", heading)
	}
	level := strings.Count(strings.SplitN(heading, " ", 2)[0], "#")
	next := regexp.MustCompile(fmt.Sprintf(`(?m)^#{1,%d} `, level)).FindStringIndex(text)
	if next != nil {
		text = text[:next[0]]
	}
	return text
}

// TestDeployNotesOnTheClaudeCLI checks what the notes say about cli mode and
// claude/ (ADR 0029 decisions 3, 6, 9 and 10), each in the section where the
// admin looks for it.
func TestDeployNotesOnTheClaudeCLI(t *testing.T) {
	notes := readNotes(t, deployNotes)
	for _, tt := range []struct {
		heading string
		want    []string
	}{
		{"## What you get", []string{"`claude/`", "Never delete the directory"}},
		{"### Run install.sh again", []string{"`claude/`", "Never delete `claude/` itself", "`api` mode", "docker compose up -d"}},
		{"### Switch the investigator mode", []string{
			// Without env -i the CLI would get every secret of the server.
			"\ndocker exec -it ops-copilot env -i HOME=/home/ops-copilot PATH=/usr/local/bin:/usr/bin:/bin CLAUDE_CONFIG_DIR=/home/ops-copilot/.claude TMPDIR=/home/ops-copilot/.claude claude auth login\n",
			"\ndocker logs ops-copilot 2>&1 | grep 'investigator ready'\n",
			"`claude/`",
			"investigator disabled",
			"`" + string(investigations.CheckLockBroken) + "`",
			"`" + string(investigations.CheckRunsAsRoot) + "`",
			"`" + string(investigations.CheckRootWritable) + "`",
			"`" + string(investigations.CheckNotStarted) + "`",
			"unencrypted",
			// It empties the directory, dot files included, and keeps it: the
			// container does not start without it.
			"\nfind /opt/ops-copilot/claude -mindepth 1 -delete\n",
			"the last line counts",
			"install.sh",
			"docker compose up -d",
		}},
		{"### A proxy for outgoing traffic", []string{"Claude CLI", "`cli`"}},
		{"## Backups", []string{"`claude/`"}},
		{"## Remove the install", []string{"`claude/`"}},
	} {
		section := notesSection(t, notes, tt.heading)
		for _, want := range tt.want {
			if !strings.Contains(section, want) {
				t.Errorf("the section %q does not mention %q", tt.heading, want)
			}
		}
	}
}

// TestNotesNameWhatExists checks that the notes name no file of state/ and no
// unit that the scripts do not use.
func TestNotesNameWhatExists(t *testing.T) {
	updater, installer := readDeployFile(t, "update.sh"), readDeployFile(t, "install.sh")
	for _, path := range []string{deployNotes, restoreNotes} {
		notes := readNotes(t, path)
		for _, file := range regexp.MustCompile(`\bstate/[a-z]+\b`).FindAllString(notes, -1) {
			if !regexp.MustCompile(file + `\b`).MatchString(updater) {
				t.Errorf("%s names %s, which update.sh does not use", path, file)
			}
		}
		for _, unit := range regexp.MustCompile(`\bops-copilot[a-z-]*\.(service|timer)\b`).FindAllString(notes, -1) {
			if !strings.Contains(installer, unit) {
				t.Errorf("%s names %s, which install.sh does not install", path, unit)
			}
		}
	}
}
