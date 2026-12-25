package claudecli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// Where the CLI is in the image, and where it may write (ADR 0029 decision
// 1).
const (
	defaultProgram       = "/usr/local/bin/claude"
	defaultHome          = "/home/ops-copilot"
	defaultCredentialDir = defaultHome + "/.claude"
)

// The bounds of a child (ADR 0029 decisions 2 and 5).
const (
	// maxLine is the longest line of the CLI, its line break not counted.
	maxLine = 8 << 20
	// exitGrace is how long the CLI may take to exit after its result.
	exitGrace = 2 * time.Second
	// waitDelay is how long the pipes of a CLI that has ended are still read
	// when another process holds them open. It also runs while the reading
	// waits for a Turn: when a Turn still writes waitDelay after the CLI
	// has ended, the pipe is closed, and what is unread in it is lost. When
	// that holds the result, the run fails as one without a result.
	waitDelay = 500 * time.Millisecond
)

// The errors of a run that are not the reader's. Their texts are fixed: a
// cause that may name a path or hold a text of the CLI is not wrapped.
var (
	errNoToken = errors.New("claudecli: the run gave no token")
	errNoDir   = errors.New("claudecli: the directory of the run cannot be made")
	errNoStart = errors.New("claudecli: the CLI did not start")
	// errNoProgram is errNoStart for a CLI that cannot be executed.
	errNoProgram = errors.New("claudecli: the CLI cannot be executed")
	errLongLine  = errors.New("claudecli: a line of the CLI is too long")
)

// msgLockBroken is the log line of a broken lock, with its kind.
const msgLockBroken = "investigations: the lock of the Claude CLI is broken"

// Options configures New. All but Endpoint and Logger are for tests: a zero
// value takes the constant of ADR 0029 decision 1, or asks the system.
type Options struct {
	// Endpoint is the URL of the internal MCP endpoint.
	Endpoint string
	// Logger receives broken locks and files that could not be removed,
	// never a text of the CLI, a path, the run token or the prompt.
	Logger *slog.Logger

	// Program is the absolute path of the CLI. It is never looked up.
	Program string
	// Home is the HOME of the CLI, and CredentialDir the absolute path of
	// the one directory it may write in.
	Home, CredentialDir string
	// Euid returns the user the process runs as.
	Euid func() int
	// RootReadOnly reports whether / is mounted read-only.
	RootReadOnly func() (bool, error)
}

// Adapter plays investigations with the Claude CLI (ADR 0029). It is safe for
// concurrent use. Make one with New.
type Adapter struct {
	log                          *slog.Logger
	program, home, credentialDir string
	mcpConfig                    string
	euid                         func() int
	rootReadOnly                 func() (bool, error)

	// mu makes the start of a child, with its directory, and a sweep of the
	// credential directory exclude each other. It is held for either, never
	// while a child runs.
	mu sync.Mutex
	// children is the number of children that run.
	children int
}

// The Adapter is an investigator with a start-up check.
var (
	_ investigations.Investigator = (*Adapter)(nil)
	_ investigations.Checker      = (*Adapter)(nil)
)

// New returns an Adapter. No endpoint and no logger are errors.
func New(o Options) (*Adapter, error) {
	if o.Endpoint == "" {
		return nil, errors.New("claudecli: no endpoint")
	}
	if o.Logger == nil {
		return nil, errors.New("claudecli: no logger")
	}
	if o.Program == "" {
		o.Program = defaultProgram
	}
	if o.Home == "" {
		o.Home = defaultHome
	}
	if o.CredentialDir == "" {
		o.CredentialDir = defaultCredentialDir
	}
	if o.Euid == nil {
		o.Euid = os.Geteuid
	}
	if o.RootReadOnly == nil {
		o.RootReadOnly = func() (bool, error) { return mountReadOnly("/") }
	}
	config, err := mcpConfig(o.Endpoint)
	if err != nil {
		return nil, err
	}
	return &Adapter{
		log: o.Logger, program: o.Program, home: o.Home, credentialDir: o.CredentialDir,
		mcpConfig: config, euid: o.Euid, rootReadOnly: o.RootReadOnly,
	}, nil
}

// Investigate plays one attempt of a run with one child (ADR 0029 decisions 2
// to 5). It returns once the child has ended, its output is read and its
// directory is removed.
//
// When ctx ends the child is killed at once, and Investigate returns within 1
// second; only a Turn that still runs then, which it waits for, can make that
// longer. A result that the CLI gave before is still the outcome.
func (a *Adapter) Investigate(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
	return a.play(ctx, req, &output{
		r:        newReader(func(t investigations.TurnReport) error { return req.Turn(ctx, t) }),
		finished: make(chan struct{}),
	})
}

// play runs one child for req and gives its output to o. Every error wraps
// the cause of ctx when ctx has ended.
func (a *Adapter) play(ctx context.Context, req investigations.Request, o *output) (investigations.Outcome, error) {
	if ctx.Err() != nil {
		return investigations.Outcome{}, ended(ctx, nil)
	}
	args, err := a.arguments(req, req.Tools.Tools(ctx, req.Run))
	if err != nil {
		return investigations.Outcome{}, ended(ctx, err)
	}
	token, err := req.Run.IssueToken()
	if err != nil {
		return investigations.Outcome{}, ended(ctx, errNoToken)
	}
	cmd, dir, err := a.start(ctx, args, token, req.Prompt, o)
	if err != nil {
		return investigations.Outcome{}, ended(ctx, err)
	}
	waitErr := supervise(ctx, cmd, o.finished)
	a.finish(ctx, dir)

	// The child has ended and its output is read: o is this goroutine's now.
	if o.panicked != nil {
		panic(o.panicked)
	}
	out, err := o.r.end()
	if err == nil || o.checkOnly && o.r.inited() {
		return out, nil
	}
	if lock, ok := errors.AsType[*lockError](err); ok {
		a.log.WarnContext(ctx, msgLockBroken, slog.String("kind", lock.kind))
	}
	if o.err != nil {
		err = fmt.Errorf("%w; %w", o.err, err)
	}
	if exit, ok := errors.AsType[*exec.ExitError](waitErr); ok && exit.Exited() {
		err = fmt.Errorf("%w (exit status %d)", err, exit.ExitCode())
	}
	return out, ended(ctx, err)
}

