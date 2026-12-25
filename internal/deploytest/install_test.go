package deploytest

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// configured is an ops-copilot.env with everything install.sh asks for.
const configured = "PUBLIC_URL=https://ops.example.org\n" +
	"GOOGLE_CLIENT_ID=client.example.test\n" +
	"GOOGLE_CLIENT_SECRET=made-up\n" +
	"ALLOWED_EMAILS=ana@example.org\n"

// firstSettings are the settings of .env as install.sh first writes it.
const firstSettings = "\nOPS_COPILOT_IMAGE=\n" +
	"\nOPS_COPILOT_REGISTRY=ghcr.io/daniel-vuky\n" +
	"\nOPS_COPILOT_BIND=127.0.0.1:8080\n"

// newInstallHost returns a host with nothing of Ops Copilot on it, whose
// registry has a good image.
func newInstallHost(t *testing.T) *host {
	t.Helper()
	h := newHost(t)
	if err := os.RemoveAll(h.dir); err != nil {
		t.Fatal(err)
	}
	mkdir(t, h.units(), 0o755)
	h.publish(apiTag, "one", good)
	return h
}

// newConfiguredHost returns a host on which install.sh ran once and the admin
// then wrote config, with no call recorded.
func newConfiguredHost(t *testing.T, config string) *host {
	t.Helper()
	h := newInstallHost(t)
	h.install(0)
	h.configure(config)
	h.setState(func(s *fakeState) { s.Calls, s.Environments = nil, nil })
	return h
}

// units returns the unit directory of the host.
func (h *host) units() string {
	return unitDir(filepath.Dir(h.bin))
}

// runInstall runs install.sh of the checkout for the directories of the host.
// A later --dir in args wins.
func (h *host) runInstall(args ...string) result {
	h.t.Helper()
	script, err := filepath.Abs(filepath.Join(deployDir, "install.sh"))
	if err != nil {
		h.t.Fatal(err)
	}
	return h.run(script, append([]string{"--dir", h.dir, "--unit-dir", h.units()}, args...)...)
}

// install runs install.sh and fails unless it ends with code and says
// something, on stderr only.
func (h *host) install(code int) result {
	h.t.Helper()
	got := h.runInstall()
	if got.code != code || got.stdout != "" || !strings.HasPrefix(got.stderr, "ops-copilot-install: ") {
		h.t.Fatalf("install.sh = %+v, want exit %d and messages on stderr", got, code)
	}
	return got
}

// files describes everything install.sh may write.
func (h *host) files() string {
	h.t.Helper()
	return tree(h.t, h.dir) + tree(h.t, h.units())
}

// refused runs install.sh and fails unless it ends with code, says why and
// leaves the host as it was.
func (h *host) refused(code int, args ...string) result {
	h.t.Helper()
	return h.refusedAfter(nil, code, args...)
}

// takeover are the calls that make the install directory and state/ root's,
// which come before the lock.
func (h *host) takeover() []string {
	return []string{"chown root:root -- " + h.dir, "chown root:root -- " + filepath.Join(h.dir, "state")}
}

// refusedAfter is refused for a refusal that comes after the calls chowns.
func (h *host) refusedAfter(chowns []string, code int, args ...string) result {
	h.t.Helper()
	before := h.files()
	got := h.runInstall(args...)
	if got.code != code || !strings.HasPrefix(got.stderr, "ops-copilot-install: ") {
		h.t.Errorf("install.sh = %+v, want exit %d and a message", got, code)
	}
	if after := h.files(); after != before {
		h.t.Errorf("the host changed from\n%s\nto\n%s", before, after)
	}
	h.notStarted()
	if calls := slices.Concat(h.calls("chown "), h.calls("systemctl daemon-reload")); !slices.Equal(calls, chowns) {
		h.t.Errorf("called %q, want %q", calls, chowns)
	}
	return got
}

// notStarted fails if the timer or the service was started since Calls was
// emptied.
func (h *host) notStarted() {
	h.t.Helper()
	calls := slices.Concat(h.calls("systemctl enable"), h.calls("systemctl start"))
	if len(calls) != 0 {
		h.t.Errorf("something was started: %q", calls)
	}
}

