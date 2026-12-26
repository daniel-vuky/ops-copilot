package deploytest

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The moving tags of the two images.
const (
	apiTag = "ghcr.io/daniel-vuky/ops-copilot:main"
	cliTag = "ghcr.io/daniel-vuky/ops-copilot-cli:main-cli"
)

// good is an image that answers /healthz.
var good = behaviour{Healthy: true}

// api and cli return the pinned reference of the image a test calls name.
func api(name string) string { return "ghcr.io/daniel-vuky/ops-copilot@" + digest(name) }
func cli(name string) string { return "ghcr.io/daniel-vuky/ops-copilot-cli@" + digest(name) }

// newUpdateHost returns a host as install.sh leaves it: configured, and no
// container yet.
func newUpdateHost(t *testing.T) *host {
	t.Helper()
	h := newHost(t)
	h.configure("PUBLIC_URL=https://ops.example.org\n")
	h.settings("OPS_COPILOT_IMAGE=\nOPS_COPILOT_REGISTRY=ghcr.io/daniel-vuky\nOPS_COPILOT_BIND=127.0.0.1:8080\n")
	return h
}

// newRunningHost returns a host that the updater has put on the image one, an
// hour ago, with no call recorded.
func newRunningHost(t *testing.T, one behaviour) *host {
	t.Helper()
	h := newUpdateHost(t)
	h.publish(apiTag, "one", one)
	if got := h.run("update.sh"); got.code != 0 {
		t.Fatalf("the first install: %+v", got)
	}
	h.advance(time.Hour)
	h.setState(func(s *fakeState) { s.Calls, s.Environments = nil, nil })
	return h
}

// configure writes ops-copilot.env.
func (h *host) configure(content string) {
	h.t.Helper()
	writeFile(h.t, filepath.Join(h.dir, "ops-copilot.env"), content)
}

// settings writes .env.
func (h *host) settings(content string) {
	h.t.Helper()
	writeFile(h.t, filepath.Join(h.dir, ".env"), content)
}

// stateFile writes a file of state/.
func (h *host) stateFile(name, content string) {
	h.t.Helper()
	h.makeStateDir()
	writeFile(h.t, filepath.Join(h.dir, "state", name), content)
}

// makeStateDir makes state/ with its lock, as the first run does.
func (h *host) makeStateDir() {
	h.t.Helper()
	if !exists(h.t, filepath.Join(h.dir, "state")) {
		mkdir(h.t, filepath.Join(h.dir, "state"), 0o700)
		writeFile(h.t, filepath.Join(h.dir, "state", "lock"), "")
	}
}

// pending writes state/update, with the new image already pulled.
func (h *host) pending(phase, image, previous, since string) {
	h.t.Helper()
	h.setState(func(s *fakeState) { s.Images = append(s.Images, image) })
	h.stateFile("update", updateFile(phase, image, previous, since))
}

// updateFile returns the content of state/update.
func updateFile(phase, image, previous, since string) string {
	return fmt.Sprintf("phase=%s\nnew=%s\nprevious=%s\nstarted=%s\n", phase, image, previous, since)
}

// publish makes tag name the image name, which behaves as b.
func (h *host) publish(tag, name string, b behaviour) {
	h.t.Helper()
	h.setState(func(s *fakeState) {
		if s.Tags == nil {
			s.Tags, s.Behaviour = map[string]string{}, map[string]behaviour{}
		}
		s.Tags[tag] = digest(name)
		s.Behaviour[digest(name)] = b
	})
}

// calls returns the calls recorded so far that contain part.
func (h *host) calls(part string) []string {
	h.t.Helper()
	return slices.DeleteFunc(h.state().Calls, func(c string) bool { return !strings.Contains(c, part) })
}

// outcome is what one run of update.sh leaves behind.
type outcome struct {
	code int
	// container is its status and image, or "none".
	container string
	// image is OPS_COPILOT_IMAGE in .env.
	image string
	// update is the content of state/update, failed the image of
	// state/failed, previous the content of state/previous; "" without one.
	update, failed, previous string
}

// running is the outcome of a run that ends with success on image, with
// previous as the image it replaced.
func running(image, previous string) outcome {
	return outcome{container: "running " + image, image: image, previous: previous}
}

// after returns the outcome of got on h.
func (h *host) after(got result) outcome {
	h.t.Helper()
	o := outcome{code: got.code, container: "none"}
	if c := h.state().Container; c != nil {
		o.container = c.Status + " " + c.Image
	}
	for line := range strings.Lines(h.content(".env")) {
		if value, ok := strings.CutPrefix(line, "OPS_COPILOT_IMAGE="); ok {
			o.image = strings.TrimSpace(value)
		}
	}
	o.update = h.content("state/update")
	o.previous = strings.TrimSuffix(h.content("state/previous"), "\n")
	if failed := h.content("state/failed"); failed != "" {
		match := regexp.MustCompile(`^image=(\S+)\nat=[0-9]{8}T[0-9]{6}Z\n$`).FindStringSubmatch(failed)
		if match == nil {
			h.t.Fatalf("state/failed = %q", failed)
		}
		o.failed = match[1]
	}
	return o
}

