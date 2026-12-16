package stacks_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// logLines returns the captured log as one map per line.
func (e *env) logLines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(e.logbuf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

// wantLog fails t unless the captured log is exactly one info line with
// the given attributes (reason only when want sets it).
func (e *env) wantLog(t *testing.T, want map[string]any) {
	t.Helper()
	lines := e.logLines(t)
	if len(lines) != 1 {
		t.Fatalf("log has %d lines, want 1: %s", len(lines), e.logbuf.String())
	}
	got := lines[0]
	if got["level"] != "INFO" {
		t.Errorf("level = %v, want INFO", got["level"])
	}
	for k, w := range want {
		if g := got[k]; g != w {
			t.Errorf("log %s = %#v, want %#v", k, g, w)
		}
	}
	if _, ok := want["reason"]; !ok {
		if r, ok := got["reason"]; ok {
			t.Errorf("log has reason %v, want none", r)
		}
	}
}

// wantNoSecrets fails t if the captured log holds any of words.
func (e *env) wantNoSecrets(t *testing.T, words ...string) {
	t.Helper()
	log := e.logbuf.String()
	for _, w := range words {
		if strings.Contains(log, w) {
			t.Errorf("log holds %q: %s", w, log)
		}
	}
}

var uploaded = []stacks.Package{
	{Ecosystem: stacks.Npm, Name: "secret-name-one", Version: "9.8.7"},
	{Ecosystem: stacks.Npm, Name: "secret-name-two", Version: "6.5.4", Guessed: true},
}

func TestUploadStoresTheParsedFile(t *testing.T) {
	t.Parallel()

	var gotName stacks.FileName
	var gotBody string
	e := newEnv(parserFunc(func(name stacks.FileName, r io.Reader) ([]stacks.Package, error) {
		gotName = name
		b, err := io.ReadAll(r)
		gotBody = string(b)
		return slices.Clone(uploaded), err
	}), nil)

	st, err := e.svc.Upload(t.Context(), 2, stacks.PackageLock, strings.NewReader("lockfile body"))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if gotName != stacks.PackageLock || gotBody != "lockfile body" {
		t.Errorf("parser got %q, %q", gotName, gotBody)
	}
	if len(st.Files) != 1 || st.Files[0].Name != stacks.PackageLock || st.Files[0].PackageCount != 2 ||
		!st.Files[0].Guessed || !st.Files[0].UploadedAt.Equal(testNow) {
		t.Errorf("Stack.Files = %+v", st.Files)
	}
	if st.PackageCount != 2 {
		t.Errorf("PackageCount = %d, want 2", st.PackageCount)
	}
	if pkgs, _ := e.repo.filePackages(2, stacks.PackageLock); !slices.Equal(pkgs, uploaded) {
		t.Errorf("stored packages = %v, want %v", pkgs, uploaded)
	}
	e.wantLog(t, map[string]any{
		"project_id": 2.0, "file": "package-lock.json", "package_count": 2.0, "outcome": "ok",
	})
	e.wantNoSecrets(t, "secret-name-one", "secret-name-two", "9.8.7", "6.5.4", "lockfile body")
}

func TestUploadParseErrorWritesNothing(t *testing.T) {
	t.Parallel()

	fail := false
	e := newEnv(parserFunc(func(_ stacks.FileName, r io.Reader) ([]stacks.Package, error) {
		if fail {
			return nil, &stacks.ParseError{Reason: stacks.ReasonBadEntry, Line: 12}
		}
		_, err := io.ReadAll(r)
		return slices.Clone(uploaded), err
	}), nil)
	if _, err := e.svc.Upload(t.Context(), 2, stacks.YarnLock, strings.NewReader("x")); err != nil {
		t.Fatalf("first Upload: %v", err)
	}
	writes := e.tx.count()
	e.logbuf.buf.Reset()

	fail = true
	_, err := e.svc.Upload(t.Context(), 2, stacks.YarnLock, strings.NewReader("secret-body"))
	wantParseError(t, err, stacks.ReasonBadEntry, 12)
	if n := e.tx.count(); n != writes {
		t.Errorf("Writes = %d, want %d (none for a refused file)", n, writes)
	}
	if pkgs, ok := e.repo.filePackages(2, stacks.YarnLock); !ok || !slices.Equal(pkgs, uploaded) {
		t.Errorf("previous file = %v, %v; want kept", pkgs, ok)
	}
	e.wantLog(t, map[string]any{
		"project_id": 2.0, "file": "yarn.lock", "package_count": 0.0, "outcome": "refused",
		"reason": stacks.ReasonBadEntry, "line": 12.0,
	})
	e.wantNoSecrets(t, "secret-body")
}

func TestUploadBoundsTheFile(t *testing.T) {
	t.Parallel()

	e := newEnv(readAllParser(uploaded), func(d *stacks.ServiceDeps) { d.MaxFileBytes = 16 })
	if got := e.svc.MaxFileBytes(); got != 16 {
		t.Errorf("MaxFileBytes() = %d, want 16", got)
	}
	if got := e.svc.MaxBodyBytes(); got != 16+stacks.BodySlack {
		t.Errorf("MaxBodyBytes() = %d, want %d", got, 16+stacks.BodySlack)
	}

	if _, err := e.svc.Upload(t.Context(), 2, stacks.PackageLock, strings.NewReader(strings.Repeat("a", 16))); err != nil {
		t.Fatalf("Upload of exactly the limit: %v", err)
	}
	writes := e.tx.count()
	e.logbuf.buf.Reset()
	_, err := e.svc.Upload(t.Context(), 2, stacks.PackageLock, strings.NewReader(strings.Repeat("a", 17)))
	if !errors.Is(err, stacks.ErrTooLarge) {
		t.Fatalf("Upload over the limit: err = %v, want ErrTooLarge", err)
	}
	if n := e.tx.count(); n != writes {
		t.Errorf("Writes = %d, want %d", n, writes)
	}
	e.wantLog(t, map[string]any{"project_id": 2.0, "file": "package-lock.json", "outcome": "too_large"})
}

func TestUploadDefaultLimit(t *testing.T) {
	t.Parallel()

	e := newEnv(readAllParser(nil), func(d *stacks.ServiceDeps) { d.MaxFileBytes = 0 })
	if got, want := e.svc.MaxFileBytes(), int64(10<<20); got != want {
		t.Errorf("MaxFileBytes() = %d, want %d", got, want)
	}
}

// errBroken is a read failure of an upload body.
var errBroken = errors.New("body broke")

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errBroken }

