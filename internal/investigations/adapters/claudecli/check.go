package claudecli

import (
	"context"
	"errors"
	"syscall"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// stRdonly is the flag of statfs for a read-only mount, ST_RDONLY on Linux
// and MNT_RDONLY on darwin. It has no type because the field has another one
// on each.
const stRdonly = 0x1

// Check is the start-up check (ADR 0029 decision 6): it sweeps the credential
// directory, refuses to run as root or on a writable root file system, starts
// the CLI as for a run, checks its init and kills it. The child gets an empty
// configuration directory, so it has no credential and asks the model nothing.
//
// Its CheckErrors are the ones no retry can help: a broken lock, the user, the
// root file system, and a CLI that cannot be executed.
func (a *Adapter) Check(ctx context.Context, req investigations.Request) error {
	a.sweep(ctx)
	if a.euid() == 0 {
		return &investigations.CheckError{Reason: investigations.CheckRunsAsRoot}
	}
	if readOnly, err := a.rootReadOnly(); err != nil || !readOnly {
		return &investigations.CheckError{Reason: investigations.CheckRootWritable}
	}
	_, err := a.play(ctx, req, &output{
		r:         newReader(func(investigations.TurnReport) error { return nil }),
		checkOnly: true,
		finished:  make(chan struct{}),
	})
	if errors.Is(err, errNoProgram) {
		return &investigations.CheckError{Reason: investigations.CheckNotStarted}
	}
	return err
}

// mountReadOnly reports whether the file system at path is mounted read-only.
// A write that fails would not show it: it looks the same for a user with no
// right to it.
func mountReadOnly(path string) (bool, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return false, err
	}
	return st.Flags&stRdonly != 0, nil
}