func TestInstallWritesTheFiles(t *testing.T) {
	t.Parallel()
	h := newInstallHost(t)
	got := h.install(0)

	for path, want := range map[string]struct {
		mode    os.FileMode
		content string
	}{
		"compose.yaml":    {0o644, readDeployFile(t, "compose.yaml")},
		"update.sh":       {0o755, readDeployFile(t, "update.sh")},
		"snapshots.sh":    {0o755, readDeployFile(t, "snapshots.sh")},
		"ops-copilot.env": {0o600, readDeployFile(t, ".env.example")},
		".env":            {0o644, h.content(".env")},
		"state/lock":      {0o600, ""},
		"":                {0o755 | os.ModeDir, ""},
		"data":            {0o700 | os.ModeDir, ""},
		"claude":          {0o700 | os.ModeDir, ""},
		"state":           {0o700 | os.ModeDir, ""},
		"../units/ops-copilot-update.timer": {
			0o644, readDeployFile(t, "systemd/ops-copilot-update.timer"),
		},
		"../units/ops-copilot-update.service": {
			0o644, strings.ReplaceAll(readDeployFile(t, "systemd/ops-copilot-update.service"), "@DIR@", h.dir),
		},
	} {
		fi, err := os.Lstat(filepath.Join(h.dir, path))
		if err != nil {
			t.Error(err)
			continue
		}
		if fi.Mode() != want.mode {
			t.Errorf("%q has the mode %v, want %v", path, fi.Mode(), want.mode)
		}
		if fi.Mode().IsRegular() && h.content(path) != want.content {
			t.Errorf("%s =\n%s\nwant\n%s", path, h.content(path), want.content)
		}
	}
	for dir, want := range map[string]int{h.dir: 8, h.units(): 2, h.data(): 0, h.claude(): 0} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != want {
			t.Errorf("%s holds %v, %v; want %d entries", dir, entries, err, want)
		}
	}
	if got := settingLines(h.content(".env")); strings.ReplaceAll(got, "\n\n", "\n") != strings.ReplaceAll(firstSettings, "\n\n", "\n") {
		t.Errorf("the settings of .env are %q", got)
	}

	want := append(h.takeover(), "chown 65532:65532 -- "+h.data(), "chown 65532:65532 -- "+h.claude())
	if calls := h.calls("chown "); !slices.Equal(calls, want) {
		t.Errorf("called %q, want %q", calls, want)
	}
	if calls := h.calls("systemctl "); !slices.Equal(calls, []string{"systemctl is-system-running", "systemctl daemon-reload"}) {
		t.Errorf("called %q, want only a daemon-reload", calls)
	}
	mentions(t, got, "nothing was started", "PUBLIC_URL", "GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET", "ALLOWED_EMAILS", "ALLOWED_DOMAINS",
		filepath.Join(h.dir, "ops-copilot.env"), "install.sh --dir "+h.dir)

	// It names what is still empty, and only that.
	for _, tt := range []struct {
		config  string
		missing string
	}{
		{strings.Replace(configured, "PUBLIC_URL=https://ops.example.org", "PUBLIC_URL=", 1), "PUBLIC_URL"},
		{strings.Replace(configured, "GOOGLE_CLIENT_ID", "#GOOGLE_CLIENT_ID", 1), "GOOGLE_CLIENT_ID"},
		{configured + "GOOGLE_CLIENT_SECRET=\n", "GOOGLE_CLIENT_SECRET"},
		{strings.Replace(configured, "ALLOWED_EMAILS=ana@example.org", "ALLOWED_EMAILS=", 1), "ALLOWED_EMAILS or ALLOWED_DOMAINS"},
	} {
		h.configure(tt.config)
		got := h.install(0)
		mentions(t, got, tt.missing)
		checkRerunStopped(t, got)
		for _, name := range []string{"PUBLIC_URL", "GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET", "ALLOWED_EMAILS", "ALLOWED_DOMAINS"} {
			if !strings.Contains(tt.missing, name) && strings.Contains(got.stderr, name) {
				t.Errorf("with only %s empty, the messages name %s:\n%s", tt.missing, name, got.stderr)
			}
		}
		h.notStarted()
	}
}

// checkRerunStopped fails unless a rerun that ran no update says what it did
// and nothing about the timer that may be wrong.
func checkRerunStopped(t *testing.T, got result) {
	t.Helper()
	mentions(t, got, "the files were replaced", "no update was run", "the timer stays as it was")
	if strings.Contains(got.stderr, "nothing was started") {
		t.Errorf("a rerun says that nothing was started:\n%s", got.stderr)
	}
}