func TestUploadReadErrorPassesThrough(t *testing.T) {
	t.Parallel()

	e := newEnv(readAllParser(uploaded), nil)
	_, err := e.svc.Upload(t.Context(), 2, stacks.GoMod, brokenReader{})
	if !errors.Is(err, errBroken) {
		t.Fatalf("err = %v, want errBroken", err)
	}
	var pe *stacks.ParseError
	if errors.As(err, &pe) || errors.Is(err, stacks.ErrTooLarge) {
		t.Errorf("err = %v, want neither a ParseError nor ErrTooLarge", err)
	}
	// The text is fixed: a read error may carry text from the parser.
	if got, want := err.Error(), "stacks: upload: read the file"; got != want {
		t.Errorf("err.Error() = %q, want %q", got, want)
	}
	if n := e.tx.count(); n != 0 {
		t.Errorf("Writes = %d, want 0", n)
	}
	e.wantLog(t, map[string]any{"project_id": 2.0, "file": "go.mod", "outcome": "unreadable"})
}

func TestUploadUnknownReasonBecomesInternal(t *testing.T) {
	t.Parallel()

	e := newEnv(parserFunc(func(stacks.FileName, io.Reader) ([]stacks.Package, error) {
		return nil, &stacks.ParseError{Reason: "unexpected secret-content here", Line: 7}
	}), nil)
	_, err := e.svc.Upload(t.Context(), 2, stacks.PackageJSON, strings.NewReader("{}"))
	wantParseError(t, err, stacks.ReasonInternal, 0)
	e.wantLog(t, map[string]any{
		"project_id": 2.0, "file": "package.json", "outcome": "refused", "reason": stacks.ReasonInternal,
	})
	if l := e.logLines(t)[0]; l["line"] != nil {
		t.Errorf("log line = %v, want no line", l["line"])
	}
	e.wantNoSecrets(t, "secret-content")

	// Every known reason passes through with its line.
	for _, reason := range []string{
		stacks.ReasonInvalidJSON, stacks.ReasonTooDeep, stacks.ReasonLineTooLong, stacks.ReasonTooMany,
		stacks.ReasonBadEntry, stacks.ReasonNotUTF8, stacks.ReasonUnsupportedVersion,
		stacks.ReasonUnknownFormat, stacks.ReasonYAMLFeature, stacks.ReasonInternal,
	} {
		e := newEnv(parserFunc(func(stacks.FileName, io.Reader) ([]stacks.Package, error) {
			return nil, &stacks.ParseError{Reason: reason, Line: 3}
		}), nil)
		_, err := e.svc.Upload(t.Context(), 2, stacks.PackageJSON, strings.NewReader("{}"))
		wantParseErrorLabel(t, reason, err, reason, 3)
	}
}

