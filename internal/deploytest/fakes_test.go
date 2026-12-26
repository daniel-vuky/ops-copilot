package deploytest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// startedLayout is the form of <started> and of the time in a snapshot name
// (ADR 0005 decision 3).
const startedLayout = "20060102T150405Z"

// fakeState is what the fake commands of one host know and record. It is a
// file and not an environment variable because the scripts pass on only PATH.
type fakeState struct {
	// Clock is the time the fake date prints. The fake sleep moves it, and
	// so does each restart of a container whose migration failed.
	Clock time.Time
	// DiskFree is the free room in bytes the fake df prints.
	DiskFree int64

	// Tags is the registry: the digest each moving tag names.
	Tags map[string]string
	// Images are the references the host has.
	Images []string
	// Container is the container ops-copilot, nil when there is none.
	Container *container
	// Unnamed is a container of the same Compose service that a docker
	// compose up killed halfway left under its temporary name.
	Unnamed *container
	// Behaviour says how the image with a digest behaves.
	Behaviour map[string]behaviour
	// Requests counts the /healthz requests since the container started.
	Requests int

	// PullFails makes docker pull fail: "tag" or "digest" for one of the two
	// pulls of an update.
	PullFails string
	// ListOutput replaces what docker ps prints.
	ListOutput string
	// PullOutput replaces what a pull by tag prints.
	PullOutput string
	// ConfigFails, StopFails and RemoveFails make docker compose config,
	// docker stop and docker image rm fail.
	ConfigFails, StopFails, RemoveFails bool
	// DaemonDown makes every docker command fail.
	DaemonDown bool

	// UID is the user id prints, root in a new host, and Machine the
	// architecture uname prints.
	UID     int
	Machine string
	// ComposeVersion is what docker compose version prints; empty is a Docker
	// without Compose.
	ComposeVersion string
	// SecurityOptions are those docker info prints.
	SecurityOptions []string
	// Unreachable makes the install directory one that uid 65532 cannot get
	// into, because of a directory above it.
	Unreachable bool
	// PlantAtChown maps symlinks to their targets. The chown of the directory
	// a symlink is in makes it first, in place of what is there: whoever owns
	// the directory uses the last moment.
	PlantAtChown map[string]string
	// SystemState is what systemctl is-system-running prints.
	SystemState string
	// LoadedUnits are the unit files systemd knows, by name: those of units/
	// at the last daemon-reload.
	LoadedUnits map[string]string
	// TimerEnabled says that the update timer is enabled and runs.
	TimerEnabled bool
	// Journal is what the update service printed.
	Journal string

	// KillAt kills the script and all it started at the call with this
	// number, from 1, before the call has any effect. 0 is never.
	KillAt int
	// KillInUp kills the script and all it started inside the next docker
	// compose up, when the new container runs and has no name yet.
	KillInUp bool
	// Calls lists every fake command line, in order. An argument that holds
	// more than plain characters is quoted, so a blank in it shows.
	Calls []string
	// Environments holds the environment of each docker and setpriv call,
	// after its command line.
	Environments [][]string
	// Faults are the calls no script may make; each fails the test.
	Faults []string
}

// container is a container of a host.
type container struct {
	Image, Status string
	// OneOff says that docker compose run made it.
	OneOff bool
}

// The ids of the container ops-copilot and of the one without its name.
var (
	namedID   = strings.Repeat("c0de", 16)
	unnamedID = strings.Repeat("fade", 16)
)

// current returns the container that serves /healthz, nil when there is none.
func (s *fakeState) current() *container {
	if s.Container != nil {
		return s.Container
	}
	return s.Unnamed
}

// find returns the container with a name or an id, nil when there is none.
func (s *fakeState) find(ref string) *container {
	switch ref {
	case "ops-copilot", namedID:
		return s.Container
	case unnamedID:
		return s.Unnamed
	}
	return nil
}

// runs reports whether the container uses the database.
func (c *container) runs() bool {
	return c != nil && (c.Status == "running" || c.Status == "restarting")
}

// behaviour is what an image does. The zero value runs and never answers.
type behaviour struct {
	// Healthy makes a running container answer /healthz with 200 and ok.
	Healthy bool
	// AnswersAfter is the number of requests it leaves without an answer
	// first.
	AnswersAfter int
	// Answer is given instead when not empty: the body, a newline and the
	// status code.
	Answer string
	// UpFails makes docker compose up fail once the container is created, and
	// NoContainer before it is, with the old container removed.
	UpFails, NoContainer bool
	// Migrations names the set in migrationSets the image opens the database
	// in data/ with. When that fails the container is restarted, Restarts
	// times within the call of docker compose up.
	Migrations string
	Restarts   int
	// Revision is the revision label.
	Revision string
}