// content returns a file of the install directory, "" when it is missing.
func (h *host) content(name string) string {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.dir, name)) //nolint:gosec // G304: a path of the test's host
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		h.t.Fatal(err)
	}
	return string(data)
}

// update runs update.sh and fails unless it ends as want.
func (h *host) update(want outcome) result {
	h.t.Helper()
	got := h.run("update.sh")
	if o := h.after(got); o != want {
		h.t.Fatalf("after update.sh:\n %+v, want\n %+v\nstderr:\n%s", o, want, got.stderr)
	}
	if got.stdout != "" {
		h.t.Errorf("stdout = %q, want every message on stderr", got.stdout)
	}
	return got
}

// unchanged runs update.sh and fails unless it ends with code, says why and
// leaves the host as it was: its files, the container and the images it needs.
func (h *host) unchanged(code int) result {
	h.t.Helper()
	h.makeStateDir()
	files, before := tree(h.t, h.dir), h.state()
	got := h.run("update.sh")
	if got.code != code || !strings.HasPrefix(got.stderr, "ops-copilot-update: ") {
		h.t.Errorf("update.sh = %+v, want exit %d and a message", got, code)
	}
	if now := tree(h.t, h.dir); now != files {
		h.t.Errorf("the host changed from\n%s\nto\n%s", files, now)
	}
	after := h.state()
	for _, pair := range [][2]*container{{before.Container, after.Container}, {before.Unnamed, after.Unnamed}} {
		if !reflect.DeepEqual(pair[0], pair[1]) {
			h.t.Errorf("a container changed from %v to %v", pair[0], pair[1])
		}
	}
	for _, call := range after.Calls[len(before.Calls):] {
		for _, bad := range []string{"docker compose up", "docker stop", "docker image rm", "setpriv"} {
			if strings.HasPrefix(call, bad) {
				h.t.Errorf("called %q", call)
			}
		}
	}
	return got
}

// checkOrder fails unless calls holds a call containing each part, in order.
func checkOrder(t *testing.T, calls []string, parts ...string) {
	t.Helper()
	rest := calls
	for _, part := range parts {
		i := slices.IndexFunc(rest, func(c string) bool { return strings.Contains(c, part) })
		if i < 0 {
			t.Errorf("no call %q in its place among\n%s", part, strings.Join(calls, "\n"))
			return
		}
		rest = rest[i+1:]
	}
}

func TestImageFollowsInvestigator(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, config, tag string }{
		{"missing", "PUBLIC_URL=https://ops.example.org\n", apiTag},
		{"empty", "INVESTIGATOR=\n", apiTag},
		{"api", "INVESTIGATOR=api\n", apiTag},
		{"cli", "INVESTIGATOR=cli\n", cliTag},
		{"no newline at the end", "INVESTIGATOR=cli", cliTag},
		{"the last of two lines", "INVESTIGATOR=api\nINVESTIGATOR=cli\n", cliTag},
		{"the last of two lines is empty", "INVESTIGATOR=cli\nINVESTIGATOR=\n", apiTag},
		{"a blank before the key", " \tINVESTIGATOR=cli\n", cliTag},
		{"a carriage return", "INVESTIGATOR=cli\r\n", cliTag},
		{"a comment", "#INVESTIGATOR=cli\nINVESTIGATOR=api\n", apiTag},
		{"a line without =", "INVESTIGATOR=cli\nINVESTIGATOR\n", cliTag},
		{"only a line without =", "INVESTIGATOR\n", apiTag},
		{"a longer key", "XINVESTIGATOR=cli\n", apiTag},
		{"another longer key", "INVESTIGATOR_X=cli\n", apiTag},
		{"a byte order mark", "\ufeffINVESTIGATOR=cli\n", cliTag},
		{"a byte order mark and a comment", "\ufeff# the mode\nINVESTIGATOR=cli\n", cliTag},
		{"a byte order mark in the middle", "#\n\ufeffINVESTIGATOR=cli\n", apiTag},
		{"a trailing blank", "INVESTIGATOR=cli \n", ""},
		{"quotes", "INVESTIGATOR=\"cli\"\n", ""},
		{"upper case", "INVESTIGATOR=CLI\n", ""},
		{"a comment after the value", "INVESTIGATOR=cli #x\n", ""},
		{"two carriage returns", "INVESTIGATOR=cli\r\r\n", ""},
		{"another value", "INVESTIGATOR=sdk\n", ""},
		{"the last of two lines is bad", "INVESTIGATOR=cli\nINVESTIGATOR=sdk\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newUpdateHost(t)
			h.configure(tt.config)
			h.publish(apiTag, "one", good)
			h.publish(cliTag, "two", good)
			switch tt.tag {
			case apiTag:
				h.update(running(api("one"), ""))
			case cliTag:
				h.update(running(cli("two"), ""))
			default:
				got := h.unchanged(1)
				if !strings.Contains(got.stderr, "INVESTIGATOR") || strings.Contains(got.stderr, "sdk") {
					t.Errorf("stderr = %q, want the name of the variable and not its value", got.stderr)
				}
				if pulls := h.calls("docker pull"); len(pulls) != 0 {
					t.Errorf("pulled: %q", pulls)
				}
			}
		})
	}
}

