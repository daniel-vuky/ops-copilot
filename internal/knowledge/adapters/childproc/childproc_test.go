// The Go runtime of a container-aware build keeps /sys/fs/cgroup/cpu.max
// open to update GOMAXPROCS. That descriptor is the child's own, not one it
// was given, so the helper child turns the feature off to let the fds test
// see only what the parent passes.
//
//go:debug containermaxprocs=0
package childproc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// marker is written to the child's stderr by the modes that test that
// stderr never reaches an error's text.
const marker = "SECRET-STDERR-MARKER-7f3a"

// testMax is the text limit most tests pass, so the stdout cap is 4 KiB.
const testMax = 1024

// TestHelperChild is the extraction child of these tests. The parent runs
// the test binary as "<bin> -test.run=^TestHelperChild$ -- <mode> [args]".
// Without arguments after "--" it returns at once, so it passes in a normal
// test run; otherwise it ends with os.Exit.
func TestHelperChild(_ *testing.T) {
	args := helperArgs()
	if len(args) == 0 {
		return
	}
	os.Exit(runHelper(args[0], args[1:]))
}

// helperArgs returns the arguments after "--", or nil.
func helperArgs() []string {
	for i, a := range os.Args {
		if a == "--" {
			return os.Args[i+1:]
		}
	}
	return nil
}

// writePages writes {"pages":[…]} with pages as {"title":"","text":t}.
func writePages(texts ...string) {
	type page struct {
		Title string `json:"title"`
		Text  string `json:"text"`
	}
	out := struct {
		Pages []page `json:"pages"`
	}{Pages: []page{}}
	for _, s := range texts {
		out.Pages = append(out.Pages, page{Text: s})
	}
	b, err := json.Marshal(out)
	if err != nil {
		panic(err)
	}
	_, _ = os.Stdout.Write(append(b, '\n'))
}