// migrationSets are what the images of the tests know, by the name in
// behaviour.Migrations.
var migrationSets = map[string]fstest.MapFS{
	"v1":              migrationSet(migration1),
	"v1, bad v2":      migrationSet(migration1, badMigration),
	"v1, v2":          migrationSet(migration1, migration2),
	"v1, v2, bad v3":  migrationSet(migration1, migration2, badMigration),
	"v1, v2, good v3": migrationSet(migration1, migration2, migration3),
}

// migration3 is the third migration, corrected.
const migration3 = "CREATE TABLE c(id INTEGER PRIMARY KEY) STRICT;\n"

// digest returns the digest of the image a test calls name.
func digest(name string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(name)))
}

// fakeCall is one run of a fake command.
type fakeCall struct {
	name  string
	args  []string
	state string // the path of the state file
}

// fakes are the commands this test binary plays, by the name it is called
// with.
var fakes = map[string]func(*fakeCall) int{
	"chown":     fakeChown,
	"curl":      fakeCurl,
	"date":      fakeDate,
	"df":        fakeDF,
	"docker":    fakeDocker,
	"id":        fakeID,
	"setpriv":   fakeSetpriv,
	"sleep":     fakeSleep,
	"systemctl": fakeSystemctl,
	"uname":     fakeUname,
}

// recordable are the real commands host.record can put the recorder before.
var recordable = []string{"chmod", "cp", "flock", "mkdir", "mv", "rm", "sync"}

// TestMain plays a fake command when the test binary runs under the name of
// one, through a symlink in the bin/ of a host, and the tests otherwise.
func TestMain(m *testing.M) {
	name := filepath.Base(os.Args[0])
	play, ok := fakes[name]
	if !ok && slices.Contains(recordable, name) {
		play, ok = runReal, true
	}
	if !ok {
		os.Exit(m.Run())
	}
	bin, _, _ := strings.Cut(os.Getenv("PATH"), string(os.PathListSeparator))
	c := &fakeCall{name: name, args: os.Args[1:], state: stateFile(bin)}
	c.record()
	os.Exit(play(c))
}