func TestRefusesBadSettings(t *testing.T) {
	t.Parallel()
	refused := map[string][]string{
		"OPS_COPILOT_BIND": {
			"8080", ":8080", "[::1]:8080", "localhost:8080", "127.0.0.1", "127.0.0.1:", "127.0.0.1:0",
			"127.0.0.1:70000", "127.0.0.1:65536", "127.0.0.1:08080", "127.0.0.1:8080:8080", "127.0.0.1:8080/tcp",
			"256.0.0.1:8080", "127.0.0.256:8080", "127.0.1:8080", "127.0.0.1.1:8080", "127.0.0.010:8080",
			"127.0.0.1:8080 ", `"127.0.0.1:8080"`, "x@127.0.0.1:8080", "127.0.0.1:99999999999999999999",
		},
		"OPS_COPILOT_REGISTRY": {
			"ghcr.io/x y", `"ghcr.io/x"`, "ghcr.io/x ", "ghcr.io/$x", "ghcr.io/x@y", "-ghcr.io/x", "ghcr.io/x/", "ghcr.io/x;y",
		},
	}
	for key, values := range refused {
		for _, value := range values {
			t.Run(key+"="+value, func(t *testing.T) {
				t.Parallel()
				h := newUpdateHost(t)
				h.publish(apiTag, "one", good)
				h.settings("OPS_COPILOT_IMAGE=\n" + key + "=" + value + "\n")
				if got := h.unchanged(1); !strings.Contains(got.stderr, key) {
					t.Errorf("stderr = %q, want the name of the setting", got.stderr)
				}
				if pulls := h.calls("docker pull"); len(pulls) != 0 {
					t.Errorf("pulled: %q", pulls)
				}
			})
		}
	}
	for _, bind := range []string{"", "0.0.0.0:8080", "192.0.2.10:18080", "255.255.255.255:65535"} {
		t.Run("accepts "+bind, func(t *testing.T) {
			t.Parallel()
			h := newUpdateHost(t)
			h.publish("registry.example.org:5000/team/ops-copilot:main", "one", good)
			h.settings("OPS_COPILOT_REGISTRY=registry.example.org:5000/team\nOPS_COPILOT_BIND=" + bind + "\n")
			h.update(running("registry.example.org:5000/team/ops-copilot@"+digest("one"), ""))
			if bind == "" {
				bind = "127.0.0.1:8080"
			}
			checkOrder(t, h.state().Calls, "docker compose up -d", " http://"+bind+"/healthz")
		})
	}
	for _, value := range []string{`""`, `"` + api("one") + `"`, api("one") + " # pinned", "--privileged"} {
		for _, removed := range []bool{false, true} {
			t.Run(fmt.Sprintf("OPS_COPILOT_IMAGE=%.12s, removed %v", value, removed), func(t *testing.T) {
				t.Parallel()
				h := newRunningHost(t, good)
				h.publish(apiTag, "two", good)
				h.settings("OPS_COPILOT_IMAGE=" + value + "\n")
				if removed {
					h.setState(func(s *fakeState) { s.Container = nil })
				}
				got := h.unchanged(1)
				if !strings.Contains(got.stderr, "OPS_COPILOT_IMAGE") || strings.Contains(got.stderr, "someone removed") {
					t.Errorf("stderr = %q, want the name of the setting", got.stderr)
				}
			})
		}
	}
	t.Run("before a pending update goes on", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		h.publish(apiTag, "two", good)
		h.pending("start", api("two"), api("one"), started)
		h.settings("OPS_COPILOT_IMAGE=" + api("one") + "\nOPS_COPILOT_BIND=8080\n")
		h.unchanged(1)
	})
}