func TestInstallAgainKeepsAdminFiles(t *testing.T) {
	t.Parallel()
	h := newInstallHost(t)
	h.install(0)
	// No newline at the end, and a carriage return.
	h.configure("# mine\r\n" + configured + "MODEL=x")
	h.settings("OPS_COPILOT_BIND=127.0.0.1:9000\n# mine")
	writeFile(t, filepath.Join(h.dir, "compose.override.yaml"), "services: {}\n")
	writeFile(t, dbPath(h), "database")
	mkdir(t, snapshotDir(h), 0o755)
	writeFile(t, inSnapshots(h, "x"), "snapshot")
	writeFile(t, filepath.Join(h.claude(), ".credentials.json"), "made-up")
	mkdir(t, filepath.Join(h.claude(), "run-0123456789abcdef"), 0o755)
	symlink(t, "/etc/passwd", filepath.Join(h.claude(), "link"))
	h.stateFile("failed", "image="+api("bad")+"\nat=20261128T110000Z\n")
	if err := os.Chmod(filepath.Join(h.dir, ".env"), 0o640); err != nil { //nolint:gosec // G302: a mode install.sh must keep
		t.Fatal(err)
	}
	kept := func() string {
		var b strings.Builder
		for _, name := range []string{"ops-copilot.env", ".env", "compose.override.yaml", "data", "claude", "state"} {
			b.WriteString(tree(t, filepath.Join(h.dir, name)))
		}
		return b.String()
	}
	before := kept()

	// What an older checkout installed, and what a killed run left.
	replaced := []string{"compose.yaml", "update.sh", "snapshots.sh"}
	for _, name := range replaced {
		writeFile(t, filepath.Join(h.dir, name), "older\n")
	}
	writeFile(t, filepath.Join(h.units(), "ops-copilot-update.service"), "older\n")
	for _, name := range append(replaced, "ops-copilot.env", ".env", "../units/ops-copilot-update.service", "../units/ops-copilot-update.timer") {
		writeFile(t, filepath.Join(h.dir, name+".tmp.a1B2c3"), "half")
	}
	// The update after it changes nothing when its pull fails, so what
	// install.sh did shows.
	h.setState(func(s *fakeState) { s.PullFails = "tag" })
	h.install(1)

	if after := kept(); after != before {
		t.Errorf("the admin's files changed from\n%s\nto\n%s", before, after)
	}
	for _, name := range replaced {
		if h.content(name) != readDeployFile(t, name) {
			t.Errorf("%s was not replaced", name)
		}
	}
	if !strings.Contains(h.content("../units/ops-copilot-update.service"), h.dir+"/update.sh") {
		t.Error("the unit was not replaced")
	}
	if strings.Contains(h.files(), ".tmp.") {
		t.Errorf("a temporary file is left:\n%s", h.files())
	}

	// A configuration others can read is named once and not changed.
	const exposed, foreign = "can be read or changed by others", "does not belong to root"
	config := filepath.Join(h.dir, "ops-copilot.env")
	if got := h.install(1); strings.Contains(got.stderr, exposed) || strings.Contains(got.stderr, foreign) {
		t.Errorf("a private file is complained about:\n%s", got.stderr)
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o620, 0o602} {
		if err := os.Chmod(config, mode); err != nil {
			t.Fatal(err)
		}
		got := h.install(1)
		if strings.Count(got.stderr, exposed) != 1 || strings.Contains(got.stderr, foreign) {
			t.Errorf("mode %v: the messages are\n%s", mode, got.stderr)
		}
		if fi, err := os.Stat(config); err != nil || fi.Mode() != mode {
			t.Errorf("the mode changed from %v to %v, %v", mode, fi.Mode(), err)
		}
	}
	// The tests own every file they make. This one belongs to another user.
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	symlink(t, "/etc/passwd", config)
	mentions(t, h.install(0), foreign)
}

// TestInstallUpgradesOlderInstall: a host installed before claude/ existed
// has none, and the new compose.yaml does not start without it. So a rerun
// makes it before it replaces that file.
func TestInstallUpgradesOlderInstall(t *testing.T) {
	t.Parallel()
	const up = "docker compose up -d"
	// upgrade runs install.sh on an older install, and arrange before it.
	upgrade := func(t *testing.T, arrange func(h *host)) *host {
		t.Helper()
		h := newConfiguredHost(t, configured)
		h.install(0)
		if err := os.Remove(h.claude()); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(h.dir, "compose.yaml"), "older\n")
		arrange(h)
		h.record("mkdir", "mv")
		h.setState(func(s *fakeState) { s.Calls = nil })
		mentions(t, h.install(0), up)

		if fi, err := os.Lstat(h.claude()); err != nil || fi.Mode() != 0o700|os.ModeDir {
			t.Errorf("claude/: %v, %v; want a directory with mode 0700", fi, err)
		}
		if h.content("compose.yaml") != readDeployFile(t, "compose.yaml") {
			t.Error("compose.yaml was not replaced")
		}
		checkOrder(t, h.state().Calls, "mkdir -m 0700 -- "+h.claude(), "chown 65532:65532 -- "+h.claude(), " "+filepath.Join(h.dir, "compose.yaml"))
		return h
	}

	t.Run("with a new image", func(t *testing.T) {
		t.Parallel()
		h := upgrade(t, func(h *host) { h.publish(apiTag, "two", good) })
		checkOrder(t, h.state().Calls, "chown 65532:65532 -- "+h.claude(), up)
	})
	// Then the container still has the old file, and the message above says
	// how to apply the new one.
	t.Run("with the same image", func(t *testing.T) {
		t.Parallel()
		h := upgrade(t, func(*host) {})
		if calls := h.calls(up); len(calls) != 0 {
			t.Errorf("called %q", calls)
		}
	})
}