// plainWord matches an argument that needs no quotes in Calls.
var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./:=@%+,?^$*{}~-]+$`)

// line returns the command line of the call.
func (c *fakeCall) line() string {
	words := []string{c.name}
	for _, arg := range c.args {
		if !plainWord.MatchString(arg) {
			arg = strconv.Quote(arg)
		}
		words = append(words, arg)
	}
	return strings.Join(words, " ")
}

// record adds the call to the state, and kills the script when it is the call
// to be killed at.
func (c *fakeCall) record() {
	kill := false
	c.update(func(s *fakeState) {
		s.Calls = append(s.Calls, c.line())
		kill = len(s.Calls) == s.KillAt
		if c.name == "setpriv" || c.name == "docker" {
			s.Environments = append(s.Environments, append([]string{c.line()}, os.Environ()...))
		}
		if c.name == "docker" && unformatted(c.args) {
			s.Faults = append(s.Faults, "no format, so it would print every variable of the container: "+c.line())
		}
	})
	if kill {
		killScript()
	}
}

// killScript kills the script under test with everything it started, this
// fake included.
func killScript() {
	_ = syscall.Kill(0, syscall.SIGKILL) // the process group host.run made
}

// has reports whether the arguments start with want.
func (c *fakeCall) has(want ...string) bool {
	return len(c.args) >= len(want) && slices.Equal(c.args[:len(want)], want)
}

// unformatted reports whether docker with these arguments prints a whole
// object, with the configuration in it (ADR 0028 decision 10).
func unformatted(args []string) bool {
	if len(args) == 0 || (args[0] != "info" && !slices.Contains(args[:min(2, len(args))], "inspect")) {
		return false
	}
	return !slices.ContainsFunc(args, func(arg string) bool {
		return arg == "-f" || arg == "--format" || strings.HasPrefix(arg, "--format=")
	})
}

// update changes the state of the host. A fake reads the state with it too.
func (c *fakeCall) update(change func(*fakeState)) {
	if err := updateState(c.state, change); err != nil {
		fmt.Fprintf(os.Stderr, "fake %s: %v\n", c.name, err)
		os.Exit(125)
	}
}

// read returns the state of the host.
func (c *fakeCall) read() (got fakeState) {
	c.update(func(s *fakeState) { got = *s })
	return got
}

// refuse ends a call the fake does not know, so that a script cannot come to
// rely on an answer the real command would not give.
func (c *fakeCall) refuse() int {
	fault := fmt.Sprintf("fake %s: unexpected arguments %q", c.name, c.args)
	c.update(func(s *fakeState) { s.Faults = append(s.Faults, fault) })
	fmt.Fprintln(os.Stderr, fault)
	return 125
}

// fail ends a call as the real command does when it cannot do its work.
func (c *fakeCall) fail(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	return 1
}

// Now makes a call a clock.Clock for the store of a fake container.
func (c *fakeCall) Now() time.Time {
	return c.read().Clock
}

// runReal runs the real command of that name, from tools/, which PATH names
// after the recorder.
func runReal(c *fakeCall) int {
	_, rest, _ := strings.Cut(os.Getenv("PATH"), string(os.PathListSeparator))
	for _, dir := range filepath.SplitList(rest) {
		path := filepath.Join(dir, c.name)
		if _, err := os.Stat(path); err == nil { //nolint:gosec // G703: PATH is the one host.run set
			return c.exec(path, append([]string{c.name}, c.args...))
		}
	}
	return c.refuse()
}

// exec replaces the fake by another program.
func (c *fakeCall) exec(path string, argv []string) int {
	return c.fail("%s: %v", path, syscall.Exec(path, argv, os.Environ())) //nolint:gosec // G204: a command of the script under test
}

// fakeDate prints the clock of the host in the form of <started>.
func fakeDate(c *fakeCall) int {
	if !slices.Equal(c.args, []string{"-u", "+%Y%m%dT%H%M%SZ"}) {
		return c.refuse()
	}
	fmt.Println(c.Now().UTC().Format(startedLayout))
	return 0
}

// fakeDF prints the free room of the host as GNU df does.
func fakeDF(c *fakeCall) int {
	if len(c.args) != 4 || !c.has("-B1", "--output=avail", "--") {
		return c.refuse()
	}
	if fi, err := os.Stat(c.args[3]); err != nil || !fi.IsDir() {
		return c.refuse()
	}
	fmt.Printf("%11s\n%11d\n", "Avail", c.read().DiskFree)
	return 0
}

// fakeSleep moves the clock instead of waiting.
func fakeSleep(c *fakeCall) int {
	d, err := time.ParseDuration(strings.Join(c.args, " ") + "s")
	if err != nil {
		return c.refuse()
	}
	c.update(func(s *fakeState) { s.Clock = s.Clock.Add(d) })
	return 0
}

// fakeSetpriv runs the command after its options, as the same user.
func fakeSetpriv(c *fakeCall) int {
	options := []string{"--reuid=65532", "--regid=65532", "--clear-groups", "--no-new-privs"}
	if !c.has(options...) || len(c.args) == len(options) {
		return c.refuse()
	}
	command := c.args[len(options):]
	if slices.Contains(command, "restore") {
		c.update(func(s *fakeState) {
			if s.Container.runs() || s.Unnamed.runs() {
				s.Faults = append(s.Faults, "the database is restored while a container uses it: "+c.line())
			}
		})
	}
	if c.read().Unreachable {
		return c.fail("setpriv: failed to execute %s: Permission denied", command[0])
	}
	path, err := exec.LookPath(command[0])
	if err != nil {
		return c.fail("setpriv: %v", err)
	}
	return c.exec(path, command)
}

// fakeID prints the user the script runs as.
func fakeID(c *fakeCall) int {
	if !slices.Equal(c.args, []string{"-u"}) {
		return c.refuse()
	}
	fmt.Println(c.read().UID)
	return 0
}

// fakeUname prints the architecture of the host.
func fakeUname(c *fakeCall) int {
	if !slices.Equal(c.args, []string{"-m"}) {
		return c.refuse()
	}
	fmt.Println(c.read().Machine)
	return 0
}

// fakeChown changes nothing, because the tests do not run as root. Calls
// shows what it was asked for.
func fakeChown(c *fakeCall) int {
	if len(c.args) != 3 || c.args[1] != "--" {
		return c.refuse()
	}
	for link, target := range c.read().PlantAtChown {
		if filepath.Dir(link) != c.args[2] {
			continue
		}
		if err := os.RemoveAll(link); err != nil { //nolint:gosec // G703: a path of the test's host
			return c.fail("plant: %v", err)
		}
		if err := os.Symlink(target, link); err != nil { //nolint:gosec // G703: a path of the test's host
			return c.fail("plant: %v", err)
		}
	}
	if _, err := os.Stat(c.args[2]); err != nil {
		return c.fail("chown: %v", err)
	}
	return 0
}

// fakeSystemctl plays systemd, whose unit directory is units/ of the host.
func fakeSystemctl(c *fakeCall) int {
	const timer, service = "ops-copilot-update.timer", "ops-copilot-update.service"
	switch {
	case slices.Equal(c.args, []string{"is-system-running"}):
		state := c.read().SystemState
		if state != "" {
			fmt.Println(state)
		}
		if state != "running" {
			return 1
		}
		return 0
	case slices.Equal(c.args, []string{"daemon-reload"}):
		units := map[string]string{}
		for _, name := range []string{timer, service} {
			content, err := os.ReadFile(filepath.Join(unitDir(filepath.Dir(c.state)), name)) //nolint:gosec // G304: a path of the test's host
			if err == nil {
				units[name] = string(content)
			}
		}
		c.update(func(s *fakeState) { s.LoadedUnits = units })
		return 0
	case slices.Equal(c.args, []string{"enable", "--now", timer}):
		if c.read().LoadedUnits[timer] == "" {
			return c.fail("Failed to enable unit: Unit file %s does not exist.", timer)
		}
		c.update(func(s *fakeState) { s.TimerEnabled = true })
		return 0
	case slices.Equal(c.args, []string{"start", service}):
		return startService(c, service)
	}
	return c.refuse()
}

// startService runs the command of the unit as systemd does: to its end, with
// no variable but PATH, and with its output in the journal.
func startService(c *fakeCall, name string) int {
	match := regexp.MustCompile(`(?m)^ExecStart=(\S+)$`).FindStringSubmatch(c.read().LoadedUnits[name])
	if match == nil {
		return c.fail("Failed to start %s: Unit %s not found.", name, name)
	}
	cmd := exec.Command(match[1]) //nolint:gosec // G204: the script install.sh put in the unit
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	output, err := cmd.CombinedOutput()
	c.update(func(s *fakeState) { s.Journal += string(output) })
	if err != nil {
		return c.fail("Job for %s failed because the control process exited with error code.", name)
	}
	return 0
}

// fakeCurl asks the container for /healthz.
func fakeCurl(c *fakeCall) int {
	options := []string{
		"--disable", "--noproxy", "*", "--silent", "--max-time", "2",
		"--output", "-", "--write-out", `\n%{http_code}`,
	}
	if len(c.args) != len(options)+1 || !c.has(options...) ||
		!regexp.MustCompile(`^http://[0-9.]+:[0-9]+/healthz$`).MatchString(c.args[len(options)]) {
		return c.refuse()
	}
	answer := ""
	c.update(func(s *fakeState) {
		running := s.current()
		if running == nil || running.Status != "running" {
			return
		}
		s.Requests++
		b := s.Behaviour[digestOf(running.Image)]
		switch {
		case s.Requests <= b.AnswersAfter:
		case b.Answer != "":
			answer = b.Answer
		case b.Healthy:
			answer = "ok\n200"
		}
	})
	if answer == "" {
		fmt.Print("\n000")
		return 7 // connection refused
	}
	fmt.Print(answer)
	return 0
}