func TestUploadUnknownFileName(t *testing.T) {
	t.Parallel()

	called := false
	e := newEnv(parserFunc(func(stacks.FileName, io.Reader) ([]stacks.Package, error) {
		called = true
		return nil, nil
	}), nil)
	_, err := e.svc.Upload(t.Context(), 2, stacks.FileName("secret-client-name.json"), strings.NewReader(""))
	if err == nil {
		t.Fatal("Upload of a name that is not accepted succeeded")
	}
	if strings.Contains(err.Error(), "secret-client-name") {
		t.Errorf("error quotes the name: %v", err)
	}
	if called {
		t.Error("parser called for a name that is not accepted")
	}
	if n := e.tx.count(); n != 0 {
		t.Errorf("Writes = %d, want 0", n)
	}
	e.wantLog(t, map[string]any{"project_id": 2.0, "file": "unknown", "package_count": 0.0})
	e.wantNoSecrets(t, "secret-client-name")
}

func TestUploadProjectChecks(t *testing.T) {
	t.Parallel()

	called := false
	e := newEnv(parserFunc(func(stacks.FileName, io.Reader) ([]stacks.Package, error) {
		called = true
		return nil, nil
	}), nil)
	if _, err := e.svc.Upload(t.Context(), 9, stacks.GoMod, strings.NewReader("")); !errors.Is(err, stacks.ErrNotFound) {
		t.Errorf("unknown project: err = %v, want ErrNotFound", err)
	}
	if _, err := e.svc.Upload(t.Context(), 1, stacks.GoMod, strings.NewReader("")); !errors.Is(err, stacks.ErrUnassigned) {
		t.Errorf("Unassigned: err = %v, want ErrUnassigned", err)
	}
	if called {
		t.Error("parser called for a project that cannot take a stack")
	}
	if n := e.tx.count(); n != 0 {
		t.Errorf("Writes = %d, want 0", n)
	}
}

func TestUploadRefusesAnInvalidParserResult(t *testing.T) {
	t.Parallel()

	// A parser that breaks its contract is not stored.
	e := newEnv(readAllParser([]stacks.Package{{Ecosystem: stacks.PyPI, Name: "x", Version: "1"}}), nil)
	_, err := e.svc.Upload(t.Context(), 2, stacks.GoMod, strings.NewReader(""))
	if err == nil {
		t.Fatal("Upload of a result in another ecosystem succeeded")
	}
	if strings.Contains(err.Error(), "\"x\"") {
		t.Errorf("error quotes a package: %v", err)
	}
	if n := e.tx.count(); n != 0 {
		t.Errorf("Writes = %d, want 0", n)
	}
}

// blockingParser returns a parser that signals started, then waits for
// release before reading its body.
func blockingParser(started chan<- struct{}, release <-chan struct{}) parserFunc {
	return func(_ stacks.FileName, r io.Reader) ([]stacks.Package, error) {
		started <- struct{}{}
		<-release
		if _, err := io.ReadAll(r); err != nil {
			return nil, err
		}
		return []stacks.Package{{Ecosystem: stacks.Go, Name: "example.com/m", Version: "1.0.0"}}, nil
	}
}

func TestUploadBusyWhileTwoParse(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	release := make(chan struct{})
	e := newEnv(blockingParser(started, release), func(d *stacks.ServiceDeps) {
		d.SlotWait = 50 * time.Millisecond
	})

	errs := make(chan error, 2)
	for _, id := range []int64{2, 3} {
		go func() {
			_, err := e.svc.Upload(context.Background(), id, stacks.GoMod, strings.NewReader("m"))
			errs <- err
		}()
	}
	<-started
	<-started

	begin := time.Now()
	_, err := e.svc.Upload(t.Context(), 2, stacks.GoMod, strings.NewReader("m"))
	if !errors.Is(err, stacks.ErrBusy) {
		t.Fatalf("third Upload: err = %v, want ErrBusy", err)
	}
	if waited := time.Since(begin); waited < 50*time.Millisecond {
		t.Errorf("third Upload answered after %v, want at least the slot wait", waited)
	}

	close(release)
	for range 2 {
		if err := <-errs; err != nil {
			t.Errorf("held Upload: %v", err)
		}
	}
	// The slots are free again.
	go func() { <-started }()
	if _, err := e.svc.Upload(t.Context(), 2, stacks.GoMod, strings.NewReader("m")); err != nil {
		t.Errorf("Upload after release: %v", err)
	}
	busy := 0
	for _, l := range e.logLines(t) {
		if l["outcome"] == "busy" {
			busy++
			if l["file"] != "go.mod" || l["project_id"] != 2.0 {
				t.Errorf("busy line = %v", l)
			}
		}
	}
	if busy != 1 {
		t.Errorf("%d busy lines, want 1", busy)
	}
}

