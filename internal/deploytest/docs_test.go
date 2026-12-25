package deploytest

import (
	"os"
	"regexp"
	"strings"
	"testing"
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