func TestFirstInstall(t *testing.T) {
	t.Parallel()
	h := newUpdateHost(t)
	h.publish(apiTag, "one", good)
	h.update(running(api("one"), ""))
	checkOrder(t, h.state().Calls,
		"docker pull "+apiTag, "docker pull "+api("one"), "docker compose config --quiet",
		"docker compose config --quiet", "docker compose up -d", "/healthz")
	for name, want := range map[string]os.FileMode{
		"state": os.ModeDir | 0o700,
		".env":  0o644,
	} {
		if fi, err := os.Stat(filepath.Join(h.dir, name)); err != nil {
			t.Error(err)
		} else if fi.Mode() != want {
			t.Errorf("%s has mode %v, want %v", name, fi.Mode(), want)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(h.dir, "state", "*.tmp.*")); len(left) != 0 {
		t.Errorf("temporary files left: %q", left)
	}
}

func TestUpToDate(t *testing.T) {
	t.Parallel()
	h := newRunningHost(t, good)
	h.unchanged(0)
	if calls := h.calls("docker compose"); len(calls) != 0 {
		t.Errorf("called %q", calls)
	}
}

func TestUpdateToNewDigest(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("0123456789abcdef", 3)[:40]
	settings := func(image string) string {
		return "# a comment \r\n  \nOPS_COPILOT_BIND=127.0.0.1:18080\nX_OPS_COPILOT_IMAGE=x\n" +
			image + "#OPS_COPILOT_IMAGE=old\n\\t 'kept' $y"
	}
	tests := []struct {
		name          string
		two           behaviour
		before, after string // .env, with one and two for the images
		commit        bool
	}{
		{"a commit", behaviour{Healthy: true, Revision: commit}, settings("OPS_COPILOT_IMAGE=one\n"), settings("OPS_COPILOT_IMAGE=two\n"), true},
		{"a dirty commit", behaviour{Healthy: true, Revision: commit + "-dirty"}, settings(" OPS_COPILOT_IMAGE=one\r\n"), settings("OPS_COPILOT_IMAGE=two\n"), false},
		{"a commit and more", behaviour{Healthy: true, Revision: commit + "\nforged line"}, settings(""), settings("") + "\nOPS_COPILOT_IMAGE=two\n", false},
		{"the 30th request", behaviour{Healthy: true, AnswersAfter: 29}, "OPS_COPILOT_IMAGE=one", "OPS_COPILOT_IMAGE=two", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newRunningHost(t, good)
			h.settings(strings.ReplaceAll(tt.before, "=one", "="+api("one")))
			h.publish(apiTag, "two", tt.two)

			got := h.update(running(api("two"), api("one")))

			if env, want := h.content(".env"), strings.ReplaceAll(tt.after, "=two", "="+api("two")); env != want {
				t.Errorf(".env = %q, want %q", env, want)
			}
			calls := h.state().Calls
			checkOrder(t, calls,
				"docker pull "+apiTag, "docker pull "+api("two"), "docker compose config --quiet",
				"date -u", "docker compose up -d", "/healthz")
			if requests := h.calls("/healthz"); len(requests) != tt.two.AnswersAfter+1 {
				t.Errorf("%d requests, want %d", len(requests), tt.two.AnswersAfter+1)
			}
			if !regexp.MustCompile(`answered /healthz after [0-9]+ s`).MatchString(got.stderr) {
				t.Errorf("stderr = %q, want the time it took", got.stderr)
			}
			if logged := strings.Contains(got.stderr, commit); logged != tt.commit {
				t.Errorf("the commit is logged: %v, want %v\n%s", logged, tt.commit, got.stderr)
			}
			if strings.Contains(got.stderr, "forged") || strings.Contains(got.stderr, "dirty") {
				t.Errorf("stderr = %q, want no label that is not a commit", got.stderr)
			}
		})
	}
}

func TestSwitchMode(t *testing.T) {
	t.Parallel()
	h := newRunningHost(t, good)
	h.publish(cliTag, "one-cli", good)
	h.configure("INVESTIGATOR=cli\n")
	h.update(running(cli("one-cli"), api("one")))
}

func TestCleanup(t *testing.T) {
	t.Parallel()
	// pinned returns the images the host has under a digest.
	pinned := func(h *host) []string {
		images := slices.DeleteFunc(h.state().Images, func(image string) bool { return !strings.Contains(image, "@") })
		slices.Sort(images)
		return images
	}
	check := func(t *testing.T, h *host, want ...string) {
		t.Helper()
		slices.Sort(want)
		if got := pinned(h); !slices.Equal(got, want) {
			t.Errorf("images = %q, want %q", got, want)
		}
	}

	t.Run("the third image removes the first", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		h.publish(apiTag, "two", good)
		h.update(running(api("two"), api("one")))
		check(t, h, api("one"), api("two"))
		h.publish(apiTag, "three", good)
		h.update(running(api("three"), api("two")))
		check(t, h, api("two"), api("three"))
	})
	t.Run("a switch of mode and back", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		h.publish(cliTag, "one-cli", good)
		h.configure("INVESTIGATOR=cli\n")
		h.update(running(cli("one-cli"), api("one")))
		h.configure("INVESTIGATOR=api\n")
		h.update(running(api("one"), cli("one-cli")))
		check(t, h, api("one"), cli("one-cli"))
	})
	t.Run("the failed image at the next success", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		h.publish(apiTag, "bad", behaviour{})
		back := running(api("one"), "")
		back.code, back.failed = 1, api("bad")
		h.update(back)
		check(t, h, api("one"), api("bad"))
		h.publish(apiTag, "three", good)
		h.update(running(api("three"), api("one")))
		check(t, h, api("one"), api("three"))
	})
	t.Run("a failure is only logged", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		h.publish(apiTag, "two", good)
		h.update(running(api("two"), api("one")))
		h.publish(apiTag, "three", good)
		h.setState(func(s *fakeState) { s.RemoveFails = true })
		if got := h.update(running(api("three"), api("two"))); !strings.Contains(got.stderr, api("one")) {
			t.Errorf("stderr = %q, want the image that stays", got.stderr)
		}
	})
}

func TestPullFailureChangesNothing(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*fakeState){
		"by tag":       func(s *fakeState) { s.PullFails = "tag" },
		"by digest":    func(s *fakeState) { s.PullFails = "digest" },
		"no digest":    func(s *fakeState) { s.PullOutput = "Status: Downloaded newer image\n" },
		"short digest": func(s *fakeState) { s.PullOutput = "Digest: sha256:abc\n" },
		"long digest":  func(s *fakeState) { s.PullOutput = "Digest: " + digest("two") + "0\n" },
		"docker down":  func(s *fakeState) { s.DaemonDown = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRunningHost(t, good)
			h.publish(apiTag, "two", good)
			h.setState(change)
			h.unchanged(1)
		})
	}
}

