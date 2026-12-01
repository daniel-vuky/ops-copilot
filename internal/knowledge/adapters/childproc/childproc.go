// Package childproc is the parent side of the extraction child of ADR 0008
// §5. Its Runner implements knowledge.Extractor: it starts
// "ops-copilot extract <type> <max text bytes>" in the working directory
// "/", with the environment GOMEMLIMIT=400MiB and only the three
// standard descriptors, pipes the file to its stdin, kills it on the time
// limit, the memory limit, an oversized stdout or the end of the caller's
// context, and accepts only the output the ADR allows.
package childproc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// Defaults of Options (ADR 0008 §5).
const (
	defaultTimeLimit = 60 * time.Second
	defaultMemLimit  = 512 << 20
	defaultTick      = time.Second
	defaultProcRoot  = "/proc"
)

// childEnv is the child's whole environment (ADR 0001 §9, 0008 §5).
const childEnv = "GOMEMLIMIT=400MiB"

// childDir is the child's working directory.
const childDir = "/"

// stdoutFactor bounds stdout to this many times the text limit.
const stdoutFactor = 4

// stderrKeep is how much of stderr is kept; the rest is drained.
const stderrKeep = 4 << 10

// exitRefused is the child's exit status for a refused file.
const exitRefused = 3

// waitDelay bounds how long Wait reads the child's pipes after it has
// exited, in case something else still holds them open.
const waitDelay = time.Second

// Options configures a Runner. Zero values take the defaults.
type Options struct {
	// Command returns the absolute path of the program to run and its
	// arguments after the program name. The default is os.Executable()
	// with "extract <typ> <maxText>"; PATH and argv[0] are never used.
	Command func(typ knowledge.Type, maxText int64) (path string, args []string)
	// TimeLimit is how long the child may run: 60 s by default.
	TimeLimit time.Duration
	// MemLimitBytes is the VmRSS above which the child is killed:
	// 512 MiB by default.
	MemLimitBytes int64
	// Tick is how often VmRSS is read: 1 s by default.
	Tick time.Duration
	// ProcRoot is where /proc is mounted: "/proc" by default. When
	// <ProcRoot>/<pid>/status cannot be read, the memory check is skipped
	// for that tick.
	ProcRoot string
}

// Runner runs the extraction child. It is safe for concurrent use.
type Runner struct {
	opts Options
}

// The Runner is the production knowledge.Extractor.
var _ knowledge.Extractor = (*Runner)(nil)

// New returns a Runner with opts, its zero fields set to the defaults.
func New(opts Options) *Runner {
	if opts.Command == nil {
		opts.Command = defaultCommand
	}
	if opts.TimeLimit <= 0 {
		opts.TimeLimit = defaultTimeLimit
	}
	if opts.MemLimitBytes <= 0 {
		opts.MemLimitBytes = defaultMemLimit
	}
	if opts.Tick <= 0 {
		opts.Tick = defaultTick
	}
	if opts.ProcRoot == "" {
		opts.ProcRoot = defaultProcRoot
	}
	return &Runner{opts: opts}
}

// defaultCommand runs this binary as "extract <typ> <maxText>". When
// os.Executable fails it returns an empty path, which Extract refuses.
func defaultCommand(typ knowledge.Type, maxText int64) (string, []string) {
	exe, err := os.Executable()
	if err != nil {
		return "", nil
	}
	return exe, []string{"extract", string(typ), strconv.FormatInt(maxText, 10)}
}