// TestInstallTakesOver: the directory belonged to someone else, who may use
// the last moment before it is root's.
func TestInstallTakesOver(t *testing.T) {
	t.Parallel()
	// newForeignHost returns a host with an open install directory, and a
	// file outside that nobody may touch.
	newForeignHost := func(t *testing.T) (h *host, outside string) {
		t.Helper()
		h = newInstallHost(t)
		mkdir(t, h.dir, 0o777)
		mkdir(t, h.data(), 0o755)
		mkdir(t, h.claude(), 0o755)
		mkdir(t, filepath.Join(h.dir, "state"), 0o755)
		outside = filepath.Join(filepath.Dir(h.dir), "outside")
		mkdir(t, outside, 0o755)
		writeFile(t, filepath.Join(outside, "lock"), "outside")
		return h, outside
	}

	t.Run("owner and mode", func(t *testing.T) {
		t.Parallel()
		h, _ := newForeignHost(t)
		h.record("flock")
		h.install(0)
		for path, want := range map[string]os.FileMode{h.dir: 0o755, filepath.Join(h.dir, "state"): 0o700, h.data(): 0o700, h.claude(): 0o700} {
			if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
				t.Errorf("%s: %v, %v; want the mode %v", path, fi.Mode(), err, want)
			}
		}
		calls := slices.DeleteFunc(h.state().Calls, func(c string) bool {
			return !strings.HasPrefix(c, "chown ") && !strings.HasPrefix(c, "flock ")
		})
		if want := append(h.takeover(), "flock -n 9", "chown 65532:65532 -- "+h.data(), "chown 65532:65532 -- "+h.claude()); !slices.Equal(calls, want) {
			t.Errorf("called %q, want %q", calls, want)
		}
	})

	// Docker Compose reads these files as root, so nobody else may change them.
	for _, name := range []string{
		".env", "compose.override.yaml", "compose.override.yml", "docker-compose.override.yaml", "docker-compose.override.yml",
	} {
		for how, plant := range map[string]func(t *testing.T, path string){
			"group can write": func(t *testing.T, path string) {
				writeFile(t, path, "")
				if err := os.Chmod(path, 0o664); err != nil { //nolint:gosec // G302: the mode under test
					t.Fatal(err)
				}
			},
			"others can write": func(t *testing.T, path string) {
				writeFile(t, path, "")
				if err := os.Chmod(path, 0o646); err != nil { //nolint:gosec // G302: the mode under test
					t.Fatal(err)
				}
			},
			"of another user": func(t *testing.T, path string) { symlink(t, "/etc/passwd", path) },
		} {
			t.Run(name+" "+how, func(t *testing.T) {
				t.Parallel()
				h := newConfiguredHost(t, configured)
				path := filepath.Join(h.dir, name)
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(h.dir, "compose.yaml")); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				plant(t, path)
				mentions(t, h.install(1), path+" can be changed by someone other than root", "chmod go-w "+path)
				if exists(t, filepath.Join(h.dir, "compose.yaml")) || h.state().TimerEnabled {
					t.Error("the install went on")
				}
			})
		}
	}

	for name, target := range map[string]string{
		"data": "", "claude": "", "state": "", "state/lock": "lock", "state/update": "lock", "state/failed": "lock", "state/previous": "lock",
	} {
		t.Run(name+" becomes a symlink", func(t *testing.T) {
			t.Parallel()
			h, outside := newForeignHost(t)
			before := tree(t, outside)
			h.setState(func(s *fakeState) {
				s.PlantAtChown = map[string]string{filepath.Join(h.dir, name): filepath.Join(outside, target)}
			})
			mentions(t, h.install(1), filepath.Join(h.dir, name))
			if after := tree(t, outside); after != before {
				t.Errorf("outside changed from\n%s\nto\n%s", before, after)
			}
			want := h.takeover()
			if !strings.Contains(name, "/") {
				want = want[:1]
			}
			if calls := h.calls("chown "); !slices.Equal(calls, want) {
				t.Errorf("called %q, want %q", calls, want)
			}
			if exists(t, filepath.Join(h.dir, "compose.yaml")) {
				t.Error("the files were written")
			}
		})
	}
}