func TestConfigFailureChangesNothing(t *testing.T) {
	t.Parallel()
	h := newRunningHost(t, good)
	h.publish(apiTag, "two", good)
	h.setState(func(s *fakeState) { s.ConfigFails = true })
	got := h.unchanged(1)
	if strings.Contains(got.stderr, "compose says why") {
		t.Errorf("stderr = %q, want nothing Compose printed", got.stderr)
	}
	if !strings.Contains(got.stderr, "OPS_COPILOT_IMAGE="+api("two")+" docker compose config --quiet") {
		t.Errorf("stderr = %q, want the command to run by hand", got.stderr)
	}
	// Nothing keeps the image from being tried again.
	h.setState(func(s *fakeState) { s.ConfigFails = false })
	h.update(running(api("two"), api("one")))
}

func TestStoppedContainerIsLeftAlone(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"exited", "paused", "missing"} {
		for _, failed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, failed %v", status, failed), func(t *testing.T) {
				t.Parallel()
				h := newRunningHost(t, good)
				h.publish(apiTag, "two", good)
				h.setState(func(s *fakeState) {
					s.Container.Status = status
					if status == "missing" {
						s.Container = nil
					}
				})
				code := 0
				if failed {
					code = 1
					h.stateFile("failed", "image="+api("bad")+"\nat="+started+"\n")
				}
				h.unchanged(code)
				if pulls := h.calls("docker pull"); len(pulls) != 0 {
					t.Errorf("pulled: %q", pulls)
				}
			})
		}
	}
}

// TestContainerWithoutItsName: a docker compose up killed halfway left the
// container under a temporary name, so nobody removed it.
func TestContainerWithoutItsName(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, h *host, got result) {
		t.Helper()
		mentions(t, got, "docker rm -f "+unnamedID, "cd "+h.dir+" && docker compose up -d")
		if strings.Contains(got.stderr, "someone removed") {
			t.Errorf("stderr = %q, want no word of a removed container", got.stderr)
		}
	}
	for _, status := range []string{"created", "running", "exited"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			h := newRunningHost(t, good)
			h.publish(apiTag, "two", good)
			h.setState(func(s *fakeState) {
				s.Container, s.Unnamed = nil, &container{Image: api("one"), Status: status}
			})
			check(t, h, h.unchanged(1))
		})
	}
	t.Run("made by docker compose run", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		h.publish(apiTag, "two", good)
		h.setState(func(s *fakeState) {
			s.Container, s.Unnamed = nil, &container{Image: api("one"), Status: "exited", OneOff: true}
		})
		mentions(t, h.unchanged(0), "someone removed the container")
	})
	t.Run("not a container id", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		h.publish(apiTag, "two", good)
		h.setState(func(s *fakeState) { s.ListOutput = "--help" })
		mentions(t, h.unchanged(1), "docker ps")
	})
	t.Run("before the first install", func(t *testing.T) {
		t.Parallel()
		h := newUpdateHost(t)
		h.publish(apiTag, "one", good)
		h.setState(func(s *fakeState) { s.Unnamed = &container{Image: api("one"), Status: "exited"} })
		check(t, h, h.unchanged(1))
	})
	t.Run("after a pending update", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		h.publish(apiTag, "two", good)
		h.setState(func(s *fakeState) { s.KillInUp = true })
		if got := h.run("update.sh"); got.code != -1 {
			t.Fatalf("update.sh = %+v, want it killed", got)
		}
		// The next run finishes the update by itself.
		mentions(t, h.update(running(api("two"), api("one"))), "removing the container "+unnamedID)
		if left := h.state().Unnamed; left != nil {
			t.Errorf("%v is left", left)
		}
		h.unchanged(0)
	})
	// What a kill leaves with Compose 2.32 and 5.6: the old container stopped,
	// and the new one not started.
	for _, status := range []string{"created", "running"} {
		t.Run("after a pending update, beside the old one, "+status, func(t *testing.T) {
			t.Parallel()
			h := newRunningHost(t, good)
			h.publish(apiTag, "two", good)
			h.pending("start", api("two"), api("one"), started)
			h.setState(func(s *fakeState) {
				s.Images = append(s.Images, api("two"))
				s.Container.Status, s.Unnamed = "exited", &container{Image: api("two"), Status: status}
			})
			h.update(running(api("two"), api("one")))
			if left := h.state().Unnamed; left != nil {
				t.Errorf("%v is left", left)
			}
		})
	}
	t.Run("after a pending update, not removed", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		h.publish(apiTag, "two", good)
		h.pending("start", api("two"), api("one"), started)
		h.setState(func(s *fakeState) {
			s.Images = append(s.Images, api("two"))
			s.Container, s.Unnamed, s.StopFails = nil, &container{Image: api("two"), Status: "running"}, true
		})
		mentions(t, h.run("update.sh"), "docker rm -f "+unnamedID)
		if ups := h.calls("docker compose up"); len(ups) != 0 || !exists(t, filepath.Join(h.dir, "state", "update")) {
			t.Errorf("called %q, or the update is not pending any more", ups)
		}
		h.setState(func(s *fakeState) { s.StopFails = false })
		h.update(running(api("two"), api("one")))
	})
	t.Run("after a start", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		h.publish(apiTag, "two", good)
		h.setState(func(s *fakeState) {
			s.Container.Status = "created"
			s.Unnamed = &container{Image: api("one"), Status: "created"}
		})
		check(t, h, h.update(outcome{code: 1, container: "none", image: api("one")}))
		if pulls := h.calls("docker pull"); len(pulls) != 0 {
			t.Errorf("pulled: %q", pulls)
		}
	})
}