// ended returns err, or, when ctx has ended, an error that wraps its cause
// and err.
func ended(ctx context.Context, err error) error {
	switch {
	case ctx.Err() == nil:
		return err
	case err == nil:
		return fmt.Errorf("claudecli: the run was ended: %w", context.Cause(ctx))
	default:
		return fmt.Errorf("claudecli: the run was ended: %w; %w", context.Cause(ctx), err)
	}
}

// command returns the command of one child that is to run in dir. It is its
// own process group. Standard output goes to o, line by line; what is on
// standard error is read and thrown away.
func (a *Adapter) command(args []string, token, prompt string, dir runDir, o *output) *exec.Cmd {
	cmd := &exec.Cmd{
		Path:        a.program,
		Args:        append([]string{a.program}, args...),
		Env:         a.environment(dir, token),
		Dir:         dir.work,
		Stdin:       strings.NewReader(prompt),
		Stdout:      o,
		Stderr:      io.Discard,
		WaitDelay:   waitDelay,
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true},
	}
	// Start sets Process before the goroutine that writes to o exists.
	o.kill = func() { killGroup(cmd.Process) }
	return cmd
}

// supervise waits for the end of a started child, and kills it when ctx ends
// or when it still runs exitGrace after finished was closed. It returns what
// cmd.Wait gave, after every goroutine of cmd has ended: when another process
// holds a pipe open, waitDelay after the end of the child.
//
// The goroutine that reads standard output may be waiting for Turn; the kill
// does not wait for it.
func supervise(ctx context.Context, cmd *exec.Cmd, finished <-chan struct{}) error {
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	ctxDone := ctx.Done()
	var grace <-chan time.Time
	for {
		select {
		case err := <-waited:
			// Children the CLI left behind are in its group. The CLI itself,
			// the leader, was reaped already: see killGroup.
			killGroup(cmd.Process)
			return err
		case <-ctxDone:
			killGroup(cmd.Process)
			ctxDone = nil
		case <-finished:
			finished, grace = nil, time.After(exitGrace)
		case <-grace:
			killGroup(cmd.Process)
		}
	}
}

// killGroup sends SIGKILL to the child's process group, which the child leads
// (Setpgid), then through the process handle in case that failed.
//
// The group can be signalled after its leader was reaped: by supervise, for
// what the CLI left behind, and by an output that is still being read then.
// That is exact while a process of the group is left, because the system does
// not give out a number that is still the one of a group. With none left the
// signal finds nobody, unless the system has given the number out again in
// that short time, to the leader of another group: then it reaches that one.
// The process handle never reaches another process.
func killGroup(p *os.Process) {
	_ = syscall.Kill(-p.Pid, syscall.SIGKILL)
	_ = p.Kill()
}

// output is the standard output of one child. It gives the reader each line
// as it comes. At the first error it kills the child before it takes more, so
// the CLI does nothing after the line that caused it but what it was doing
// already.
//
// Only the goroutine of os/exec that copies the output uses it, until
// cmd.Wait has returned.
type output struct {
	r *reader
	// checkOnly says that the first init is all the child is for.
	checkOnly bool
	// kill ends the child.
	kill func()
	// finished is closed when a result was read.
	finished chan struct{}

	// line is the start of a line that has not ended yet.
	line []byte
	// closed says that the rest is not read; hasResult that finished is
	// closed.
	closed, hasResult bool
	// err is a failure the reader does not know of.
	err error
	// panicked is the value of a panic in Turn. It must not end the server,
	// so it is raised again in the goroutine that called Investigate.
	panicked any
}

// Write takes the next bytes and never fails: after an error the rest is
// thrown away, so that nothing waits for a reader. A last line without a line
// break is one the CLI did not finish, and is not read.
func (o *output) Write(p []byte) (int, error) {
	n := len(p)
	defer func() {
		if v := recover(); v != nil {
			o.panicked = v
			o.stop()
		}
	}()
	for len(p) > 0 && !o.closed {
		part, rest, whole := bytes.Cut(p, []byte("\n"))
		if len(o.line)+len(part) > maxLine {
			if !o.r.done() { // else the outcome stays the one of the result
				o.err = errLongLine
			}
			o.stop()
			break
		}
		if !whole {
			o.line = append(o.line, part...)
			break
		}
		if len(o.line) > 0 {
			part = append(o.line, part...)
			o.line = part[:0]
		}
		o.read(part)
		p = rest
	}
	return n, nil
}

// read gives the reader one line.
func (o *output) read(line []byte) {
	if err := o.r.line(line); err != nil || o.checkOnly && o.r.inited() {
		o.stop()
		return
	}
	if o.r.done() && !o.hasResult {
		o.hasResult = true
		close(o.finished)
	}
}

// stop kills the child and takes no more of its output.
func (o *output) stop() {
	o.closed, o.line = true, nil
	o.kill()
}