func TestUploadHoldsTheSlotThroughTheWrite(t *testing.T) {
	t.Parallel()

	e := newEnv(readAllParser(uploaded), func(d *stacks.ServiceDeps) {
		d.SlotWait = 50 * time.Millisecond
	})
	// Room for a third Write, so a slot released before the Write makes
	// the third Upload block in its Write instead of hanging the test.
	e.tx.entered = make(chan struct{}, 3)
	e.tx.block = make(chan struct{})
	block := e.tx.block

	errs := make(chan error, 3)
	for _, id := range []int64{2, 3} {
		go func() {
			_, err := e.svc.Upload(context.Background(), id, stacks.PnpmLock, strings.NewReader("x"))
			errs <- err
		}()
	}
	<-e.tx.entered
	<-e.tx.entered

	third := make(chan error, 1)
	go func() {
		_, err := e.svc.Upload(context.Background(), 2, stacks.PnpmLock, strings.NewReader("x"))
		third <- err
	}()
	select {
	case err := <-third:
		if !errors.Is(err, stacks.ErrBusy) {
			t.Errorf("Upload while two Writes run: err = %v, want ErrBusy", err)
		}
	case <-time.After(5 * time.Second):
		close(block)
		t.Fatal("Upload while two Writes run did not answer busy: the slot was released before the Write")
	}
	close(block)
	for range 2 {
		if err := <-errs; err != nil {
			t.Errorf("held Upload: %v", err)
		}
	}
}

func TestUploadReleasesTheSlotAfterAFailure(t *testing.T) {
	t.Parallel()

	fail := true
	e := newEnv(parserFunc(func(stacks.FileName, io.Reader) ([]stacks.Package, error) {
		if fail {
			return nil, &stacks.ParseError{Reason: stacks.ReasonInvalidJSON}
		}
		return slices.Clone(uploaded), nil
	}), func(d *stacks.ServiceDeps) { d.SlotWait = 50 * time.Millisecond })

	// More failures than slots: a leaked slot would make the last
	// Upload busy.
	for i := range stacks.ParseSlots + 1 {
		_, err := e.svc.Upload(t.Context(), 2, stacks.PackageJSON, strings.NewReader("{"))
		wantParseErrorLabel(t, "parse failure "+strconv.Itoa(i), err, stacks.ReasonInvalidJSON, 0)
	}
	fail = false
	errWrite := errors.New("disk full")
	e.repo.failReplace = errWrite
	for i := range stacks.ParseSlots + 1 {
		if _, err := e.svc.Upload(t.Context(), 2, stacks.PackageJSON, strings.NewReader("{}")); !errors.Is(err, errWrite) {
			t.Fatalf("Write failure %d: err = %v, want errWrite", i, err)
		}
	}
	e.repo.failReplace = nil
	if _, err := e.svc.Upload(t.Context(), 2, stacks.PackageJSON, strings.NewReader("{}")); err != nil {
		t.Fatalf("Upload after failures: %v", err)
	}
	var outcomes []any
	for _, l := range e.logLines(t) {
		outcomes = append(outcomes, l["outcome"])
	}
	want := []any{"refused", "refused", "refused", "error", "error", "error", "ok"}
	if !slices.Equal(outcomes, want) {
		t.Errorf("outcomes = %v, want %v", outcomes, want)
	}
}

// panicParser panics; the service still releases its slot.
func TestUploadReleasesTheSlotAfterAPanic(t *testing.T) {
	t.Parallel()

	e := newEnv(parserFunc(func(stacks.FileName, io.Reader) ([]stacks.Package, error) {
		panic("parser bug")
	}), func(d *stacks.ServiceDeps) { d.SlotWait = 50 * time.Millisecond })
	for range stacks.ParseSlots + 1 {
		func() {
			defer func() { _ = recover() }()
			_, err := e.svc.Upload(t.Context(), 2, stacks.GoMod, strings.NewReader(""))
			if errors.Is(err, stacks.ErrBusy) {
				t.Errorf("Upload busy after a panic: the slot leaked")
			}
		}()
	}
}