// TestMissingCommandChangesNothing: without the command an image would seem
// to fail.
func TestMissingCommandChangesNothing(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"curl", "docker", "setpriv"} {
		for _, phase := range []string{"", "start", "rollback"} {
			t.Run(name+" "+phase, func(t *testing.T) {
				t.Parallel()
				h := newRunningHost(t, good)
				h.publish(apiTag, "two", good)
				if phase != "" {
					h.pending(phase, api("two"), api("one"), started)
				}
				if err := os.Remove(filepath.Join(h.bin, name)); err != nil {
					t.Fatal(err)
				}
				mentions(t, h.unchanged(1), "missing: "+name)
				if calls := h.state().Calls; len(calls) != 0 {
					t.Errorf("called %q", calls)
				}
			})
		}
	}
}

func TestDeadContainerFails(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"dead", "removing"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			h := newRunningHost(t, good)
			h.publish(apiTag, "two", good)
			h.setState(func(s *fakeState) { s.Container.Status = status })
			h.unchanged(1)
		})
	}
}

func TestCreatedContainerIsStarted(t *testing.T) {
	t.Parallel()
	t.Run("then goes on to compare", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		h.publish(apiTag, "two", good)
		h.setState(func(s *fakeState) { s.Container.Status = "created" })
		h.update(running(api("two"), api("one")))
		checkOrder(t, h.state().Calls, "docker compose up -d", "/healthz", "docker pull "+apiTag, "docker compose up -d")
	})
	t.Run("no answer", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		h.publish(apiTag, "one", behaviour{})
		h.setState(func(s *fakeState) { s.Container.Status = "created" })
		want := running(api("one"), "")
		want.code = 1
		h.update(want)
		if pulls := h.calls("docker pull"); len(pulls) != 0 {
			t.Errorf("pulled: %q", pulls)
		}
	})
}

// lose removes directories of the install directory, with what is in them.
func (h *host) lose(names ...string) {
	h.t.Helper()
	for _, name := range names {
		if err := os.RemoveAll(filepath.Join(h.dir, name)); err != nil {
			h.t.Fatal(err)
		}
	}
}

// refusesWithout runs update.sh and fails unless it changes nothing, pulls
// nothing and says what to do about each directory in missing, and only those.
func (h *host) refusesWithout(missing ...string) {
	h.t.Helper()
	got := h.unchanged(1)
	if pulls := h.calls("docker pull"); len(pulls) != 0 {
		h.t.Errorf("pulled: %q", pulls)
	}
	lines := strings.Split(strings.TrimSuffix(got.stderr, "\n"), "\n")
	if len(lines) != len(missing) {
		h.t.Fatalf("stderr = %q, want one line for each of %q", got.stderr, missing)
	}
	for i, name := range missing {
		want := []string{
			filepath.Join(h.dir, name) + " is missing or not a directory",
			"cannot start without it", "nothing was changed", "install.sh",
		}
		if name == "data" {
			want = append(want, "the database, the uploads and the daily backups", "put it back", "but empty")
		}
		for _, part := range want {
			if !strings.Contains(lines[i], part) {
				h.t.Errorf("no %q in %q", part, lines[i])
			}
		}
		if name != "data" && strings.Contains(lines[i], "put it back") {
			h.t.Errorf("%q speaks of data/", lines[i])
		}
		// install.sh makes data/ too, and that can cost the database.
		if first := strings.Contains(lines[i], "deal with data/ first"); first != (name == "claude" && len(missing) == 2) {
			h.t.Errorf("%q says to deal with data/ first: %v", lines[i], first)
		}
	}
}

// TestMissingDirectoryRefuses: the container cannot start without data/ or
// claude/, so an update would stop a container that runs and blame the image
// (ADR 0035).
func TestMissingDirectoryRefuses(t *testing.T) {
	t.Parallel()
	hosts := map[string]func(t *testing.T) *host{
		"a new image waits": func(t *testing.T) *host {
			t.Helper()
			h := newRunningHost(t, good)
			h.publish(apiTag, "two", good)
			return h
		},
		"up to date": func(t *testing.T) *host {
			t.Helper()
			return newRunningHost(t, good)
		},
		"first install": func(t *testing.T) *host {
			t.Helper()
			h := newUpdateHost(t)
			h.publish(apiTag, "one", good)
			return h
		},
	}
	for _, status := range []string{"created", "restarting"} {
		hosts[status] = func(t *testing.T) *host {
			t.Helper()
			h := newRunningHost(t, good)
			h.publish(apiTag, "two", good)
			h.setState(func(s *fakeState) { s.Container.Status = status })
			return h
		}
	}
	for name, arrange := range hosts {
		for _, missing := range [][]string{{"data"}, {"claude"}, {"data", "claude"}} {
			t.Run(name+", without "+strings.Join(missing, " and "), func(t *testing.T) {
				t.Parallel()
				h := arrange(t)
				h.lose(missing...)
				h.refusesWithout(missing...)
			})
		}
	}
}