// runHelper runs one helper mode and returns the exit status.
func runHelper(mode string, args []string) int {
	switch mode {
	case "ok":
		_, _ = os.Stdout.WriteString(`{"pages":[{"title":"Overview","text":"first <b>&</b>"},{"title":"","text":"second"}]}` + "\n")
		return 0
	case "blank":
		_, _ = os.Stdout.WriteString(`{"pages":[{"title":"","text":""},{"title":"","text":" \n\t"},{"title":"","text":"third"}]}` + "\n")
		return 0
	case "sleep":
		time.Sleep(time.Hour)
		return 0
	case "grow":
		// Touch every page of 128 MiB so that it counts in VmRSS, keep it
		// reachable, then wait to be killed.
		const size = 128 << 20
		buf := make([]byte, size)
		for i := 0; i < size; i += 4096 {
			buf[i] = 1
		}
		time.Sleep(time.Hour)
		_ = buf[size-1]
		return 0
	case "flood":
		chunk := []byte(strings.Repeat("x", 64<<10))
		for {
			if _, err := os.Stdout.Write(chunk); err != nil {
				return 1
			}
		}
	case "badutf8":
		_, _ = os.Stdout.WriteString("{\"pages\":[{\"title\":\"\",\"text\":\"bad \xff byte\"}]}\n")
		return 0
	case "nul":
		_, _ = os.Stdout.WriteString("{\"pages\":[{\"title\":\"\",\"text\":\"a\x00b\"}]}\n")
		return 0
	case "nulescape":
		_, _ = os.Stdout.WriteString(`{"pages":[{"title":"","text":"a\u0000b"}]}` + "\n")
		return 0
	case "badjson":
		_, _ = os.Stdout.WriteString(`{"pages":[{"title":"","text":"cut`)
		return 0
	case "trailing":
		_, _ = os.Stdout.WriteString(`{"pages":[]}` + "\n" + `{"pages":[]}` + "\n")
		return 0
	case "trailingjunk":
		_, _ = os.Stdout.WriteString(`{"pages":[]} x`)
		return 0
	case "notobject":
		_, _ = os.Stdout.WriteString(`[]`)
		return 0
	case "nopages":
		_, _ = os.Stdout.WriteString(`{}`)
		return 0
	case "unknownfield":
		_, _ = os.Stdout.WriteString(`{"pages":[],"extra":1}`)
		return 0
	case "empty":
		return 0
	case "pages":
		n, err := strconv.Atoi(args[0])
		if err != nil {
			return 1
		}
		writePages(make([]string, n)...)
		return 0
	case "exacttext":
		n, err := strconv.Atoi(args[0])
		if err != nil {
			return 1
		}
		_, _ = fmt.Fprintf(os.Stdout, `{"pages":[{"title":%q,"text":%q}]}`,
			strings.Repeat("t", n/2), strings.Repeat("x", n-n/2))
		return 0
	case "atcap":
		// A valid object padded with white space to exactly n bytes.
		n, err := strconv.Atoi(args[0])
		if err != nil {
			return 1
		}
		obj := `{"pages":[{"title":"","text":"x"}]}`
		_, _ = os.Stdout.WriteString(obj + strings.Repeat(" ", n-len(obj)))
		return 0
	case "pgid":
		writePages(strconv.Itoa(syscall.Getpgrp()), strconv.Itoa(os.Getpid()))
		return 0
	case "selfterm":
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		time.Sleep(time.Hour)
		return 0
	case "bigtext":
		n, err := strconv.Atoi(args[0])
		if err != nil {
			return 1
		}
		// Half in a title, half in the text, so titles count too.
		_, _ = fmt.Fprintf(os.Stdout, `{"pages":[{"title":%q,"text":%q}]}`,
			strings.Repeat("t", n/2), strings.Repeat("x", n-n/2+1))
		return 0
	case "exit3":
		for _, line := range args {
			_, _ = fmt.Fprintln(os.Stderr, line)
		}
		return 3
	case "exit3partial":
		_, _ = os.Stderr.WriteString(knowledge.ReasonTooManyPages)
		return 3
	case "exit3noise":
		noise := strings.Repeat(marker+" noise line\n", (64<<10)/len(marker+" noise line\n")+1)
		_, _ = os.Stderr.WriteString(noise)
		reason := "unknown reason"
		if len(args) > 0 {
			reason = args[0]
		}
		_, _ = fmt.Fprintln(os.Stderr, reason)
		return 3
	case "exit7marker":
		_, _ = fmt.Fprintln(os.Stderr, marker)
		return 7
	case "selfkill":
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		time.Sleep(time.Hour)
		return 0
	case "earlyexit":
		// Refuse before reading stdin, as the real child does for a file
		// over the limit.
		_, _ = fmt.Fprintln(os.Stderr, knowledge.ReasonTextTooLarge)
		return 3
	case "stdin":
		var st syscall.Stat_t
		kind := "error"
		if err := syscall.Fstat(0, &st); err == nil {
			kind = "other"
			if st.Mode&syscall.S_IFMT == syscall.S_IFIFO {
				kind = "pipe"
			}
		}
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return 1
		}
		writePages(kind, string(data))
		return 0
	case "env":
		writePages(os.Environ()...)
		return 0
	case "cwd":
		wd, err := os.Getwd()
		if err != nil {
			return 1
		}
		writePages(wd)
		return 0
	case "fds":
		fds, err := listFDs()
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			return 1
		}
		writePages(fds...)
		return 0
	}
	_, _ = fmt.Fprintln(os.Stderr, "unknown helper mode", mode)
	return 2
}

