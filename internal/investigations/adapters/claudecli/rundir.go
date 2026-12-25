package claudecli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// msgNotRemoved is the log line of files that could not be removed, with the
// kind of the first error.
const msgNotRemoved = "investigations: files of the Claude CLI were not removed"

// keptFiles are what a sweep leaves in the credential directory, by name and
// whatever they are.
var keptFiles = map[string]bool{".credentials.json": true, ".claude.json": true}

// runDir is the directory of one child, as absolute paths.
type runDir struct {
	// name is its name in the credential directory.
	name string
	// tmp is the TMPDIR of the child, work its empty working directory, and
	// config its CLAUDE_CONFIG_DIR.
	tmp, work, config string
}

// start makes the directory of a child and starts it, while no sweep runs
// (ADR 0029 decision 4). The caller calls finish once the child has ended.
// After an error nothing is left to do.
func (a *Adapter) start(ctx context.Context, args []string, token, prompt string, o *output) (*exec.Cmd, runDir, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	dir, err := a.makeRunDir(o.checkOnly)
	if err != nil {
		a.clean(ctx, dir.name)
		return nil, runDir{}, errNoDir
	}
	cmd := a.command(args, token, prompt, dir, o)
	if err := cmd.Start(); err != nil {
		a.clean(ctx, dir.name)
		return nil, runDir{}, startError(err)
	}
	a.children++
	return cmd, dir, nil
}

// startError returns the error for a child that did not start: errNoProgram
// when the program is missing or cannot be executed, else errNoStart, which
// may pass, such as for a system that is out of processes. err names the
// program, so it is not wrapped.
func startError(err error) error {
	for _, cause := range []error{fs.ErrNotExist, fs.ErrPermission, syscall.ENOEXEC, syscall.ENOTDIR, syscall.ELOOP} {
		if errors.Is(err, cause) {
			return errNoProgram
		}
	}
	return errNoStart
}

// finish removes the directory of a child that has ended.
func (a *Adapter) finish(ctx context.Context, dir runDir) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.children--
	a.clean(ctx, dir.name)
}

// sweep removes what earlier children left, unless one runs: then the last to
// end does it.
func (a *Adapter) sweep(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.clean(ctx, "")
}

// makeRunDir makes the directory of a child, run-<16 hex>, with all it needs
// inside. With ownConfig the child's configuration directory is an empty one
// in there, not the credential directory. After an error the name is still
// that of what may have been made.
func (a *Adapter) makeRunDir(ownConfig bool) (runDir, error) {
	var id [8]byte
	_, _ = rand.Read(id[:]) // it never fails
	name := "run-" + hex.EncodeToString(id[:])
	path := filepath.Join(a.credentialDir, name)
	dir := runDir{
		name: name, tmp: filepath.Join(path, "tmp"), work: filepath.Join(path, "work"), config: a.credentialDir,
	}
	root, err := os.OpenRoot(a.credentialDir)
	if err != nil {
		return dir, err
	}
	defer func() { _ = root.Close() }()
	made := []string{name, filepath.Join(name, "tmp"), filepath.Join(name, "work")}
	if ownConfig {
		dir.config = filepath.Join(path, "config")
		made = append(made, filepath.Join(name, "config"))
	}
	for _, d := range made {
		if err := root.Mkdir(d, 0o700); err != nil {
			return dir, err
		}
	}
	return dir, nil
}

// clean removes the directory named run, if any, and, when no child runs,
// everything else in the credential directory but keptFiles (ADR 0029
// decision 4). It works through an os.Root, and a link is removed, not
// followed, so nothing outside the directory is touched. All that cannot be
// removed is one log line. The caller holds a.mu.
func (a *Adapter) clean(ctx context.Context, run string) {
	if err := a.remove(run); err != nil {
		a.log.WarnContext(ctx, msgNotRemoved, slog.String("kind", errorKind(err)))
	}
}

// remove does the work of clean and returns the first error. It goes on after
// one.
func (a *Adapter) remove(run string) error {
	root, err := os.OpenRoot(a.credentialDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var first error
	keep := func(err error) {
		if first == nil {
			first = err
		}
	}
	if run != "" {
		keep(root.RemoveAll(run))
	}
	if a.children > 0 {
		return first
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	keep(err)
	for _, e := range entries {
		if !keptFiles[e.Name()] {
			keep(root.RemoveAll(e.Name()))
		}
	}
	return first
}

// errorKind returns what the system calls the error err, without the path
// that err names, else its type.
func errorKind(err error) string {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return errno.Error()
	}
	return fmt.Sprintf("%T", err)
}