// digestOf returns the digest in an image reference.
func digestOf(image string) string {
	_, d, _ := strings.Cut(image, "@")
	return d
}

// fakeDocker plays the docker commands the scripts use.
func fakeDocker(c *fakeCall) int {
	s := c.read()
	if s.DaemonDown {
		return c.fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?")
	}
	last := ""
	if len(c.args) > 0 {
		last = c.args[len(c.args)-1]
	}
	// is matches the arguments before the last one.
	is := func(want ...string) bool { return c.has(want...) && len(c.args) == len(want)+1 }
	switch {
	case c.has("ps") && s.ListOutput != "":
		fmt.Println(s.ListOutput)
		return 0
	case is("pull"):
		return dockerPull(c, s, last)
	case is("ps", "--all", "--quiet", "--no-trunc", "--filter"):
		if last != "name=^/?ops-copilot$" {
			return c.refuse()
		}
		if s.Container != nil {
			fmt.Println(namedID)
		}
		return 0
	case is("ps", "--all", "--quiet", "--no-trunc", "--filter", "label=com.docker.compose.project=ops-copilot", "--filter"):
		if last != "label=com.docker.compose.service=ops-copilot" {
			return c.refuse()
		}
		if s.Unnamed != nil {
			fmt.Println(unnamedID)
		}
		if s.Container != nil {
			fmt.Println(namedID)
		}
		return 0
	case is("ps", "--all", "--quiet", "--no-trunc", "--filter", "label=com.docker.compose.project=ops-copilot",
		"--filter", "label=com.docker.compose.service=ops-copilot", "--filter"):
		if last != "label=com.docker.compose.oneoff=False" {
			return c.refuse()
		}
		if s.Unnamed != nil && !s.Unnamed.OneOff {
			fmt.Println(unnamedID)
		}
		if s.Container != nil {
			fmt.Println(namedID)
		}
		return 0
	case is("inspect", "--type", "container", "-f", "{{.State.Status}} {{.Config.Image}}"):
		found := s.find(last)
		if found == nil {
			return c.fail("Error: No such container: %s", last)
		}
		fmt.Println(found.Status, found.Image)
		return 0
	case is("image", "inspect", "-f", `{{index .Config.Labels "org.opencontainers.image.revision"}}`):
		if !slices.Contains(s.Images, last) {
			return c.fail("Error: No such image: %s", last)
		}
		fmt.Println(s.Behaviour[digestOf(last)].Revision)
		return 0
	case is("image", "rm"):
		if s.RemoveFails || !slices.Contains(s.Images, last) ||
			(s.Container != nil && s.Container.Image == last) || (s.Unnamed != nil && s.Unnamed.Image == last) {
			return c.fail("Error response from daemon: cannot remove %s", last)
		}
		c.update(func(s *fakeState) {
			s.Images = slices.DeleteFunc(s.Images, func(image string) bool { return image == last })
		})
		fmt.Println("Untagged:", last)
		return 0
	case c.has("stop") && len(c.args) > 1:
		for _, ref := range c.args[1:] {
			if s.find(ref) == nil {
				return c.fail("Error response from daemon: No such container: %s", ref)
			}
			if s.StopFails {
				return c.fail("Error response from daemon: cannot stop container: %s", ref)
			}
			c.update(func(s *fakeState) { s.find(ref).Status = "exited" })
			fmt.Println(ref)
		}
		return 0
	case is("rm"):
		found := s.find(last)
		if found == nil {
			return c.fail("Error response from daemon: No such container: %s", last)
		}
		if found.runs() {
			return c.fail("Error response from daemon: cannot remove container %s: container is running", last)
		}
		c.update(func(s *fakeState) {
			if last == unnamedID {
				s.Unnamed = nil
			} else {
				s.Container = nil
			}
		})
		fmt.Println(last)
		return 0
	case is("logs", "--tail", "50"):
		found := s.find(last)
		if found == nil {
			return c.fail("Error response from daemon: No such container: %s", last)
		}
		fmt.Println("log on stdout of", found.Image)
		fmt.Fprintln(os.Stderr, "log on stderr of", found.Image)
		return 0
	case is("info", "--format"):
		if last != "{{.ServerVersion}} {{.SecurityOptions}}" {
			return c.refuse()
		}
		fmt.Println("29.1.2", s.SecurityOptions)
		return 0
	case slices.Equal(c.args, []string{"compose", "version", "--short"}):
		if s.ComposeVersion == "" {
			return c.fail("docker: unknown command: docker compose")
		}
		fmt.Println(s.ComposeVersion)
		return 0
	case slices.Equal(c.args, []string{"compose", "config", "--quiet"}):
		return composeConfig(c, s)
	case slices.Equal(c.args, []string{"compose", "up", "-d"}):
		return composeUp(c, s)
	}
	return c.refuse()
}

