package stacks

import "time"

// Ecosystem is the package ecosystem of a declared package, spelled as
// OSV spells it (ADR 0016 decision 2). Other is for hand entries only and
// is never scanned.
type Ecosystem string

// The ecosystems of ADR 0016 decisions 2 and 12.
const (
	Npm       Ecosystem = "npm"
	Packagist Ecosystem = "Packagist"
	Go        Ecosystem = "Go"
	PyPI      Ecosystem = "PyPI"
	Other     Ecosystem = "Other"
)

// ParseEcosystem returns the Ecosystem spelled exactly s, or false.
func ParseEcosystem(s string) (Ecosystem, bool) {
	switch e := Ecosystem(s); e {
	case Npm, Packagist, Go, PyPI, Other:
		return e, true
	}
	return "", false
}

// Scanned reports whether packages of e are scanned for advisories: false
// only for Other (ADR 0016 decision 12).
func (e Ecosystem) Scanned() bool {
	return e != Other
}

// fileEcosystem reports whether a file entry may be of e: one of the four
// scanned ecosystems.
func fileEcosystem(e Ecosystem) bool {
	switch e {
	case Npm, Packagist, Go, PyPI:
		return true
	}
	return false
}

// Bounds of ADR 0016 decisions 6, 7, 8, 9, 12 and 14.
const (
	// MaxFilePackages is the most distinct packages of one file; the next
	// refuses the file.
	MaxFilePackages = 20000
	// MaxNameBytes and MaxVersionBytes bound a package's name and version.
	MaxNameBytes    = 512
	MaxVersionBytes = 128
	// MaxHandEntries is the most hand entries of one project.
	MaxHandEntries = 500
	// MaxLineBytes bounds a physical or joined logical line of a file.
	MaxLineBytes = 64 << 10
	// MaxDepth is the deepest JSON nesting a file may have.
	MaxDepth = 64
	// ParseSlots is how many files are parsed and written at once.
	ParseSlots = 2
	// SlotWait is the longest wait for a parse slot.
	SlotWait = 5 * time.Second
	// BodySlack is what an upload request may carry beyond the file, for
	// the multipart framing.
	BodySlack = 1 << 20
	// MaxHandBody bounds the JSON body of a hand entry.
	MaxHandBody = 4 << 10
)

// defaultMaxFileBytes is STACK_MAX_FILE_MB's default, 10 MiB, used when
// ServiceDeps.MaxFileBytes is not positive.
const defaultMaxFileBytes = 10 << 20

// Package is one declared package. Name and Version are normalised
// (Normalize, NormalizeVersion). Version "" means unknown: a guessed range
// with no lower bound (ADR 0016 decisions 2 and 5). Guessed is never set
// for a hand entry.
type Package struct {
	Ecosystem Ecosystem
	Name      string
	Version   string
	Guessed   bool
}

// File is one uploaded file of a project's stack (ADR 0016 decision 2).
// Guessed is true when at least one of its packages is guessed.
type File struct {
	ID           int64
	Name         FileName
	Ecosystem    Ecosystem
	PackageCount int
	Guessed      bool
	UploadedAt   time.Time
}

// HandEntry is one package entered by hand (ADR 0016 decision 12).
type HandEntry struct {
	ID        int64
	Ecosystem Ecosystem
	Name      string
	Version   string
	CreatedAt time.Time
}

// Stack is a project's declared stack. PackageCount is the sum of the
// files' counts plus the hand entries. Files are ordered by name and
// Packages by ecosystem, name and version; neither list is ever nil.
type Stack struct {
	PackageCount int
	Files        []File
	Packages     []HandEntry
}

// SourceByHand is the Source of a ScanPackage entered by hand; a file's
// package has the file's name (ADR 0020 decision 1).
const SourceByHand = "by_hand"

// ScanPackage is one stack_packages row as a CVE scan reads it (ADR 0020
// decision 1). Source is the FileName of the package's file, as a string,
// or SourceByHand. Version "" means unknown, and Ecosystem may be Other:
// the scan decides what it queries.
type ScanPackage struct {
	ProjectID int64
	Ecosystem Ecosystem
	Name      string
	Version   string
	Guessed   bool
	Source    string
}

// emptyStack returns a Stack with no files and no hand entries.
func emptyStack() Stack {
	return Stack{Files: []File{}, Packages: []HandEntry{}}
}
