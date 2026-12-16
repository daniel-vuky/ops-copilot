package stacks_test

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// testNow is the "now" of these tests.
var testNow = time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)

// fixedClock is a clock.Clock that always reads testNow.
type fixedClock struct{}

func (fixedClock) Now() time.Time { return testNow }

// fakeFile is a stored file with its packages.
type fakeFile struct {
	file stacks.File
	pkgs []stacks.Package
}

// fakeRepo is an in-memory stacks.Repository. Its writes check that they
// run inside a fakeTx Write.
type fakeRepo struct {
	mu      sync.Mutex
	nextID  int64
	files   map[int64][]fakeFile         // project -> files
	entries map[int64][]stacks.HandEntry // project -> hand entries
	reads   int
	// failReplace, when set, is returned by ReplaceFile.
	failReplace error
	// failScan, when set, is returned by ScanPackages before any row.
	failScan error
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{files: map[int64][]fakeFile{}, entries: map[int64][]stacks.HandEntry{}}
}

func (r *fakeRepo) Read(_ context.Context, projectID int64) (stacks.Stack, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads++
	st := stacks.Stack{Files: []stacks.File{}, Packages: []stacks.HandEntry{}}
	for _, f := range r.files[projectID] {
		st.Files = append(st.Files, f.file)
		st.PackageCount += f.file.PackageCount
	}
	slices.SortFunc(st.Files, func(a, b stacks.File) int { return cmp.Compare(a.Name, b.Name) })
	st.Packages = append(st.Packages, r.entries[projectID]...)
	st.PackageCount += len(st.Packages)
	return st, nil
}

func (r *fakeRepo) ReplaceFile(ctx context.Context, projectID int64, name stacks.FileName,
	pkgs []stacks.Package, at time.Time,
) error {
	if err := mustBeInWrite(ctx); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failReplace != nil {
		return r.failReplace
	}
	files := slices.DeleteFunc(r.files[projectID], func(f fakeFile) bool { return f.file.Name == name })
	r.nextID++
	guessed := slices.ContainsFunc(pkgs, func(p stacks.Package) bool { return p.Guessed })
	r.files[projectID] = append(files, fakeFile{
		file: stacks.File{
			ID: r.nextID, Name: name, Ecosystem: name.Ecosystem(),
			PackageCount: len(pkgs), Guessed: guessed, UploadedAt: at,
		},
		pkgs: slices.Clone(pkgs),
	})
	return nil
}

func (r *fakeRepo) RemoveFile(ctx context.Context, projectID, fileID int64) (bool, error) {
	if err := mustBeInWrite(ctx); err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	before := len(r.files[projectID])
	r.files[projectID] = slices.DeleteFunc(r.files[projectID], func(f fakeFile) bool { return f.file.ID == fileID })
	return len(r.files[projectID]) < before, nil
}

func (r *fakeRepo) CountHandEntries(_ context.Context, projectID int64) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries[projectID]), nil
}

func (r *fakeRepo) AddHandEntry(ctx context.Context, projectID int64, p stacks.Package, at time.Time) error {
	if err := mustBeInWrite(ctx); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.entries[projectID] {
		if e.Ecosystem == p.Ecosystem && e.Name == p.Name && e.Version == p.Version {
			return stacks.ErrDuplicate
		}
	}
	r.nextID++
	r.entries[projectID] = append(r.entries[projectID], stacks.HandEntry{
		ID: r.nextID, Ecosystem: p.Ecosystem, Name: p.Name, Version: p.Version, CreatedAt: at,
	})
	return nil
}

func (r *fakeRepo) RemoveHandEntry(ctx context.Context, projectID, entryID int64) (bool, error) {
	if err := mustBeInWrite(ctx); err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	before := len(r.entries[projectID])
	r.entries[projectID] = slices.DeleteFunc(r.entries[projectID],
		func(e stacks.HandEntry) bool { return e.ID == entryID })
	return len(r.entries[projectID]) < before, nil
}