// dockerPull brings an image by its tag or by a digest the registry knows.
func dockerPull(c *fakeCall, s fakeState, ref string) int {
	byDigest := strings.Contains(ref, "@")
	d := digestOf(ref)
	if !byDigest {
		d = s.Tags[ref]
	}
	if _, known := s.Behaviour[d]; !known || s.PullFails == map[bool]string{false: "tag", true: "digest"}[byDigest] {
		return c.fail("Error response from daemon: manifest for %s not found", ref)
	}
	c.update(func(s *fakeState) {
		if !slices.Contains(s.Images, ref) {
			s.Images = append(s.Images, ref)
		}
	})
	if s.PullOutput != "" && !byDigest {
		fmt.Print(s.PullOutput)
		return 0
	}
	fmt.Printf("main: Pulling from ops-copilot\nDigest: %s\nStatus: Downloaded newer image for %s\n%s\n", d, ref, ref)
	return 0
}

// composeConfig checks the files of the working directory. Like Compose, it
// prints a part of a line it cannot read.
func composeConfig(c *fakeCall, s fakeState) int {
	if _, err := os.Stat("compose.yaml"); err != nil {
		return c.fail("no configuration file provided: not found")
	}
	if composeImage() == "" {
		return c.fail(`required variable OPS_COPILOT_IMAGE is missing a value: run update.sh first`)
	}
	config, err := os.ReadFile("ops-copilot.env")
	if err != nil {
		return c.fail("env file not found: %v", err)
	}
	// A byte order mark at the start of the file is dropped.
	for line := range strings.Lines(strings.TrimPrefix(string(config), "\ufeff")) {
		line = strings.TrimSpace(line)
		if key, _, _ := strings.Cut(line, "="); !strings.HasPrefix(line, "#") && strings.ContainsAny(key, " \t") {
			fmt.Println("invalid line:", line)
			return c.fail("failed to read ops-copilot.env: variable %q contains whitespaces", line)
		}
	}
	if s.ConfigFails {
		fmt.Println("compose says why on stdout")
		return c.fail("compose says why on stderr")
	}
	return 0
}