// TestInstallKilled kills install.sh at every call. The next run ends as if
// nothing had happened, unless the kill left an update to finish first.
func TestInstallKilled(t *testing.T) {
	t.Parallel()
	const start = "systemctl start ops-copilot-update.service"
	recorded := []string{"chmod", "flock", "mkdir", "mv", "rm", "sync"}
	// end describes the whole host, without the name of its directory and the
	// sizes, which depend on it. tree cuts contents short, so those that
	// install.sh replaces follow in full.
	sizes := regexp.MustCompile(`(?m) [0-9]+ bytes, <nil>$`)
	end := func(h *host) string {
		s := h.state()
		all := fmt.Sprintf("%s%v\n%v\n%q\n", sizes.ReplaceAllString(h.files(), ""), s.Container, s.TimerEnabled, s.LoadedUnits)
		for _, name := range []string{"compose.yaml", "update.sh", "snapshots.sh", ".env"} {
			all += fmt.Sprintf("%s: %x\n", name, sha256.Sum256([]byte(h.content(name))))
		}
		return strings.ReplaceAll(all, filepath.Dir(h.dir), "")
	}
	imageLine := regexp.MustCompile(`(?m)^OPS_COPILOT_IMAGE=.*$`)

	for _, scenario := range []struct {
		name   string
		new    func(t *testing.T) *host
		admins []string // the files that hold something of the admin
	}{
		{"a first install", newInstallHost, nil},
		{"a configured rerun", func(t *testing.T) *host {
			t.Helper()
			h := newConfiguredHost(t, configured)
			h.install(0)
			h.publish(apiTag, "two", good)
			writeFile(t, filepath.Join(h.dir, "compose.yaml"), "older\n")
			writeFile(t, filepath.Join(h.dir, "compose.override.yaml"), "services: {}\n")
			writeFile(t, dbPath(h), "database")
			writeFile(t, filepath.Join(h.claude(), ".credentials.json"), "made-up")
			h.setState(func(s *fakeState) { s.Calls, s.TimerEnabled = nil, false })
			return h
		}, []string{"ops-copilot.env", ".env", "compose.override.yaml", "data", "claude"}},
	} {
		// admins returns what no run may change: all but the line of the image.
		admins := func(h *host) string {
			var b strings.Builder
			for _, name := range scenario.admins {
				if name == ".env" {
					b.WriteString(imageLine.ReplaceAllString(h.content(name), ""))
				} else {
					b.WriteString(tree(t, filepath.Join(h.dir, name)))
				}
			}
			return b.String()
		}
		whole := scenario.new(t)
		whole.record(recorded...)
		whole.install(0)
		want, calls := end(whole), whole.state().Calls
		started := slices.Index(calls, start)

		for _, n := range killPoints(calls) {
			t.Run(fmt.Sprintf("%s at call %d", scenario.name, n), func(t *testing.T) {
				t.Parallel()
				h := scenario.new(t)
				h.record(recorded...)
				kept := admins(h)
				h.setState(func(s *fakeState) { s.KillAt = n })
				if got := h.runInstall(); got.code != -1 {
					t.Fatalf("install.sh = %+v, want it killed at %q", got, calls[n-1])
				}
				h.setState(func(s *fakeState) { s.KillAt, s.Calls = 0, nil })
				if now := admins(h); now != kept {
					t.Errorf("killed at %q, a file of the admin changed from\n%s\nto\n%s", calls[n-1], kept, now)
				}
				if name := "ops-copilot.env"; exists(t, filepath.Join(h.dir, name)) && scenario.admins == nil && h.content(name) != readDeployFile(t, ".env.example") {
					t.Errorf("killed at %q, %s is half written", calls[n-1], name)
				}

				if exists(t, filepath.Join(h.dir, "state", "update")) {
					if started < 0 || n <= started+1 {
						t.Errorf("killed at %q, before the service, an update is pending", calls[n-1])
					}
					mentions(t, h.refusedAfter(h.takeover(), 1), "state/update")
					if got := h.run("update.sh"); got.code != 0 {
						t.Fatalf("update.sh = %+v", got)
					}
				}
				h.install(0)
				if now := admins(h); now != kept {
					t.Errorf("a file of the admin changed from\n%s\nto\n%s", kept, now)
				}
				if got := end(h); got != want {
					t.Errorf("killed at %q, the next run ends with\n%s\nwant\n%s", calls[n-1], got, want)
				}
			})
		}
	}
}

func TestInstallConfigured(t *testing.T) {
	t.Parallel()
	const (
		check  = "docker compose config --quiet"
		enable = "systemctl enable --now ops-copilot-update.timer"
		start  = "systemctl start ops-copilot-update.service"
	)
	// firstCheck returns the environment of the first check of the files.
	firstCheck := func(h *host) []string {
		for _, call := range h.state().Environments {
			if call[0] == check {
				return slices.Sorted(slices.Values(call[1:]))
			}
		}
		return nil
	}

	t.Run("the first update", func(t *testing.T) {
		t.Parallel()
		h := newConfiguredHost(t, configured+"INVESTIGATOR=cli\n")
		h.publish(cliTag, "two", good)
		// An admin's shell must not change what is checked.
		h.env = []string{"CDPATH=/tmp", "COMPOSE_IMAGE=x", "DOCKER_HOST=tcp://192.0.2.1:2375", "HOME=/home/ana", "OPS_COPILOT_IMAGE=x"}
		got := h.install(0)
		mentions(t, got, "running the first update now", "next: let the proxy in front connect to 127.0.0.1:8080")
		// The service ran update.sh for real, so the lock was free.
		want := running(cli("two"), "")
		if o := h.after(got); o != want {
			t.Errorf("after install.sh:\n %+v, want\n %+v\njournal:\n%s", o, want, h.state().Journal)
		}
		checkOrder(t, h.state().Calls, "systemctl daemon-reload", check, enable, start, "docker pull "+cliTag)
		if !h.state().TimerEnabled {
			t.Error("the timer is not enabled")
		}
		env := firstCheck(h)
		if len(env) != 3 || env[0] != "HOME=/root" || env[1] != "OPS_COPILOT_IMAGE="+cliTag || !strings.HasPrefix(env[2], "PATH=") {
			t.Errorf("the check got %q, want the moving tag as the image", env)
		}
		for _, call := range h.state().Environments {
			for _, variable := range call[1:] {
				if name, _, _ := strings.Cut(variable, "="); !slices.Contains([]string{"HOME", "OPS_COPILOT_IMAGE", "PATH"}, name) {
					t.Errorf("%s got %s", call[0], variable)
				}
			}
		}
	})

	t.Run("again", func(t *testing.T) {
		t.Parallel()
		h := newConfiguredHost(t, configured)
		h.install(0)
		h.setState(func(s *fakeState) { s.Calls, s.Environments = nil, nil })
		h.publish(apiTag, "two", good)
		got := h.install(0)
		if o, want := h.after(got), running(api("two"), api("one")); o != want {
			t.Errorf("after install.sh:\n %+v, want\n %+v", o, want)
		}
		mentions(t, got, "running an update now")
		if env := firstCheck(h); len(env) != 2 {
			t.Errorf("the check got %q, want the image of .env", env)
		}
	})

	t.Run("domains only", func(t *testing.T) {
		t.Parallel()
		h := newConfiguredHost(t, strings.Replace(configured, "ALLOWED_EMAILS=ana@example.org", "ALLOWED_DOMAINS=example.org", 1))
		if o, want := h.after(h.install(0)), running(api("one"), ""); o != want {
			t.Errorf("after install.sh:\n %+v, want\n %+v", o, want)
		}
	})

	t.Run("the service fails", func(t *testing.T) {
		t.Parallel()
		h := newConfiguredHost(t, configured)
		h.publish(apiTag, "bad", behaviour{})
		mentions(t, h.install(1), "journalctl -u ops-copilot-update.service")
		if !h.state().TimerEnabled {
			t.Error("the timer is not enabled")
		}
	})
}