// listFDs lists /proc/self/fd with raw system calls, so that the Go
// runtime opens no descriptor of its own, and leaves out the descriptor
// of the directory being read.
func listFDs() ([]string, error) {
	dfd, err := syscall.Open("/proc/self/fd", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = syscall.Close(dfd) }()
	var names []string
	buf := make([]byte, 8192)
	for {
		n, err := syscall.ReadDirent(dfd, buf)
		if err != nil {
			return nil, err
		}
		if n <= 0 {
			break
		}
		_, _, names = syscall.ParseDirent(buf[:n], -1, names)
	}
	self := strconv.Itoa(dfd)
	out := make([]string, 0, len(names))
	for _, name := range names {
		if name != self {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// helper returns a Command that runs the test binary as the helper child
// in mode with args.
func helper(t *testing.T, mode string, args ...string) func(knowledge.Type, int64) (string, []string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return func(knowledge.Type, int64) (string, []string) {
		return exe, append([]string{"-test.run=^TestHelperChild$", "--", mode}, args...)
	}
}

// runner returns a Runner for the helper mode with a 10 s time limit, so
// that only the tests that want a kill see one.
func runner(t *testing.T, mode string, args ...string) *Runner {
	t.Helper()
	return New(Options{Command: helper(t, mode, args...), TimeLimit: 10 * time.Second})
}

// extract runs r on input with testMax and fails the test if it takes
// longer than 20 s.
func extract(t *testing.T, r *Runner, input string) ([]knowledge.Page, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pages, err := r.Extract(ctx, knowledge.TypeMarkdown, strings.NewReader(input), testMax)
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Extract did not return within 20 s")
	}
	return pages, err
}

// pageTexts returns the text of each page.
func pageTexts(pages []knowledge.Page) []string {
	out := make([]string, 0, len(pages))
	for _, p := range pages {
		out = append(out, p.Text)
	}
	return out
}

func TestNewDefaults(t *testing.T) {
	r := New(Options{})
	if r.opts.TimeLimit != 60*time.Second {
		t.Errorf("TimeLimit = %v, want 60s", r.opts.TimeLimit)
	}
	if r.opts.MemLimitBytes != 512<<20 {
		t.Errorf("MemLimitBytes = %d, want %d", r.opts.MemLimitBytes, 512<<20)
	}
	if r.opts.Tick != time.Second {
		t.Errorf("Tick = %v, want 1s", r.opts.Tick)
	}
	if r.opts.ProcRoot != "/proc" {
		t.Errorf("ProcRoot = %q, want /proc", r.opts.ProcRoot)
	}
	if r.opts.Command == nil {
		t.Fatal("Command = nil, want the default")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	path, args := r.opts.Command(knowledge.TypePDF, 12345)
	if path != exe {
		t.Errorf("Command path = %q, want os.Executable() %q", path, exe)
	}
	if want := []string{"extract", "pdf", "12345"}; !reflect.DeepEqual(args, want) {
		t.Errorf("Command args = %q, want %q", args, want)
	}
}

func TestExtractPages(t *testing.T) {
	pages, err := extract(t, runner(t, "ok"), "")
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	want := []knowledge.Page{
		{Number: 1, Title: "Overview", Text: "first <b>&</b>"},
		{Number: 2, Title: "", Text: "second"},
	}
	if !reflect.DeepEqual(pages, want) {
		t.Errorf("pages = %+v, want %+v", pages, want)
	}
}

func TestExtractKeepsBlankPages(t *testing.T) {
	pages, err := extract(t, runner(t, "blank"), "")
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	want := []knowledge.Page{
		{Number: 1, Text: ""},
		{Number: 2, Text: " \n\t"},
		{Number: 3, Text: "third"},
	}
	if !reflect.DeepEqual(pages, want) {
		t.Errorf("pages = %+v, want %+v", pages, want)
	}
}

func TestExtractChildFailures(t *testing.T) {
	tests := []struct {
		name string
		mode string
		args []string
		max  int64 // 0 means testMax
		want error
	}{
		{"stdout past the cap", "flood", nil, 0, knowledge.ErrBadOutput},
		{"invalid UTF-8", "badutf8", nil, 0, knowledge.ErrBadOutput},
		{"raw NUL", "nul", nil, 0, knowledge.ErrBadOutput},
		{"escaped NUL", "nulescape", nil, 0, knowledge.ErrBadOutput},
		{"bad JSON", "badjson", nil, 0, knowledge.ErrBadOutput},
		{"a second object", "trailing", nil, 0, knowledge.ErrBadOutput},
		{"junk after the object", "trailingjunk", nil, 0, knowledge.ErrBadOutput},
		{"not an object", "notobject", nil, 0, knowledge.ErrBadOutput},
		{"no pages", "nopages", nil, 0, knowledge.ErrBadOutput},
		{"unknown field", "unknownfield", nil, 0, knowledge.ErrBadOutput},
		{"empty stdout", "empty", nil, 0, knowledge.ErrBadOutput},
		{"too many pages", "pages", []string{strconv.Itoa(knowledge.MaxPages + 1)}, 64 << 10, knowledge.ErrTooManyPages},
		{"stdout one byte past the cap", "atcap", []string{strconv.Itoa(4*testMax + 1)}, 0, knowledge.ErrBadOutput},
		{"text over the limit, under the cap", "bigtext", []string{strconv.Itoa(testMax)}, 0, knowledge.ErrTextTooLarge},
		{"exit 3 cannot be parsed", "exit3", []string{knowledge.ReasonUnparseable}, 0, knowledge.ErrUnparseable},
		{"exit 3 text too large", "exit3", []string{knowledge.ReasonTextTooLarge}, 0, knowledge.ErrTextTooLarge},
		{"exit 3 too many pages", "exit3", []string{knowledge.ReasonTooManyPages}, 0, knowledge.ErrTooManyPages},
		{"exit 3 reason after other lines", "exit3", []string{"warning: something", knowledge.ReasonTooManyPages}, 0, knowledge.ErrTooManyPages},
		{"exit 3 unknown reason", "exit3", []string{"something else"}, 0, knowledge.ErrUnparseable},
		{"exit 3 reason not exact", "exit3", []string{" " + knowledge.ReasonTextTooLarge}, 0, knowledge.ErrUnparseable},
		{"exit 3 incomplete line", "exit3partial", nil, 0, knowledge.ErrUnparseable},
		{"exit 3 with noise and an unknown reason", "exit3noise", nil, 0, knowledge.ErrUnparseable},
		{"exit 3 reason past 4 KiB", "exit3noise", []string{knowledge.ReasonTooManyPages}, 0, knowledge.ErrUnparseable},
		{"exit 7", "exit7marker", nil, 0, knowledge.ErrBadOutput},
		{"exit 2", "nosuchmode", nil, 0, knowledge.ErrBadOutput},
		{"SIGKILL the parent did not send", "selfkill", nil, 0, knowledge.ErrBadOutput},
		{"SIGTERM the parent did not send", "selfterm", nil, 0, knowledge.ErrBadOutput},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			limit := tt.max
			if limit == 0 {
				limit = testMax
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			pages, err := runner(t, tt.mode, tt.args...).Extract(ctx, knowledge.TypeMarkdown, strings.NewReader(""), limit)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Extract() error = %v, want %v", err, tt.want)
			}
			if pages != nil {
				t.Errorf("pages = %+v, want nil", pages)
			}
			if !knowledge.IsPermanent(err) {
				t.Errorf("IsPermanent(%v) = false, want true", err)
			}
			if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "noise") {
				t.Errorf("error %q contains the child's stderr", err)
			}
		})
	}
}