// ScanPackages yields every package in the order the repository
// documents: project id, ecosystem, name, version, source.
func (r *fakeRepo) ScanPackages(_ context.Context, fn func(stacks.ScanPackage) error) error {
	r.mu.Lock()
	if r.failScan != nil {
		r.mu.Unlock()
		return r.failScan
	}
	var all []stacks.ScanPackage
	for project, files := range r.files {
		for _, f := range files {
			for _, p := range f.pkgs {
				all = append(all, stacks.ScanPackage{ProjectID: project, Ecosystem: p.Ecosystem, Name: p.Name,
					Version: p.Version, Guessed: p.Guessed, Source: string(f.file.Name)})
			}
		}
	}
	for project, entries := range r.entries {
		for _, e := range entries {
			all = append(all, stacks.ScanPackage{ProjectID: project, Ecosystem: e.Ecosystem, Name: e.Name,
				Version: e.Version, Source: stacks.SourceByHand})
		}
	}
	r.mu.Unlock()
	slices.SortFunc(all, func(a, b stacks.ScanPackage) int {
		return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.Ecosystem, b.Ecosystem),
			cmp.Compare(a.Name, b.Name), cmp.Compare(a.Version, b.Version), cmp.Compare(a.Source, b.Source))
	})
	for _, p := range all {
		if err := fn(p); err != nil {
			return err
		}
	}
	return nil
}

// filePackages returns the stored packages of project's file name.
func (r *fakeRepo) filePackages(projectID int64, name stacks.FileName) ([]stacks.Package, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.files[projectID] {
		if f.file.Name == name {
			return slices.Clone(f.pkgs), true
		}
	}
	return nil, false
}

// inWriteKey marks a context as inside a fakeTx Write.
type inWriteKey struct{}

// errNoWrite is a repository write outside a Write.
var errNoWrite = io.ErrClosedPipe

func mustBeInWrite(ctx context.Context) error {
	if ctx.Value(inWriteKey{}) == nil {
		return errNoWrite
	}
	return nil
}

// fakeTx is a store.Transactor that runs fn at once. When block is set,
// every Write first signals entered and waits for block to close.
type fakeTx struct {
	mu      sync.Mutex
	writes  int
	entered chan struct{}
	block   chan struct{}
}

func (tx *fakeTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	tx.mu.Lock()
	tx.writes++
	entered, block := tx.entered, tx.block
	tx.mu.Unlock()
	if block != nil {
		entered <- struct{}{}
		<-block
	}
	return fn(context.WithValue(ctx, inWriteKey{}, true))
}

func (tx *fakeTx) count() int {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	return tx.writes
}

// parserFunc adapts a func to stacks.Parser.
type parserFunc func(name stacks.FileName, r io.Reader) ([]stacks.Package, error)

func (f parserFunc) Parse(name stacks.FileName, r io.Reader) ([]stacks.Package, error) {
	return f(name, r)
}

// readAllParser reads r to its end and returns pkgs, or the read error.
func readAllParser(pkgs []stacks.Package) parserFunc {
	return func(_ stacks.FileName, r io.Reader) ([]stacks.Package, error) {
		if _, err := io.ReadAll(r); err != nil {
			return nil, err
		}
		return slices.Clone(pkgs), nil
	}
}

// projectsExist reports projects 1, 2 and 3 as existing.
func projectsExist(_ context.Context, id int64) (bool, error) {
	return id >= 1 && id <= 3, nil
}

// syncBuffer is a bytes.Buffer safe for concurrent writes.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// env is a Service on fakes, with its log captured as JSON lines.
type env struct {
	svc    *stacks.Service
	repo   *fakeRepo
	tx     *fakeTx
	logbuf *syncBuffer
}

// newEnv builds a Service on fakes with parser p; edit adjusts the deps
// before the Service is built.
func newEnv(p stacks.Parser, edit func(d *stacks.ServiceDeps)) *env {
	e := &env{repo: newFakeRepo(), tx: &fakeTx{}, logbuf: &syncBuffer{}}
	d := stacks.ServiceDeps{
		Repo:         e.repo,
		Tx:           e.tx,
		Clock:        fixedClock{},
		Parser:       p,
		Projects:     projectsExist,
		Logger:       slog.New(slog.NewJSONHandler(e.logbuf, nil)),
		MaxFileBytes: 1 << 10,
	}
	if edit != nil {
		edit(&d)
	}
	e.svc = stacks.NewService(d)
	return e
}