func TestInstallConfigRefused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		arrange  func(h *host)
		mentions string
	}{
		{"Compose refuses the files", func(h *host) {
			h.setState(func(s *fakeState) { s.ConfigFails = true })
		}, "docker compose config --quiet"},
		{"a bad mode", func(h *host) { h.configure(configured + "INVESTIGATOR=CLI\n") }, "INVESTIGATOR"},
		{"a bad mode with an image", func(h *host) {
			h.configure(configured + "INVESTIGATOR=CLI\n")
			h.settings("OPS_COPILOT_IMAGE=" + api("one") + "\n")
		}, "INVESTIGATOR"},
		{"a port on every interface", func(h *host) { h.settings("OPS_COPILOT_BIND=8080\n") }, "OPS_COPILOT_BIND"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newConfiguredHost(t, configured)
			tt.arrange(h)
			got := h.install(1)
			h.notStarted()
			mentions(t, got, tt.mentions, "install.sh --dir "+h.dir)
			checkRerunStopped(t, got)
			if strings.Contains(got.stderr, "compose says why") {
				t.Errorf("the text of Compose is in the output:\n%s", got.stderr)
			}
		})
	}
}

// TestInstallOutOfReach: a rollback runs snapshots.sh as the container's user,
// so a directory this user cannot get into is refused at once, and not found
// out by the first rollback, with the container stopped.
func TestInstallOutOfReach(t *testing.T) {
	t.Parallel()
	for name, settings := range map[string]string{"configured": configured, "without settings": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newInstallHost(t)
			if settings != "" {
				h = newConfiguredHost(t, settings)
			}
			h.setState(func(s *fakeState) { s.Unreachable = true })
			mentions(t, h.install(1), "65532", h.dir, "install.sh --dir "+h.dir)
			h.notStarted()

			h.setState(func(s *fakeState) { s.Unreachable = false })
			h.install(0)
		})
	}
}