func TestExtractAcceptsOutputAtTheLimits(t *testing.T) {
	t.Run("text exactly the limit", func(t *testing.T) {
		t.Parallel()
		pages, err := extract(t, runner(t, "exacttext", strconv.Itoa(testMax)), "")
		if err != nil {
			t.Fatalf("Extract: %v", err)
		}
		if len(pages) != 1 || len(pages[0].Title)+len(pages[0].Text) != testMax {
			t.Errorf("pages = %d, want one page of %d bytes", len(pages), testMax)
		}
	})
	t.Run("exactly 5,000 pages", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		pages, err := runner(t, "pages", strconv.Itoa(knowledge.MaxPages)).Extract(ctx, knowledge.TypeMarkdown, strings.NewReader(""), 64<<10)
		if err != nil {
			t.Fatalf("Extract: %v", err)
		}
		if len(pages) != knowledge.MaxPages || pages[knowledge.MaxPages-1].Number != knowledge.MaxPages {
			t.Errorf("got %d pages, want %d numbered up to %d", len(pages), knowledge.MaxPages, knowledge.MaxPages)
		}
	})
	t.Run("stdout exactly the cap", func(t *testing.T) {
		t.Parallel()
		pages, err := extract(t, runner(t, "atcap", strconv.Itoa(4*testMax)), "")
		if err != nil {
			t.Fatalf("Extract: %v", err)
		}
		if got, want := pageTexts(pages), []string{"x"}; !reflect.DeepEqual(got, want) {
			t.Errorf("pages = %q, want %q", got, want)
		}
	})
}