// composeImage returns the image Compose fills into compose.yaml.
func composeImage() string {
	if image := os.Getenv("OPS_COPILOT_IMAGE"); image != "" {
		return image
	}
	content, err := os.ReadFile(".env")
	if err != nil {
		return ""
	}
	image := ""
	for line := range strings.Lines(string(content)) {
		if value, ok := strings.CutPrefix(line, "OPS_COPILOT_IMAGE="); ok {
			image = strings.TrimSpace(value)
		}
	}
	return image
}

// composeUp makes the container run the image of .env. Compose makes the new
// container under a temporary name, removes the old one and renames the new
// one last; one that never got its name it later starts as it is. A container
// that runs goes on without the directories it mounts, but none can be made or
// started without them.
func composeUp(c *fakeCall, s fakeState) int {
	if code := composeConfig(c, s); code != 0 {
		return code
	}
	image := composeImage()
	if !slices.Contains(s.Images, image) {
		return c.fail("Error response from daemon: No such image: %s", image)
	}
	unnamed := s.KillInUp || (s.Unnamed != nil && s.Unnamed.Image == image)
	if old := s.current(); old != nil && old.Image == image && !slices.Contains([]string{"created", "exited"}, old.Status) {
		fmt.Fprintln(os.Stderr, " Container ops-copilot Running")
		return 0
	}
	for _, name := range []string{"data", "claude"} {
		if fi, err := os.Stat(name); err != nil || !fi.IsDir() {
			return c.fail(`Error response from daemon: invalid mount config for type "bind": bind source path does not exist: %s`, name)
		}
	}
	b := s.Behaviour[digestOf(image)]
	status := "running"
	if b.UpFails {
		status = "created"
	}
	c.update(func(s *fakeState) {
		s.Requests = 0
		s.Container, s.Unnamed = &container{Image: image, Status: status}, nil
		if unnamed {
			s.Container, s.Unnamed = nil, s.Container
		}
		if b.NoContainer {
			s.Container = nil
		}
		s.KillInUp = false
	})
	if b.UpFails || b.NoContainer {
		return c.fail("Error response from daemon: Bind for 127.0.0.1:8080 failed: port is already allocated")
	}
	fmt.Fprintln(os.Stderr, " Container ops-copilot Started")
	if b.Migrations != "" {
		runMigrations(c, b)
	}
	if s.KillInUp {
		killScript()
	}
	return 0
}

// runMigrations opens the database as the binary does at its start, again
// after each failure as Docker restarts it.
func runMigrations(c *fakeCall, b behaviour) {
	for restart := 0; ; restart++ {
		db, err := sqlite.Open(context.Background(), sqlite.Options{
			Dir: "data", Migrations: migrationSets[b.Migrations], Clock: c, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err == nil {
			err = db.Close()
		}
		if err == nil {
			return
		}
		if restart == b.Restarts {
			c.update(func(s *fakeState) { s.current().Status = "restarting" })
			return
		}
		c.update(func(s *fakeState) { s.Clock = s.Clock.Add(time.Second) })
	}
}