func TestInstallChecks(t *testing.T) {
	t.Parallel()
	type test struct {
		name     string
		arrange  func(h *host)
		mentions string // "" when install.sh goes on
	}
	set := func(change func(*fakeState)) func(*host) {
		return func(h *host) { h.setState(change) }
	}
	compose := func(version string) func(*host) {
		return set(func(s *fakeState) { s.ComposeVersion = version })
	}
	tests := []test{
		{"not root", set(func(s *fakeState) { s.UID = 1000 }), "root"},
		{"another architecture", set(func(s *fakeState) { s.Machine = "aarch64" }), "amd64"},
		{"no daemon", set(func(s *fakeState) { s.DaemonDown = true }), "Docker"},
		{"rootless", set(func(s *fakeState) { s.SecurityOptions = append(s.SecurityOptions, "name=rootless") }), "rootless"},
		{"userns-remap", set(func(s *fakeState) { s.SecurityOptions = append([]string{"name=userns"}, s.SecurityOptions...) }), "userns-remap"},
		{"no Compose", compose(""), "2.30"},
		{"Compose without a version", compose("dev"), "2.30"},
		{"Compose 2.29.7", compose("2.29.7"), "2.30"},
		{"Compose 2.9.1", compose("2.9.1"), "2.30"},
		{"Compose 1.99.0", compose("1.99.0"), "2.30"},
		{"Compose 2.30.0", compose("2.30.0"), ""},
		{"Compose v2.30.0", compose("v2.30.0"), ""},
		{"Compose 2.100.0", compose("2.100.0"), ""},
		{"Compose 5.8.1", compose("5.8.1"), ""},
		{"Compose 2.39.1-desktop.1", compose("2.39.1-desktop.1"), ""},
		{"no security options", set(func(s *fakeState) { s.SecurityOptions = nil }), ""},
		{"no unit directory", func(h *host) {
			if err := os.Remove(h.units()); err != nil {
				h.t.Fatal(err)
			}
		}, "units"},
		{"a directory of something else", func(h *host) {
			mkdir(h.t, h.dir, 0o700)
			writeFile(h.t, filepath.Join(h.dir, ".profile"), "")
		}, "not an install"},
		{"a file in place of the directory", func(h *host) { writeFile(h.t, h.dir, "") }, "not a directory"},
		{"data is a symlink", func(h *host) {
			mkdir(h.t, h.dir, 0o755)
			symlink(h.t, h.units(), h.data())
		}, "data"},
		{"claude is a symlink", func(h *host) {
			mkdir(h.t, h.dir, 0o755)
			symlink(h.t, h.units(), h.claude())
		}, "claude"},
		{"claude is a file", func(h *host) {
			mkdir(h.t, h.dir, 0o755)
			writeFile(h.t, h.claude(), "")
		}, "claude"},
		{"state is a symlink", func(h *host) {
			mkdir(h.t, h.dir, 0o755)
			symlink(h.t, h.units(), filepath.Join(h.dir, "state"))
		}, "state"},
		{"state is a file", func(h *host) {
			mkdir(h.t, h.dir, 0o755)
			writeFile(h.t, filepath.Join(h.dir, "state"), "")
		}, "state"},
		{"the lock is a symlink", func(h *host) {
			mkdir(h.t, h.dir, 0o755)
			mkdir(h.t, filepath.Join(h.dir, "state"), 0o700)
			symlink(h.t, filepath.Join(h.units(), "x"), filepath.Join(h.dir, "state", "lock"))
		}, "state/lock"},
		{"state/previous is a directory", func(h *host) {
			mkdir(h.t, h.dir, 0o755)
			mkdir(h.t, filepath.Join(h.dir, "state"), 0o700)
			mkdir(h.t, filepath.Join(h.dir, "state", "previous"), 0o700)
		}, "state/previous"},
		{"systemd is offline", set(func(s *fakeState) { s.SystemState = "offline" }), "systemd"},
		{"systemd does not answer", set(func(s *fakeState) { s.SystemState = "" }), "systemd"},
		{"systemd is degraded", set(func(s *fakeState) { s.SystemState = "degraded" }), ""},
		{"systemd is starting", set(func(s *fakeState) { s.SystemState = "starting" }), ""},
		{"an override of the admin", func(h *host) {
			mkdir(h.t, h.dir, 0o755)
			writeFile(h.t, filepath.Join(h.dir, "compose.override.yaml"), "services: {}\n")
		}, ""},
		{"an empty directory", func(h *host) { mkdir(h.t, h.dir, 0o700) }, ""},
		{"a restored data directory", func(h *host) {
			mkdir(h.t, h.dir, 0o700)
			mkdir(h.t, h.data(), 0o755)
		}, ""},
		{"a claude directory made beforehand", func(h *host) {
			mkdir(h.t, h.dir, 0o700)
			mkdir(h.t, h.claude(), 0o755)
		}, ""},
	}
	// Every command the three scripts use. Without bash or env no script
	// starts at all.
	for _, name := range slices.Concat(realTools, slices.Sorted(maps.Keys(fakes))) {
		if name == "bash" || name == "env" {
			continue
		}
		tests = append(tests, test{"no " + name, func(h *host) {
			dir := h.tools
			if _, faked := fakes[name]; faked {
				dir = h.bin
			}
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				h.t.Fatal(err)
			}
		}, "missing: " + name})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newInstallHost(t)
			tt.arrange(h)
			if tt.mentions == "" {
				h.install(0)
				return
			}
			mentions(t, h.refused(1), tt.mentions)
		})
	}
}

func TestInstallPendingUpdate(t *testing.T) {
	t.Parallel()
	pending := updateFile("start", api("two"), api("one"), "20261128T115900Z")
	refused := func(t *testing.T, h *host, got result) {
		t.Helper()
		if got.code != 1 {
			t.Errorf("install.sh = %+v, want exit 1", got)
		}
		mentions(t, got, "state/update", "ops-copilot-update.service")
		if h.content("compose.yaml") != "older\n" || h.content("state/update") != pending {
			t.Errorf("a file was changed:\n%s", h.files())
		}
		h.notStarted()
	}

	t.Run("left by a killed run", func(t *testing.T) {
		t.Parallel()
		h := newConfiguredHost(t, configured)
		writeFile(t, filepath.Join(h.dir, "compose.yaml"), "older\n")
		h.stateFile("update", pending)
		refused(t, h, h.refusedAfter(h.takeover(), 1))
	})

	// The update that runs when install.sh starts is cut off after
	// install.sh began to wait for it.
	t.Run("by a run that holds the lock", func(t *testing.T) {
		t.Parallel()
		h := newConfiguredHost(t, configured)
		h.record("flock")
		writeFile(t, filepath.Join(h.dir, "compose.yaml"), "older\n")
		lock, err := os.OpenFile(filepath.Join(h.dir, "state", "lock"), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := flock(lock); err != nil {
			t.Fatal(err)
		}
		released := make(chan error, 1)
		go func() {
			defer func() { _ = lock.Close() }()
			for waits, end := false, time.Now().Add(runTimeout/2); !waits; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					released <- fmt.Errorf("install.sh did not wait for the lock")
					return
				}
				err := updateState(stateFile(h.bin), func(s *fakeState) {
					waits = slices.Contains(s.Calls, "flock 9")
				})
				if err != nil {
					released <- err
					return
				}
			}
			err := os.WriteFile(filepath.Join(h.dir, "state", "update"), []byte(pending), 0o600)
			if err == nil {
				err = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) //nolint:gosec // G115: a file descriptor fits an int
			}
			released <- err
		}()
		got := h.runInstall()
		if err := <-released; err != nil {
			t.Fatal(err)
		}
		refused(t, h, got)
		mentions(t, got, "waiting")
	})
}