func TestExtractChildHasItsOwnProcessGroup(t *testing.T) {
	pages, err := extract(t, runner(t, "pgid"), "")
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	got := pageTexts(pages)
	if len(got) != 2 {
		t.Fatalf("pages = %q, want the child's pgid and pid", got)
	}
	if got[0] != got[1] {
		t.Errorf("child pgid = %s, want its own pid %s", got[0], got[1])
	}
	if parent := strconv.Itoa(syscall.Getpgrp()); got[0] == parent {
		t.Errorf("child pgid = %s, the parent's group; want its own", got[0])
	}
}

func TestDiedOfSIGKILL(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := func(mode string) error {
		cmd := &exec.Cmd{Path: exe, Args: []string{exe, "-test.run=^TestHelperChild$", "--", mode}}
		return cmd.Run()
	}
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"not an exit", errors.New("pipe failed"), false},
		{"SIGKILL", run("selfkill"), true},
		{"SIGTERM", run("selfterm"), false},
		{"exit 7", run("exit7marker"), false},
	}
	for _, tt := range tests {
		if got := diedOfSIGKILL(tt.err); got != tt.want {
			t.Errorf("%s: diedOfSIGKILL(%v) = %v, want %v", tt.name, tt.err, got, tt.want)
		}
	}
}

func TestExtractEarlyExitDoesNotBlockOnStdin(t *testing.T) {
	// 8 MiB is far more than a pipe holds, and the child reads none of it.
	big := strings.Repeat("x", 8<<20)
	_, err := extract(t, runner(t, "earlyexit"), big)
	if !errors.Is(err, knowledge.ErrTextTooLarge) {
		t.Fatalf("Extract() error = %v, want %v", err, knowledge.ErrTextTooLarge)
	}
}

func TestExtractStdinIsAPipe(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "blob")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("file body"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pages, err := runner(t, "stdin").Extract(ctx, knowledge.TypeMarkdown, f, testMax)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if got, want := pageTexts(pages), []string{"pipe", "file body"}; !reflect.DeepEqual(got, want) {
		t.Errorf("child saw stdin as %q, want %q", got, want)
	}
}

// errReader fails after returning some bytes.
type errReader struct{ done bool }

var errRead = errors.New("disk read failed")

func (r *errReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, errRead
	}
	r.done = true
	return copy(p, "partial"), nil
}

func TestExtractInputReadErrorIsTransient(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := runner(t, "stdin").Extract(ctx, knowledge.TypeMarkdown, &errReader{}, testMax)
	if !errors.Is(err, errRead) {
		t.Fatalf("Extract() error = %v, want %v", err, errRead)
	}
	if knowledge.IsPermanent(err) {
		t.Errorf("IsPermanent(%v) = true, want false", err)
	}
}

func TestExtractEnvironmentAndDirectory(t *testing.T) {
	t.Setenv("OPS_COPILOT_TEST_SECRET", "must-not-leak")
	pages, err := extract(t, runner(t, "env"), "")
	if err != nil {
		t.Fatalf("Extract(env): %v", err)
	}
	if got, want := pageTexts(pages), []string{"GOMEMLIMIT=400MiB"}; !reflect.DeepEqual(got, want) {
		t.Errorf("child environment = %q, want exactly %q", got, want)
	}

	pages, err = extract(t, runner(t, "cwd"), "")
	if err != nil {
		t.Fatalf("Extract(cwd): %v", err)
	}
	if got, want := pageTexts(pages), []string{"/"}; !reflect.DeepEqual(got, want) {
		t.Errorf("child working directory = %q, want %q", got, want)
	}
}