// Extract runs the child on the file read from r and returns its pages,
// each Number its 1-based position; pages without text are kept. The
// errors are:
//   - ctx's error, unwrapped, when ctx ends first; the child is killed;
//   - knowledge.ErrTimeLimit or knowledge.ErrMemoryLimit when the child is
//     killed for a limit;
//   - knowledge.ErrUnparseable, ErrTextTooLarge or ErrTooManyPages for a
//     child that exits 3, from the first complete line of the kept stderr
//     that is exactly a reason, else ErrUnparseable;
//   - knowledge.ErrTextTooLarge or ErrTooManyPages when the decoded output
//     passes a limit;
//   - knowledge.ErrBadOutput for any other exit status, a signal the
//     Runner did not send, stdout over four times maxText, output that
//     is not one strict JSON object, or headings that break ADR 0010 §1;
//   - a transient error when the child cannot start or r cannot be read.
//
// The child runs in its own process group. A limit kill is reported only
// when the child died of SIGKILL; ctx's error is reported whenever ctx
// caused a kill. The child's stderr never appears in an error.
func (r *Runner) Extract(ctx context.Context, typ knowledge.Type, in io.Reader, maxText int64) ([]knowledge.Page, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxText <= 0 || maxText > math.MaxInt64/stdoutFactor-1 {
		return nil, fmt.Errorf("childproc: text limit %d out of range", maxText)
	}
	path, args := r.opts.Command(typ, maxText)
	if !filepath.IsAbs(path) {
		return nil, errors.New("childproc: the child's path is not absolute")
	}

	stdin := &inputReader{r: in}
	stdout := newCappedBuffer(stdoutFactor * maxText)
	stderr := &headBuffer{max: stderrKeep}
	cmd := &exec.Cmd{
		Path: path,
		Args: append([]string{path}, args...),
		Env:  []string{childEnv},
		Dir:  childDir,
		// A reader that is not an *os.File makes exec create a pipe, so
		// the child never gets the file's descriptor or its path.
		Stdin:     stdin,
		Stdout:    stdout,
		Stderr:    stderr,
		WaitDelay: waitDelay,
		// Its own process group, so that a signal sent to the server's
		// group, such as SIGINT from a terminal, does not reach it.
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true},
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("childproc: start the child: %w", err)
	}

	killedFor, waitErr := r.supervise(ctx, cmd, stdout.overflow)
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(killedFor, ctxErr) {
		return nil, ctxErr
	}
	// A kill is the cause only when the child died of SIGKILL; a child
	// that exited by itself first is judged by its own exit.
	if killedFor != nil && diedOfSIGKILL(waitErr) {
		return nil, killedFor
	}
	if err := stdin.err(); err != nil {
		return nil, fmt.Errorf("childproc: read the file: %w", err)
	}
	if stdout.overflowed() {
		return nil, fmt.Errorf("childproc: stdout over %d bytes: %w", stdoutFactor*maxText, knowledge.ErrBadOutput)
	}
	if waitErr != nil {
		return nil, exitError(waitErr, stderr.bytes())
	}
	return decode(stdout.bytes(), maxText)
}

// diedOfSIGKILL reports whether waitErr is the exit of a child killed by
// SIGKILL.
func diedOfSIGKILL(waitErr error) bool {
	var ee *exec.ExitError
	if !errors.As(waitErr, &ee) {
		return false
	}
	ws, ok := ee.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && ws.Signal() == syscall.SIGKILL
}

// supervise waits for cmd to exit, killing it when ctx ends, at the time
// limit, when its VmRSS passes the memory limit or when overflow fires.
// killedFor is the reason of the first kill sent (ctx's error or a
// sentinel), nil when none was; waitErr is cmd.Wait's result.
func (r *Runner) supervise(ctx context.Context, cmd *exec.Cmd, overflow <-chan struct{}) (killedFor, waitErr error) {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timer := time.NewTimer(r.opts.TimeLimit)
	defer timer.Stop()
	ticker := time.NewTicker(r.opts.Tick)
	defer ticker.Stop()
	ctxDone := ctx.Done()

	kill := func(reason error) {
		if killedFor == nil {
			killedFor = reason
			killGroup(cmd.Process)
		}
	}
	for {
		select {
		case err := <-done:
			return killedFor, err
		case <-ctxDone:
			kill(ctx.Err())
			ctxDone = nil
		case <-timer.C:
			kill(fmt.Errorf("childproc: killed after %v: %w", r.opts.TimeLimit, knowledge.ErrTimeLimit))
		case <-ticker.C:
			if rss, ok := r.vmRSS(cmd.Process.Pid); ok && rss > r.opts.MemLimitBytes {
				kill(fmt.Errorf("childproc: killed at %d bytes of VmRSS: %w", rss, knowledge.ErrMemoryLimit))
			}
		case <-overflow:
			kill(fmt.Errorf("childproc: stdout over its cap: %w", knowledge.ErrBadOutput))
			overflow = nil
		}
	}
}

// killGroup sends SIGKILL to the child's process group, which the child
// leads (Setpgid), then through the process handle. The handle is the
// fallback when the group kill fails, and it never reaches another
// process; ErrProcessDone only means the child has already exited.
func killGroup(p *os.Process) {
	_ = syscall.Kill(-p.Pid, syscall.SIGKILL)
	_ = p.Kill()
}