func TestInstallDir(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{
		"", "/", "//", "srv/oc", "./oc", "/srv/o c", "/srv/o&c", "/srv/o%c", `/srv/o\c`, "/srv/o$c", "/srv/o@c", "/srv/o|c",
		"/srv/oc\n", "/srv/ộc", "/srv/../oc", "/srv/oc/..", "/srv/./oc",
	} {
		t.Run(fmt.Sprintf("%q", dir), func(t *testing.T) {
			t.Parallel()
			h := newInstallHost(t)
			mentions(t, h.refused(2, "--dir", dir), "--dir")
			if calls := h.state().Calls; len(calls) != 0 {
				t.Errorf("called %q", calls)
			}
		})
	}
	for _, args := range [][]string{{"--dir"}, {"--unit-dir"}, {"--unit-dir", "units"}, {"--other"}, {"/srv/oc"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			newInstallHost(t).refused(2, args...)
		})
	}

	t.Run("another directory", func(t *testing.T) {
		t.Parallel()
		h := newInstallHost(t)
		h.dir = filepath.Join(filepath.Dir(h.bin), "srv", "oc-1.2_x")
		if got := h.runInstall("--dir", h.dir+"/"); got.code != 0 {
			t.Fatalf("install.sh = %+v", got)
		}
		if unit := h.content("../../units/ops-copilot-update.service"); !strings.Contains(unit, "\nExecStart="+h.dir+"/update.sh\n") {
			t.Errorf("the unit does not start the script in %s:\n%s", h.dir, unit)
		}
		if fi, err := os.Stat(filepath.Dir(h.dir)); err != nil || fi.Mode().Perm() != 0o755 {
			t.Errorf("the directory above: %v, %v; want mode 0755", fi.Mode(), err)
		}
	})

	t.Run("help", func(t *testing.T) {
		t.Parallel()
		h := newInstallHost(t)
		before := h.files()
		got := h.runInstall("--help")
		if got.code != 0 || !strings.Contains(got.stdout, "--dir") || !strings.Contains(got.stdout, "--unit-dir") || h.files() != before {
			t.Errorf("install.sh --help = %+v", got)
		}
	})
}

func TestInstallNoSecretInOutput(t *testing.T) {
	t.Parallel()
	const marker = "s3cr3t-marker"
	config := strings.ReplaceAll(configured, "made-up", marker)
	for _, name := range secretVars {
		if name != "GOOGLE_CLIENT_SECRET" {
			config += name + "=" + marker + "\n"
		}
	}
	tests := []struct {
		name   string
		config string
		image  behaviour
		code   int
	}{
		{"an install", config, good, 0},
		{"not configured", config + "PUBLIC_URL=\n", good, 0},
		{"a wrong answer", config, behaviour{Answer: marker + "\n200"}, 1},
		{"a refused configuration", config + "NOTE " + marker + "=x\n", good, 1},
		{"a line that is only a secret", config + marker + " x\n", good, 1},
		{"a bad mode", config + "INVESTIGATOR=" + marker + "\n", good, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newConfiguredHost(t, tt.config)
			h.publish(apiTag, "one", tt.image)
			got := h.install(tt.code)
			if output := got.stdout + got.stderr + h.state().Journal; strings.Contains(output, marker) {
				t.Errorf("a secret is in the output:\n%s", output)
			}
		})
	}
	// The variables are read after the trace is off, not only when update.sh
	// turns it off.
	t.Run("a trace", func(t *testing.T) {
		t.Parallel()
		h := newConfiguredHost(t, config)
		script, err := filepath.Abs(filepath.Join(deployDir, "install.sh"))
		if err != nil {
			t.Fatal(err)
		}
		got := h.run(filepath.Join(h.tools, "bash"), "-x", script, "--dir", h.dir, "--unit-dir", h.units())
		before, after, off := strings.Cut(got.stderr, "+ set +x\n")
		if got.code != 0 || !off || strings.Contains(before, "source") || strings.Contains("\n"+after, "\n+") || strings.Contains(got.stderr, marker) {
			t.Errorf("bash -x install.sh = %+v", got)
		}
	})
}