func TestExtractChildGetsOnlyStandardDescriptors(t *testing.T) {
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("no /proc/self/fd on this system")
	}
	ctx := context.Background()
	dir := t.TempDir()

	db, err := sqlite.Open(ctx, sqlite.Options{Dir: filepath.Join(dir, "data")})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = db.Close() }()
	var one int
	if err := db.Reader().QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		t.Fatalf("query store: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	blob, err := os.CreateTemp(dir, "blob")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blob.Close() }()

	pages, err := extract(t, runner(t, "fds"), "")
	if err != nil {
		t.Fatalf("Extract(fds): %v", err)
	}
	if got, want := pageTexts(pages), []string{"0", "1", "2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("child descriptors = %q, want only %q", got, want)
	}
}

func TestExtractTimeLimit(t *testing.T) {
	r := New(Options{Command: helper(t, "sleep"), TimeLimit: 300 * time.Millisecond})
	start := time.Now()
	_, err := extract(t, r, "")
	if !errors.Is(err, knowledge.ErrTimeLimit) {
		t.Fatalf("Extract() error = %v, want %v", err, knowledge.ErrTimeLimit)
	}
	if !knowledge.IsPermanent(err) {
		t.Errorf("IsPermanent(%v) = false, want true", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Extract took %v, want about 300ms", d)
	}
}

func TestExtractTimeLimitWhileStdinIsBlocked(t *testing.T) {
	// The child reads none of the 8 MiB, so the stdin copy is blocked on
	// a full pipe when the time limit kills it.
	r := New(Options{Command: helper(t, "sleep"), TimeLimit: 300 * time.Millisecond})
	start := time.Now()
	_, err := extract(t, r, strings.Repeat("x", 8<<20))
	if !errors.Is(err, knowledge.ErrTimeLimit) {
		t.Fatalf("Extract() error = %v, want %v", err, knowledge.ErrTimeLimit)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Extract took %v, want about 300ms", d)
	}
}

func TestExtractMemoryLimit(t *testing.T) {
	if _, err := os.Stat("/proc/self/status"); err != nil {
		t.Skip("no /proc on this system")
	}
	const limit = 64 << 20
	t.Run("grow is killed", func(t *testing.T) {
		t.Parallel()
		r := New(Options{Command: helper(t, "grow"), TimeLimit: 15 * time.Second,
			MemLimitBytes: limit, Tick: 10 * time.Millisecond})
		_, err := extract(t, r, "")
		if !errors.Is(err, knowledge.ErrMemoryLimit) {
			t.Fatalf("Extract() error = %v, want %v", err, knowledge.ErrMemoryLimit)
		}
		if !knowledge.IsPermanent(err) {
			t.Errorf("IsPermanent(%v) = false, want true", err)
		}
	})
	t.Run("sleep under the limit is not", func(t *testing.T) {
		t.Parallel()
		r := New(Options{Command: helper(t, "sleep"), TimeLimit: 300 * time.Millisecond,
			MemLimitBytes: limit, Tick: 10 * time.Millisecond})
		_, err := extract(t, r, "")
		if !errors.Is(err, knowledge.ErrTimeLimit) {
			t.Fatalf("Extract() error = %v, want %v (the time limit, not memory)", err, knowledge.ErrTimeLimit)
		}
	})
	t.Run("no proc root disables the check", func(t *testing.T) {
		t.Parallel()
		r := New(Options{Command: helper(t, "grow"), TimeLimit: 300 * time.Millisecond,
			MemLimitBytes: limit, Tick: 10 * time.Millisecond, ProcRoot: t.TempDir()})
		_, err := extract(t, r, "")
		if !errors.Is(err, knowledge.ErrTimeLimit) {
			t.Fatalf("Extract() error = %v, want %v", err, knowledge.ErrTimeLimit)
		}
	})
}

func TestExtractContext(t *testing.T) {
	t.Run("deadline shorter than the time limit", func(t *testing.T) {
		t.Parallel()
		r := New(Options{Command: helper(t, "sleep"), TimeLimit: 10 * time.Second})
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := r.Extract(ctx, knowledge.TypeMarkdown, strings.NewReader(""), testMax)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Extract() error = %v, want %v", err, context.DeadlineExceeded)
		}
		if errors.Is(err, knowledge.ErrTimeLimit) || knowledge.IsPermanent(err) {
			t.Errorf("Extract() error = %v, want a transient context error", err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("Extract took %v, want about 200ms", d)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		t.Parallel()
		r := New(Options{Command: helper(t, "sleep"), TimeLimit: 10 * time.Second})
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(200*time.Millisecond, cancel)
		_, err := r.Extract(ctx, knowledge.TypeMarkdown, strings.NewReader(""), testMax)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Extract() error = %v, want %v", err, context.Canceled)
		}
	})
	t.Run("already done", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := runner(t, "ok").Extract(ctx, knowledge.TypeMarkdown, strings.NewReader(""), testMax)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Extract() error = %v, want %v", err, context.Canceled)
		}
	})
}

