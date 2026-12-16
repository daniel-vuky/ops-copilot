package stacks

import (
	"context"
	"io"
	"time"
)

// Repository keeps the declared stacks (ADR 0016 decision 2). ReplaceFile,
// RemoveFile, AddHandEntry and RemoveHandEntry must run inside a
// store.Transactor Write, with that Write's ctx (ADR 0005 §2). The reads
// run inside a Write too when given its ctx, and then see its uncommitted
// rows.
//
// The writes take values the Service has already checked and normalised;
// the repository adds no rule of its own beyond the schema. Stack writes
// do not change projects.updated_at (ADR 0016 decision 11).
type Repository interface {
	// Read returns the stack of projectID: files by name, hand entries by
	// ecosystem, name and version, and PackageCount as the sum of the
	// files' counts plus the hand entries. A project without a stack
	// gives an empty Stack and no error.
	Read(ctx context.Context, projectID int64) (Stack, error)
	// ReplaceFile deletes the project's file of the same name, with its
	// packages, and inserts the new file and pkgs, uploaded at at, in
	// multi-row INSERTs of at most 100 rows (ADR 0016 decision 11). The
	// file's package_count is len(pkgs) and its guessed flag is true when
	// any of pkgs is guessed.
	ReplaceFile(ctx context.Context, projectID int64, name FileName, pkgs []Package, at time.Time) error
	// RemoveFile deletes file fileID of projectID with its packages, and
	// reports whether there was one.
	RemoveFile(ctx context.Context, projectID, fileID int64) (bool, error)
	// CountHandEntries returns the number of hand entries of projectID.
	CountHandEntries(ctx context.Context, projectID int64) (int, error)
	// AddHandEntry stores p as a hand entry of projectID, created at at.
	// An entry with the same ecosystem, name and version fails with
	// ErrDuplicate, from the unique index.
	AddHandEntry(ctx context.Context, projectID int64, p Package, at time.Time) error
	// RemoveHandEntry deletes hand entry entryID of projectID, and reports
	// whether there was one.
	RemoveHandEntry(ctx context.Context, projectID, entryID int64) (bool, error)
	// ScanPackages calls fn with every package of every project, file
	// and hand rows alike, from one read transaction (in the caller's
	// Write when ctx carries one), ordered by project id, ecosystem, name,
	// version and source (ADR 0020 decision 1). It streams the rows
	// without collecting them, stops at the first error fn returns and
	// returns that error as it is.
	ScanPackages(ctx context.Context, fn func(ScanPackage) error) error
}

// Parser reads one accepted file in one streaming pass (ADR 0016
// decisions 4 and 8). It returns the file's distinct packages, normalised,
// in first-seen order; the internal/stacks/adapters/manifest parsers build
// them with a Collector. A file it refuses gives a *ParseError. A read
// failure of r is returned so that errors.Is(err, readErr) holds, and is
// not a *ParseError.
type Parser interface {
	Parse(name FileName, r io.Reader) ([]Package, error)
}

// ProjectExists reports whether project id exists. cmd/ops-copilot builds
// it on projects.Service.Get, with projects.ErrNotFound giving false and
// no error.
type ProjectExists func(ctx context.Context, id int64) (bool, error)