// TestDirectoryReplaced: what counts is whether it is a directory, also behind
// a symlink.
func TestDirectoryReplaced(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"data", "claude"} {
		t.Run(name+" is a file", func(t *testing.T) {
			t.Parallel()
			h := newRunningHost(t, good)
			h.lose(name)
			writeFile(t, filepath.Join(h.dir, name), "")
			h.refusesWithout(name)
		})
		t.Run(name+" is a symlink to nothing", func(t *testing.T) {
			t.Parallel()
			h := newRunningHost(t, good)
			h.lose(name)
			symlink(t, filepath.Join(h.dir, "gone"), filepath.Join(h.dir, name))
			h.refusesWithout(name)
		})
		t.Run(name+" is a symlink to a directory", func(t *testing.T) {
			t.Parallel()
			h := newRunningHost(t, good)
			h.publish(apiTag, "two", good)
			h.lose(name)
			elsewhere := filepath.Join(filepath.Dir(h.dir), "elsewhere")
			mkdir(t, elsewhere, 0o700)
			symlink(t, elsewhere, filepath.Join(h.dir, name))
			h.update(running(api("two"), api("one")))
		})
	}
}

// TestMissingDirectoryMadeAgain: install.sh makes the directory and starts the
// next run, which installs the image the refused one left alone.
func TestMissingDirectoryMadeAgain(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"data", "claude"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newConfiguredHost(t, configured)
			h.install(0)
			h.publish(apiTag, "two", good)
			h.lose(name)
			h.setState(func(s *fakeState) { s.Calls = nil })
			h.refusesWithout(name)
			if got, want := h.after(h.install(0)), running(api("two"), api("one")); got != want {
				t.Errorf("after install.sh: %+v, want %+v", got, want)
			}
		})
	}
}

// TestMissingDirectoryKeepsEarlierAnswers: a container that someone stopped,
// or that cannot be updated, gets the answer it gets with the directories.
func TestMissingDirectoryKeepsEarlierAnswers(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		change func(*fakeState)
		code   int
		want   string
	}{
		"exited":  {func(s *fakeState) { s.Container.Status = "exited" }, 0, "someone stopped the container"},
		"paused":  {func(s *fakeState) { s.Container.Status = "paused" }, 0, "someone stopped the container"},
		"removed": {func(s *fakeState) { s.Container = nil }, 0, "someone removed the container"},
		"dead":    {func(s *fakeState) { s.Container.Status = "dead" }, 1, "the container is in the state dead"},
		"without its name": {func(s *fakeState) {
			s.Container, s.Unnamed = nil, &container{Image: api("one"), Status: "running"}
		}, 1, "docker rm -f " + unnamedID},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRunningHost(t, good)
			h.publish(apiTag, "two", good)
			h.setState(tt.change)
			h.lose("data", "claude")
			got := h.unchanged(tt.code)
			mentions(t, got, tt.want)
			if strings.Contains(got.stderr, "is missing") {
				t.Errorf("stderr = %q, want no word of a directory", got.stderr)
			}
		})
	}
}