// vmRSS returns the VmRSS of pid in bytes, from <ProcRoot>/<pid>/status.
func (r *Runner) vmRSS(pid int) (int64, bool) {
	data, err := os.ReadFile(filepath.Join(r.opts.ProcRoot, strconv.Itoa(pid), "status"))
	if err != nil {
		return 0, false
	}
	return parseVMRSS(data)
}

// parseVMRSS returns the value of the "VmRSS: <n> kB" line of a
// /proc/<pid>/status file in bytes, and false when there is none or it
// cannot be read.
func parseVMRSS(status []byte) (int64, bool) {
	for line := range bytes.Lines(status) {
		rest, ok := bytes.CutPrefix(line, []byte("VmRSS:"))
		if !ok {
			continue
		}
		fields := bytes.Fields(rest)
		if len(fields) != 2 || string(fields[1]) != "kB" {
			return 0, false
		}
		kb, err := strconv.ParseInt(string(fields[0]), 10, 64)
		if err != nil || kb < 0 || kb > math.MaxInt64>>10 {
			return 0, false
		}
		return kb << 10, true
	}
	return 0, false
}

// exitError maps a failed Wait of a child the Runner did not kill. stderr
// is read only for exit status 3, and only to find a reason.
func exitError(waitErr error, stderr []byte) error {
	var ee *exec.ExitError
	if !errors.As(waitErr, &ee) {
		// The child exited 0, but copying its pipes failed or they stayed
		// open past waitDelay.
		return fmt.Errorf("childproc: wait for the child: %w", knowledge.ErrBadOutput)
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return fmt.Errorf("childproc: child killed by signal %d: %w", int(ws.Signal()), knowledge.ErrBadOutput)
	}
	if code := ee.ExitCode(); code != exitRefused {
		return fmt.Errorf("childproc: child exited %d: %w", code, knowledge.ErrBadOutput)
	}
	return fmt.Errorf("childproc: child refused the file: %w", refusal(stderr))
}

// reasons maps each exit-3 reason line to its sentinel.
var reasons = map[string]error{
	knowledge.ReasonUnparseable:  knowledge.ErrUnparseable,
	knowledge.ReasonTextTooLarge: knowledge.ErrTextTooLarge,
	knowledge.ReasonTooManyPages: knowledge.ErrTooManyPages,
}

// refusal returns the sentinel of the first complete line of stderr that is
// exactly a reason, and knowledge.ErrUnparseable when none is.
func refusal(stderr []byte) error {
	for line := range bytes.Lines(stderr) {
		text, complete := bytes.CutSuffix(line, []byte("\n"))
		if !complete {
			break
		}
		if err, ok := reasons[string(text)]; ok {
			return err
		}
	}
	return knowledge.ErrUnparseable
}

// childPage is one page of the child's output.
type childPage struct {
	Title    string         `json:"title"`
	Text     string         `json:"text"`
	Headings []childHeading `json:"headings"`
}

// childHeading is one heading of a page of the child's output (ADR 0010
// §1).
type childHeading struct {
	Offset int    `json:"offset"`
	Level  int    `json:"level"`
	Title  string `json:"title"`
}

// childOutput is the one JSON object the child writes on success.
type childOutput struct {
	Pages *[]childPage `json:"pages"`
}

// decode checks raw stdout of a child that exited 0 and returns its pages.
// raw must be valid UTF-8 without NUL, hold exactly one JSON object with
// only a "pages" array, and stay within knowledge.MaxPages and maxText once
// decoded. Each page's headings must pass checkHeadings, with at most
// knowledge.MaxHeadings in all; heading titles do not count in maxText
// (ADR 0010 §1).
func decode(raw []byte, maxText int64) ([]knowledge.Page, error) {
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("childproc: output is not valid UTF-8: %w", knowledge.ErrBadOutput)
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return nil, fmt.Errorf("childproc: output holds NUL: %w", knowledge.ErrBadOutput)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var out childOutput
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("childproc: output is not a pages object: %w", knowledge.ErrBadOutput)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("childproc: output goes on after the object: %w", knowledge.ErrBadOutput)
	}
	if out.Pages == nil {
		return nil, fmt.Errorf("childproc: output has no pages: %w", knowledge.ErrBadOutput)
	}
	in := *out.Pages
	if len(in) > knowledge.MaxPages {
		return nil, fmt.Errorf("childproc: %d pages: %w", len(in), knowledge.ErrTooManyPages)
	}
	pages := make([]knowledge.Page, 0, len(in))
	var size int64
	var headings int
	for i, p := range in {
		// JSON can carry a NUL escaped.
		if strings.Contains(p.Title, "\x00") || strings.Contains(p.Text, "\x00") {
			return nil, fmt.Errorf("childproc: page %d holds NUL: %w", i+1, knowledge.ErrBadOutput)
		}
		size += int64(len(p.Title)) + int64(len(p.Text))
		if size > maxText {
			return nil, fmt.Errorf("childproc: text over %d bytes: %w", maxText, knowledge.ErrTextTooLarge)
		}
		headings += len(p.Headings)
		if headings > knowledge.MaxHeadings {
			return nil, fmt.Errorf("childproc: over %d headings: %w", knowledge.MaxHeadings, knowledge.ErrBadOutput)
		}
		hs, err := checkHeadings(p.Text, p.Headings)
		if err != nil {
			return nil, fmt.Errorf("childproc: page %d: %w", i+1, err)
		}
		pages = append(pages, knowledge.Page{Number: i + 1, Title: p.Title, Text: p.Text, Headings: hs})
	}
	return pages, nil
}