func TestUploadCancelledWhileWaiting(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	release := make(chan struct{})
	e := newEnv(blockingParser(started, release), func(d *stacks.ServiceDeps) {
		d.SlotWait = time.Minute
	})
	done := make(chan struct{}, 2)
	for range stacks.ParseSlots {
		go func() {
			_, _ = e.svc.Upload(context.Background(), 2, stacks.GoMod, strings.NewReader(""))
			done <- struct{}{}
		}()
		<-started
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := e.svc.Upload(ctx, 2, stacks.GoMod, strings.NewReader("")); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	close(release)
	<-done
	<-done
}

func TestStack(t *testing.T) {
	t.Parallel()

	e := newEnv(readAllParser(uploaded), nil)
	st, err := e.svc.Stack(t.Context(), 1)
	if err != nil {
		t.Fatalf("Stack(1): %v", err)
	}
	if st.PackageCount != 0 || st.Files == nil || len(st.Files) != 0 || st.Packages == nil || len(st.Packages) != 0 {
		t.Errorf("Stack(1) = %#v, want empty with non-nil lists", st)
	}
	if e.repo.reads != 0 {
		t.Errorf("Stack(1) read the repository %d times, want 0", e.repo.reads)
	}
	if _, err := e.svc.Stack(t.Context(), 9); !errors.Is(err, stacks.ErrNotFound) {
		t.Errorf("Stack(9): err = %v, want ErrNotFound", err)
	}
	if _, err := e.svc.Upload(t.Context(), 3, stacks.ComposerLock, strings.NewReader("")); err == nil {
		t.Fatal("Upload of npm packages as composer.lock succeeded")
	}
	st, err = e.svc.Stack(t.Context(), 3)
	if err != nil || len(st.Files) != 0 {
		t.Errorf("Stack(3) = %+v, %v", st, err)
	}
}

func TestCheckWritable(t *testing.T) {
	t.Parallel()

	e := newEnv(nil, nil)
	if err := e.svc.CheckWritable(t.Context(), 2); err != nil {
		t.Errorf("CheckWritable(2): %v", err)
	}
	if err := e.svc.CheckWritable(t.Context(), 1); !errors.Is(err, stacks.ErrUnassigned) {
		t.Errorf("CheckWritable(1): err = %v, want ErrUnassigned", err)
	}
	if err := e.svc.CheckWritable(t.Context(), 9); !errors.Is(err, stacks.ErrNotFound) {
		t.Errorf("CheckWritable(9): err = %v, want ErrNotFound", err)
	}

	errLookup := errors.New("db down")
	e = newEnv(nil, func(d *stacks.ServiceDeps) {
		d.Projects = func(context.Context, int64) (bool, error) { return false, errLookup }
	})
	if err := e.svc.CheckWritable(t.Context(), 2); !errors.Is(err, errLookup) {
		t.Errorf("CheckWritable with a failing lookup: err = %v, want errLookup", err)
	}
}

func TestRemoveFile(t *testing.T) {
	t.Parallel()

	e := newEnv(readAllParser(uploaded), nil)
	st, err := e.svc.Upload(t.Context(), 2, stacks.PackageJSON, strings.NewReader(""))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	id := st.Files[0].ID
	e.logbuf.buf.Reset()

	if _, err := e.svc.RemoveFile(t.Context(), 3, id); !errors.Is(err, stacks.ErrNotFound) {
		t.Errorf("RemoveFile of another project's file: err = %v, want ErrNotFound", err)
	}
	if _, err := e.svc.RemoveFile(t.Context(), 1, id); !errors.Is(err, stacks.ErrUnassigned) {
		t.Errorf("RemoveFile on Unassigned: err = %v, want ErrUnassigned", err)
	}
	if _, err := e.svc.RemoveFile(t.Context(), 9, id); !errors.Is(err, stacks.ErrNotFound) {
		t.Errorf("RemoveFile on an unknown project: err = %v, want ErrNotFound", err)
	}
	e.logbuf.buf.Reset()

	st, err = e.svc.RemoveFile(t.Context(), 2, id)
	if err != nil {
		t.Fatalf("RemoveFile: %v", err)
	}
	if len(st.Files) != 0 || st.PackageCount != 0 {
		t.Errorf("Stack after RemoveFile = %+v", st)
	}
	e.wantLog(t, map[string]any{
		"project_id": 2.0, "file": "package.json", "package_count": 2.0, "outcome": "ok",
	})
	if _, err := e.svc.RemoveFile(t.Context(), 2, id); !errors.Is(err, stacks.ErrNotFound) {
		t.Errorf("second RemoveFile: err = %v, want ErrNotFound", err)
	}
}

func TestAddPackage(t *testing.T) {
	t.Parallel()

	e := newEnv(nil, nil)
	st, err := e.svc.AddPackage(t.Context(), 2, " npm ", "  left-pad\t", " 1.3.0 ")
	if err == nil {
		t.Fatalf("ecosystem with spaces accepted: %+v", st)
	}

	st, err = e.svc.AddPackage(t.Context(), 2, "npm", "  left-pad\t", " 1.3.0 ")
	if err != nil {
		t.Fatalf("AddPackage: %v", err)
	}
	if len(st.Packages) != 1 || st.Packages[0].Name != "left-pad" || st.Packages[0].Version != "1.3.0" ||
		st.Packages[0].Ecosystem != stacks.Npm || !st.Packages[0].CreatedAt.Equal(testNow) {
		t.Errorf("Packages = %+v", st.Packages)
	}
	if st.PackageCount != 1 {
		t.Errorf("PackageCount = %d, want 1", st.PackageCount)
	}

	st, err = e.svc.AddPackage(t.Context(), 2, "Go", "stdlib", "v1.22.5")
	if err != nil {
		t.Fatalf("AddPackage Go stdlib: %v", err)
	}
	if got := st.Packages[len(st.Packages)-1]; got.Name != "stdlib" || got.Version != "1.22.5" {
		t.Errorf("Go entry stored as %+v, want stdlib 1.22.5", got)
	}

	st, err = e.svc.AddPackage(t.Context(), 2, "Other", "PHP runtime", "8.2.12")
	if err != nil {
		t.Fatalf("AddPackage Other: %v", err)
	}
	if got := st.Packages[len(st.Packages)-1]; got.Name != "PHP runtime" || got.Version != "8.2.12" {
		t.Errorf("Other entry stored as %+v", got)
	}

	if _, err := e.svc.AddPackage(t.Context(), 2, "PyPI", "django", "4.2"); err != nil {
		t.Fatalf("AddPackage django: %v", err)
	}
	if _, err := e.svc.AddPackage(t.Context(), 2, "PyPI", "Django", "4.2"); !errors.Is(err, stacks.ErrDuplicate) {
		t.Errorf("normalised duplicate: err = %v, want ErrDuplicate", err)
	}
	if _, err := e.svc.AddPackage(t.Context(), 2, "Packagist", "Symfony/Console", "v6.0.0"); err != nil {
		t.Fatalf("AddPackage Packagist: %v", err)
	}
	if _, err := e.svc.AddPackage(t.Context(), 2, "Packagist", "symfony/console", "6.0.0"); !errors.Is(err, stacks.ErrDuplicate) {
		t.Errorf("normalised Packagist duplicate: err = %v, want ErrDuplicate", err)
	}
}

func TestAddPackageRefusesInvalidEntries(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", stacks.MaxNameBytes+1)
	cases := []struct {
		label, eco, name, version string
	}{
		{"space in an npm name", "npm", "left pad", "1.0.0"},
		{"Other with U+202E", "Other", "PHP\u202eruntime", "8.2"},
		{"Other with a newline", "Other", "PHP\nruntime", "8.2"},
		{"Other with U+2028", "Other", "PHP", "8\u20282"},
		{"Other not UTF-8", "Other", "PHP\xff", "8.2"},
		{"empty version", "npm", "left-pad", "   "},
		{"empty name", "npm", "", "1.0.0"},
		{"unknown ecosystem", "Maven", "junit", "4.13"},
		{"lower-case ecosystem", "pypi", "django", "4.2"},
		{"513-byte name", "npm", long, "1.0.0"},
		{"513-byte Other name", "Other", long, "1.0.0"},
		{"129-byte version", "Go", "stdlib", strings.Repeat("1", stacks.MaxVersionBytes+1)},
		{"non-ASCII PyPI name", "PyPI", "café", "1.0"},
		{"non-ASCII npm version", "npm", "x", "1.0.0é"},
	}
	e := newEnv(nil, nil)
	for _, tc := range cases {
		_, err := e.svc.AddPackage(t.Context(), 2, tc.eco, tc.name, tc.version)
		var inv *stacks.InvalidEntryError
		if !errors.As(err, &inv) || inv.Reason == "" {
			t.Errorf("%s: err = %v, want *InvalidEntryError", tc.label, err)
			continue
		}
		if tc.name != "" && strings.Contains(inv.Error(), tc.name) {
			t.Errorf("%s: error quotes the name: %v", tc.label, inv)
		}
	}
	if n := e.tx.count(); n != 0 {
		t.Errorf("Writes = %d, want 0 for invalid entries", n)
	}

	// Boundary values pass.
	for _, tc := range []struct{ eco, name, version string }{
		{"npm", strings.Repeat("a", stacks.MaxNameBytes), strings.Repeat("1", stacks.MaxVersionBytes)},
		{"Other", strings.Repeat("é", stacks.MaxNameBytes/2), "8.2 LTS"},
	} {
		if _, err := e.svc.AddPackage(t.Context(), 2, tc.eco, tc.name, tc.version); err != nil {
			t.Errorf("AddPackage(%s, %d-byte name): %v", tc.eco, len(tc.name), err)
		}
	}
}

func TestAddPackageProjectChecks(t *testing.T) {
	t.Parallel()

	e := newEnv(nil, nil)
	if _, err := e.svc.AddPackage(t.Context(), 1, "npm", "x", "1.0.0"); !errors.Is(err, stacks.ErrUnassigned) {
		t.Errorf("project 1: err = %v, want ErrUnassigned", err)
	}
	if _, err := e.svc.AddPackage(t.Context(), 9, "npm", "x", "1.0.0"); !errors.Is(err, stacks.ErrNotFound) {
		t.Errorf("unknown project: err = %v, want ErrNotFound", err)
	}
	// The project is judged before the entry.
	if _, err := e.svc.AddPackage(t.Context(), 9, "Maven", "", ""); !errors.Is(err, stacks.ErrNotFound) {
		t.Errorf("unknown project, bad entry: err = %v, want ErrNotFound", err)
	}
}

func TestAddPackageCap(t *testing.T) {
	t.Parallel()

	e := newEnv(nil, nil)
	for i := range stacks.MaxHandEntries {
		if _, err := e.svc.AddPackage(t.Context(), 2, "npm", "p"+strconv.Itoa(i), "1.0.0"); err != nil {
			t.Fatalf("AddPackage #%d: %v", i+1, err)
		}
	}
	if _, err := e.svc.AddPackage(t.Context(), 2, "npm", "one-more", "1.0.0"); !errors.Is(err, stacks.ErrTooManyEntries) {
		t.Errorf("501st entry: err = %v, want ErrTooManyEntries", err)
	}
	// Another project has its own cap.
	if _, err := e.svc.AddPackage(t.Context(), 3, "npm", "one-more", "1.0.0"); err != nil {
		t.Errorf("AddPackage on project 3: %v", err)
	}
}

func TestRemovePackage(t *testing.T) {
	t.Parallel()

	e := newEnv(nil, nil)
	st, err := e.svc.AddPackage(t.Context(), 2, "npm", "secret-hand-name", "7.7.7")
	if err != nil {
		t.Fatalf("AddPackage: %v", err)
	}
	e.wantLog(t, map[string]any{
		"project_id": 2.0, "file": "by_hand", "package_count": 1.0, "outcome": "ok",
	})
	e.logbuf.buf.Reset()
	id := st.Packages[0].ID

	if _, err := e.svc.RemovePackage(t.Context(), 3, id); !errors.Is(err, stacks.ErrNotFound) {
		t.Errorf("RemovePackage of another project's entry: err = %v, want ErrNotFound", err)
	}
	if _, err := e.svc.RemovePackage(t.Context(), 1, id); !errors.Is(err, stacks.ErrUnassigned) {
		t.Errorf("RemovePackage on Unassigned: err = %v, want ErrUnassigned", err)
	}
	e.logbuf.buf.Reset()
	st, err = e.svc.RemovePackage(t.Context(), 2, id)
	if err != nil {
		t.Fatalf("RemovePackage: %v", err)
	}
	if len(st.Packages) != 0 {
		t.Errorf("Packages after RemovePackage = %+v", st.Packages)
	}
	e.wantLog(t, map[string]any{
		"project_id": 2.0, "file": "by_hand", "package_count": 1.0, "outcome": "ok",
	})
	e.wantNoSecrets(t, "secret-hand-name", "7.7.7")
}

func TestHandEntryLogsHoldNoInput(t *testing.T) {
	t.Parallel()

	e := newEnv(nil, nil)
	_, _ = e.svc.AddPackage(t.Context(), 2, "npm", "secret-a", "1.2.3")
	_, _ = e.svc.AddPackage(t.Context(), 2, "npm", "secret-a", "1.2.3")
	_, _ = e.svc.AddPackage(t.Context(), 2, "npm", "secret b", "4.5.6")
	_, _ = e.svc.AddPackage(t.Context(), 2, "Maven", "secret-c", "7.8.9")
	lines := e.logLines(t)
	var outcomes []any
	for _, l := range lines {
		outcomes = append(outcomes, l["outcome"])
		if l["file"] != "by_hand" || l["level"] != "INFO" {
			t.Errorf("line = %v", l)
		}
	}
	if want := []any{"ok", "duplicate", "invalid", "invalid"}; !slices.Equal(outcomes, want) {
		t.Errorf("outcomes = %v, want %v", outcomes, want)
	}
	e.wantNoSecrets(t, "secret", "1.2.3", "4.5.6", "7.8.9", "Maven")
}

// TestScanPackagesPassesRowsThrough checks ADR 0020 decision 1: the
// Service yields the repository's rows as they come.
func TestScanPackagesPassesRowsThrough(t *testing.T) {
	t.Parallel()
	e := newEnv(nil, nil)
	ctx := context.WithValue(t.Context(), inWriteKey{}, true)
	if err := e.repo.ReplaceFile(ctx, 3, stacks.PackageLock, []stacks.Package{
		{Ecosystem: stacks.Npm, Name: "ms", Version: "2.1.3"},
	}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.AddHandEntry(ctx, 2, stacks.Package{Ecosystem: stacks.Npm, Name: "ms", Version: "2.1.3"}, testNow); err != nil {
		t.Fatal(err)
	}

	var got []stacks.ScanPackage
	if err := e.svc.ScanPackages(t.Context(), func(p stacks.ScanPackage) error {
		got = append(got, p)
		return nil
	}); err != nil {
		t.Fatalf("ScanPackages: %v", err)
	}
	want := []stacks.ScanPackage{
		{ProjectID: 2, Ecosystem: stacks.Npm, Name: "ms", Version: "2.1.3", Source: stacks.SourceByHand},
		{ProjectID: 3, Ecosystem: stacks.Npm, Name: "ms", Version: "2.1.3", Source: "package-lock.json"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("ScanPackages = %+v, want %+v", got, want)
	}
	if e.tx.count() != 0 {
		t.Errorf("ScanPackages ran %d Writes, want 0", e.tx.count())
	}
}

// TestScanPackagesReturnsFnError checks fn's first error stops the scan
// and comes back as fn returned it.
func TestScanPackagesReturnsFnError(t *testing.T) {
	t.Parallel()
	e := newEnv(nil, nil)
	ctx := context.WithValue(t.Context(), inWriteKey{}, true)
	for _, name := range []string{"a", "b", "c"} {
		if err := e.repo.AddHandEntry(ctx, 2, stacks.Package{Ecosystem: stacks.Npm, Name: name, Version: "1.0.0"}, testNow); err != nil {
			t.Fatal(err)
		}
	}

	stop := errors.New("stop here")
	calls := 0
	err := e.svc.ScanPackages(t.Context(), func(stacks.ScanPackage) error {
		calls++
		return stop
	})
	if err != stop { //nolint:errorlint // fn's error comes back as it was returned.
		t.Errorf("ScanPackages = %v, want fn's error itself", err)
	}
	if calls != 1 {
		t.Errorf("fn called %d times, want 1", calls)
	}
}

// TestScanPackagesWrapsRepositoryError checks a repository failure is
// wrapped, so errors.Is still matches it.
func TestScanPackagesWrapsRepositoryError(t *testing.T) {
	t.Parallel()
	e := newEnv(nil, nil)
	broken := errors.New("disk on fire")
	e.repo.failScan = broken
	err := e.svc.ScanPackages(t.Context(), func(stacks.ScanPackage) error { return nil })
	if !errors.Is(err, broken) || err == broken { //nolint:errorlint // checks it is wrapped.
		t.Errorf("ScanPackages = %v, want the repository error wrapped", err)
	}
}