func TestExtractStartFailures(t *testing.T) {
	tests := []struct {
		name    string
		command func(knowledge.Type, int64) (string, []string)
		limit   int64
	}{
		{"relative path", func(knowledge.Type, int64) (string, []string) { return "ops-copilot", nil }, testMax},
		{"missing binary", func(knowledge.Type, int64) (string, []string) { return "/nonexistent/ops-copilot", nil }, testMax},
		{"zero limit", helper(t, "ok"), 0},
		{"limit too large for the cap", helper(t, "ok"), 1 << 62},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New(Options{Command: tt.command})
			_, err := r.Extract(context.Background(), knowledge.TypeMarkdown, strings.NewReader(""), tt.limit)
			if err == nil {
				t.Fatal("Extract() error = nil, want one")
			}
			if knowledge.IsPermanent(err) {
				t.Errorf("IsPermanent(%v) = true, want false", err)
			}
		})
	}
}

func TestParseVMRSS(t *testing.T) {
	tests := []struct {
		name   string
		status string
		want   int64
		ok     bool
	}{
		{"kB value", "Name:\tx\nVmPeak:\t  9999 kB\nVmRSS:\t   2048 kB\nThreads: 3\n", 2048 << 10, true},
		{"no VmRSS line (zombie)", "Name:\tx\nState:\tZ (zombie)\n", 0, false},
		{"bad number", "VmRSS:\tlots kB\n", 0, false},
		{"other unit", "VmRSS:\t2048 MB\n", 0, false},
		{"empty", "", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseVMRSS([]byte(tt.status))
			if got != tt.want || ok != tt.ok {
				t.Errorf("parseVMRSS() = %d, %v, want %d, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestDecodeHeadings(t *testing.T) {
	t.Run("valid headings are copied", func(t *testing.T) {
		raw := `{"pages":[{"title":"","text":"# A\nb\n## é","headings":[{"offset":0,"level":1,"title":"A"},{"offset":6,"level":2,"title":"é"}]},` +
			`{"title":"p","text":"x"},{"title":"","text":"ab","headings":[{"offset":2,"level":6,"title":"end"}]}]}`
		pages, err := decode([]byte(raw), 100)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		want := [][]knowledge.Heading{
			{{Offset: 0, Level: 1, Title: "A"}, {Offset: 6, Level: 2, Title: "é"}},
			nil,
			{{Offset: 2, Level: 6, Title: "end"}},
		}
		if len(pages) != len(want) {
			t.Fatalf("got %d pages, want %d", len(pages), len(want))
		}
		for i, p := range pages {
			if !reflect.DeepEqual(p.Headings, want[i]) {
				t.Errorf("page %d headings = %+v, want %+v", i+1, p.Headings, want[i])
			}
		}
	})
	t.Run("titles do not count in the text limit", func(t *testing.T) {
		raw := `{"pages":[{"title":"","text":"ab","headings":[{"offset":0,"level":1,"title":"a long title"}]}]}`
		if _, err := decode([]byte(raw), 2); err != nil {
			t.Fatalf("decode: %v", err)
		}
	})
	t.Run("MaxHeadings across pages pass", func(t *testing.T) {
		raw := headingsOutput(t, knowledge.MaxHeadings)
		pages, err := decode(raw, 1<<20)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if n := len(pages[0].Headings) + len(pages[1].Headings); n != knowledge.MaxHeadings {
			t.Errorf("got %d headings, want %d", n, knowledge.MaxHeadings)
		}
	})

	page := func(text, headings string) string {
		return `{"pages":[{"title":"","text":"` + text + `","headings":[` + headings + `]}]}`
	}
	tests := []struct {
		name string
		raw  string
	}{
		{"offsets not increasing", page("abc", `{"offset":1,"level":1,"title":"a"},{"offset":1,"level":1,"title":"b"}`)},
		{"offsets decreasing", page("abc", `{"offset":2,"level":1,"title":"a"},{"offset":1,"level":1,"title":"b"}`)},
		{"negative offset", page("abc", `{"offset":-1,"level":1,"title":"a"}`)},
		{"offset past the text", page("abc", `{"offset":4,"level":1,"title":"a"}`)},
		{"offset inside a character", page("é", `{"offset":1,"level":1,"title":"a"}`)},
		{"fractional offset", page("abc", `{"offset":1.5,"level":1,"title":"a"}`)},
		{"level 0", page("abc", `{"offset":0,"level":0,"title":"a"}`)},
		{"level 7", page("abc", `{"offset":0,"level":7,"title":"a"}`)},
		{"empty title", page("abc", `{"offset":0,"level":1,"title":""}`)},
		{"title of 1,001 bytes", page("abc", `{"offset":0,"level":1,"title":"`+strings.Repeat("t", knowledge.MaxHeadingTitle+1)+`"}`)},
		{"title with NUL", page("abc", `{"offset":0,"level":1,"title":"a\u0000b"}`)},
		{"unknown heading field", page("abc", `{"offset":0,"level":1,"title":"a","x":1}`)},
		{"headings not a list", `{"pages":[{"title":"","text":"abc","headings":{}}]}`},
		{"too many headings", string(headingsOutput(t, knowledge.MaxHeadings+1))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pages, err := decode([]byte(tt.raw), 1<<20)
			if !errors.Is(err, knowledge.ErrBadOutput) {
				t.Fatalf("decode() error = %v, want ErrBadOutput", err)
			}
			if pages != nil {
				t.Errorf("pages = %+v, want nil", pages)
			}
		})
	}
	t.Run("title of 1,000 bytes passes", func(t *testing.T) {
		raw := page("abc", `{"offset":0,"level":1,"title":"`+strings.Repeat("t", knowledge.MaxHeadingTitle)+`"}`)
		if _, err := decode([]byte(raw), 100); err != nil {
			t.Fatalf("decode: %v", err)
		}
	})
}

// headingsOutput returns child output of two pages holding n headings in
// all, one per byte of text.
func headingsOutput(t *testing.T, n int) []byte {
	t.Helper()
	type heading struct {
		Offset int    `json:"offset"`
		Level  int    `json:"level"`
		Title  string `json:"title"`
	}
	type page struct {
		Title    string    `json:"title"`
		Text     string    `json:"text"`
		Headings []heading `json:"headings"`
	}
	first := n / 2
	pages := []page{{Text: strings.Repeat("x", first)}, {Text: strings.Repeat("x", n-first)}}
	for i := range pages {
		for off := range len(pages[i].Text) {
			pages[i].Headings = append(pages[i].Headings, heading{Offset: off, Level: 1, Title: "h"})
		}
	}
	raw, err := json.Marshal(map[string]any{"pages": pages})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}