// checkHeadings checks the headings of a page whose text is text and
// returns them, nil when there are none (ADR 0010 §1): offsets strictly
// increase and each is between 0 and len(text), on a UTF-8 boundary; each
// level is 1 to 6; each title is non-empty, at most
// knowledge.MaxHeadingTitle bytes, valid UTF-8 and without NUL. Any other
// heading is knowledge.ErrBadOutput. text is valid UTF-8, as every string
// decoded from JSON is.
func checkHeadings(text string, in []childHeading) ([]knowledge.Heading, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]knowledge.Heading, 0, len(in))
	prev := -1
	for i, h := range in {
		switch {
		case h.Offset <= prev, h.Offset > len(text),
			h.Offset < len(text) && !utf8.RuneStart(text[h.Offset]):
			return nil, fmt.Errorf("heading %d: bad offset: %w", i+1, knowledge.ErrBadOutput)
		case h.Level < 1 || h.Level > knowledge.MaxHeadingLevel:
			return nil, fmt.Errorf("heading %d: level %d: %w", i+1, h.Level, knowledge.ErrBadOutput)
		case h.Title == "", len(h.Title) > knowledge.MaxHeadingTitle,
			!utf8.ValidString(h.Title), strings.Contains(h.Title, "\x00"):
			return nil, fmt.Errorf("heading %d: bad title: %w", i+1, knowledge.ErrBadOutput)
		}
		prev = h.Offset
		out = append(out, knowledge.Heading{Offset: h.Offset, Level: h.Level, Title: h.Title})
	}
	return out, nil
}

// inputReader hides the caller's reader from exec, so that exec always
// creates a pipe for stdin, and records the reader's first error. EOF is
// not an error.
type inputReader struct {
	r io.Reader

	mu      sync.Mutex
	readErr error
}

// Read reads from the caller's reader.
func (s *inputReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		s.mu.Lock()
		if s.readErr == nil {
			s.readErr = err
		}
		s.mu.Unlock()
	}
	return n, err
}

// err returns the first read error of the caller's reader.
func (s *inputReader) err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readErr
}

// cappedBuffer keeps stdout up to max bytes. Past max it keeps nothing
// more, drains the rest and signals overflow once, so that the child is
// killed rather than blocked.
type cappedBuffer struct {
	max      int64
	overflow chan struct{}

	mu   sync.Mutex
	buf  bytes.Buffer
	over bool
}

// newCappedBuffer returns a cappedBuffer that keeps at most limit bytes.
func newCappedBuffer(limit int64) *cappedBuffer {
	return &cappedBuffer{max: limit, overflow: make(chan struct{}, 1)}
}

// Write keeps p while the total stays within max, and never fails.
func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.over {
		return len(p), nil
	}
	if int64(b.buf.Len())+int64(len(p)) > b.max {
		b.over = true
		b.buf = bytes.Buffer{}
		b.overflow <- struct{}{}
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}

// overflowed reports whether stdout passed max.
func (b *cappedBuffer) overflowed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.over
}

// bytes returns what was kept.
func (b *cappedBuffer) bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Bytes()
}

// headBuffer keeps the first max bytes written to it and drains the rest
// without error.
type headBuffer struct {
	max int

	mu  sync.Mutex
	buf []byte
}

// Write keeps what fits in max and never fails.
func (h *headBuffer) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if room := h.max - len(h.buf); room > 0 {
		h.buf = append(h.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// bytes returns what was kept.
func (h *headBuffer) bytes() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.buf
}