func TestLockHeld(t *testing.T) {
	t.Parallel()
	h := newRunningHost(t, good)
	h.publish(apiTag, "two", good)
	lock, err := os.OpenFile(filepath.Join(h.dir, "state", "lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if err := flock(lock); err != nil {
		t.Fatal(err)
	}
	h.unchanged(0)
	if calls := h.state().Calls; len(calls) != 0 {
		t.Errorf("called %q", calls)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil { //nolint:gosec // G115: a file descriptor fits an int
		t.Fatal(err)
	}
	h.update(running(api("two"), api("one")))
}

func TestCleanEnvironment(t *testing.T) {
	t.Parallel()
	h := newRunningHost(t, behaviour{Healthy: true, Migrations: "v1"})
	h.publish(apiTag, "bad", behaviour{Migrations: "v1, bad v2"})
	h.env = []string{"OPS_COPILOT_IMAGE=" + api("shell"), "COMPOSE_IMAGE=" + api("shell"), "COMPOSE_FILE=other.yaml", "MARKER=x",
		"DOCKER_HOST=tcp://192.0.2.1:2375", "DOCKER_CONTEXT=other", "DOCKER_CONFIG=/tmp"}
	want := running(api("one"), "")
	want.code, want.failed = 1, api("bad")
	h.update(want)

	// The next update removes an image, so every docker command is seen.
	h.publish(apiTag, "three", v1)
	h.update(running(api("three"), api("one")))

	seen, commands := map[string]int{}, map[string]bool{}
	for _, call := range h.state().Environments {
		line, env := call[0], call[1:]
		allowed := []string{"PATH"}
		if rest, ok := strings.CutPrefix(line, "docker "); ok {
			allowed = []string{"HOME", "PATH"}
			name, _, _ := strings.Cut(rest, " ")
			commands[name] = true
		}
		switch {
		case strings.HasPrefix(line, "docker compose "):
			seen["compose"]++
			if image := "OPS_COPILOT_IMAGE=" + api("bad"); slices.Contains(env, image) || slices.Contains(env, "OPS_COPILOT_IMAGE="+api("three")) {
				allowed = []string{"HOME", "OPS_COPILOT_IMAGE", "PATH"}
				seen["compose with the image"]++
				if line != "docker compose config --quiet" {
					t.Errorf("%s got %s", line, image)
				}
			}
		case strings.Contains(line, "/snapshots.sh restore "), strings.Contains(line, "/snapshots.sh clear "):
			seen["snapshots.sh"]++
			if !strings.HasPrefix(line, "setpriv --reuid=65532 --regid=65532 --clear-groups --no-new-privs ") {
				t.Errorf("snapshots.sh runs as %q", line)
			}
		}
		var names []string
		for _, variable := range env {
			name, value, _ := strings.Cut(variable, "=")
			names = append(names, name)
			if value == "" {
				t.Errorf("%s got an empty %s", line, name)
			}
		}
		slices.Sort(names)
		if !slices.Equal(names, allowed) {
			t.Errorf("%s got the variables %q, want %q", line, names, allowed)
		}
	}
	// For each of the two updates config with the new image; then config and
	// up for each of the three starts.
	if seen["compose"] != 8 || seen["compose with the image"] != 2 || seen["snapshots.sh"] != 2 {
		t.Errorf("calls = %v", seen)
	}
	if got, want := slices.Sorted(maps.Keys(commands)), []string{"compose", "image", "inspect", "logs", "ps", "pull", "stop"}; !slices.Equal(got, want) {
		t.Errorf("docker commands = %q, want %q", got, want)
	}
}

func TestNoSecretInOutput(t *testing.T) {
	t.Parallel()
	const marker = "s3cr3t-marker"
	config := "PUBLIC_URL=https://ops.example.org\n"
	for _, name := range secretVars {
		config += name + "=" + marker + "\n"
	}
	bad := behaviour{Answer: marker + "\n200", Migrations: "v1, bad v2"}
	tests := []struct {
		name    string
		arrange func(h *host)
		code    int
	}{
		{"an update", func(h *host) { h.publish(apiTag, "two", good) }, 0},
		{"a rollback", func(h *host) { h.publish(apiTag, "two", bad) }, 1},
		{"a wrong answer", func(h *host) { h.publish(apiTag, "two", behaviour{Answer: marker + "\n200"}) }, 1},
		{"a failed up", func(h *host) { h.publish(apiTag, "two", behaviour{UpFails: true}) }, 1},
		{"a refused configuration", func(h *host) {
			h.publish(apiTag, "two", good)
			h.configure(config + "NOTE " + marker + "=x\n")
		}, 1},
		{"a configuration refused in the middle of an update", func(h *host) {
			h.publish(apiTag, "two", good)
			h.pending("start", api("two"), api("one"), h.Now().Format(startedLayout))
			h.configure(config + marker + " NOTE\n")
		}, 1},
		{"a resumed update", func(h *host) {
			h.publish(apiTag, "two", good)
			h.pending("start", api("two"), api("one"), h.Now().Format(startedLayout))
		}, 0},
		{"a resumed rollback", func(h *host) {
			h.publish(apiTag, "two", bad)
			h.pending("rollback", api("two"), api("one"), h.Now().Format(startedLayout))
		}, 1},
		{"a bad mode", func(h *host) { h.configure(config + "INVESTIGATOR=" + marker + "\n") }, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newRunningHost(t, behaviour{Healthy: true, Migrations: "v1"})
			h.configure(config)
			tt.arrange(h)
			got := h.run("update.sh")
			if got.code != tt.code || got.stderr == "" {
				t.Errorf("update.sh = %+v, want exit %d and a message", got, tt.code)
			}
			if strings.Contains(got.stdout+got.stderr, marker) {
				t.Errorf("a secret is in the output:\n%s%s", got.stdout, got.stderr)
			}
		})
	}
}

func TestTraceShowsNoSecret(t *testing.T) {
	t.Parallel()
	const marker = "s3cr3t-marker"
	h := newRunningHost(t, good)
	h.publish(apiTag, "two", good)
	h.configure("GOOGLE_CLIENT_SECRET=" + marker + "\n")
	got := h.run(filepath.Join(h.tools, "bash"), "-x", filepath.Join(h.dir, "update.sh"))
	if o, want := h.after(got), running(api("two"), api("one")); o != want {
		t.Errorf("after update.sh:\n %+v, want\n %+v", o, want)
	}
	if strings.Contains(got.stderr, marker) || !strings.HasPrefix(got.stderr, "+ set +x\nops-copilot-update: ") {
		t.Errorf("stderr = %q, want no trace", got.stderr)
	}
}

// TestDockerOutputIsFormatted checks the check that every host of these tests
// makes at each call.
func TestDockerOutputIsFormatted(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]bool{
		"inspect ops-copilot":                  true,
		"inspect --type container ops-copilot": true,
		"container inspect ops-copilot":        true,
		"image inspect ops-copilot":            true,
		"info":                                 true,
		"inspect -f {{.State.Status}} x":       false,
		"image inspect --format {{.Id}} x":     false,
		"info --format={{.SecurityOptions}}":   false,
		"image rm inspect":                     false,
		"compose up -d":                        false,
		"":                                     false,
	} {
		if got := unformatted(strings.Fields(line)); got != want {
			t.Errorf("unformatted(%q) = %v, want %v", line, got, want)
		}
	}
}
