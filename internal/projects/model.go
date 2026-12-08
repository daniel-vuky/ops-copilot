package projects

import (
	"errors"
	"fmt"
	"time"
	"unicode/utf8"
)

// UnassignedID is the id of the built-in project "Unassigned", which
// migration 0006 inserts (ADR 0012 §1). It takes the alerts that match no
// project; it has report recipients but no New Relic apps, resource groups
// or repositories, and it cannot be renamed (ADR 0001 §7).
const UnassignedID = 1

// UnassignedName is the name of the built-in project. No other project may
// take it, in any ASCII case (ADR 0012 §2).
const UnassignedName = "Unassigned"

// Project is one project with all its lists (ADR 0012 §1). A list read
// from the repository is never nil, and keeps the order it was saved in.
type Project struct {
	ID int64
	// Name is unique among projects ignoring ASCII case.
	Name string
	// Builtin is true only for "Unassigned".
	Builtin bool
	// NewRelicApps and ResourceGroups are what an alert is matched against
	// (UC-13); each name belongs to at most one project, ignoring ASCII
	// case (ADR 0004 §2).
	NewRelicApps   []string
	ResourceGroups []string
	// Repositories are the company MCP repositories an investigation of
	// this project may read (owner/name or deeper paths).
	Repositories []string
	// Recipients are the report recipients, as auth.NormalizeEmail returns
	// them.
	Recipients []string
	// CreatedAt is Unix 0 for "Unassigned", which predates any clock;
	// UpdatedAt is too until its first write, and moves on every write of
	// any section.
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Summary is a project with the length of each list, for the project list
// (ADR 0012 §4, GET /api/projects).
type Summary struct {
	ID             int64
	Name           string
	Builtin        bool
	NewRelicApps   int
	ResourceGroups int
	Repositories   int
	Recipients     int
	// AlertCount is the number of investigations of the project (ADR
	// 0015 §13).
	AlertCount int
}

// ResourceKind names the list of a project that an alert's resource names
// are matched against (ADR 0015 §10).
type ResourceKind int

// The kinds of resource an alert names.
const (
	// KindNewRelicApp matches the New Relic apps of a project.
	KindNewRelicApp ResourceKind = 1
	// KindResourceGroup matches the Azure resource groups of a project.
	KindResourceGroup ResourceKind = 2
)

// Bounds of the alert match (ADR 0015 §10).
const (
	// MaxMatchNames is the most resource names of one alert that are
	// looked up, counted after skipped names.
	MaxMatchNames = 100
	// MaxMatchNameBytes is the most bytes of a trimmed resource name that
	// is looked up; a longer one is skipped.
	MaxMatchNameBytes = 1024
)

// Core is the section any member may write: the name, the New Relic apps
// and the resource groups (ADR 0002 §3, ADR 0012 §4). Values are taken as
// sent; the Service trims, checks and collapses them.
type Core struct {
	Name           string
	NewRelicApps   []string
	ResourceGroups []string
}

// Errors of the Service. The HTTP adapter maps them to the codes of ADR
// 0007 §6 and ADR 0008 (ADR 0012 §4).
var (
	// ErrNotFound reports an unknown project id (404 not_found).
	ErrNotFound = errors.New("projects: project not found")
	// ErrBuiltin reports a write that "Unassigned" does not allow: any
	// change of its name, New Relic apps or resource groups, and any
	// repositories (400 bad_request).
	ErrBuiltin = errors.New("projects: the Unassigned project cannot be changed this way")
)

// The fields an InvalidError or DuplicateError names, as the HTTP adapter
// spells them in request bodies (ADR 0012 §4).
const (
	FieldName           = "name"
	FieldNewRelicApps   = "newrelic_apps"
	FieldResourceGroups = "resource_groups"
	FieldRepositories   = "repositories"
	FieldRecipients     = "recipients"
)

// MaxEntryBytes is the most bytes of the Entry of an InvalidError or a
// DuplicateError; a longer value is cut at a UTF-8 boundary.
const MaxEntryBytes = 256

// InvalidError reports an entry that breaks the rules of ADR 0012 §2, or a
// recipient that the mail-recipient check refuses (400 bad_request naming
// the entry). Field is one of the Field constants. Entry is the value as
// sent, trimmed and cut to MaxEntryBytes; it is empty when the value itself
// is empty or the error is about the whole list. Reason is a fixed phrase
// that names the field.
//
// Entry is user input, and Error quotes it: adapters must not log the
// error or its text.
type InvalidError struct {
	Field  string
	Entry  string
	Reason string
}

// NewInvalidError returns an InvalidError for field, with entry cut to
// MaxEntryBytes.
func NewInvalidError(field, entry, reason string) *InvalidError {
	return &InvalidError{Field: field, Entry: cutEntry(entry), Reason: reason}
}

// Error implements error. It quotes user input.
func (e *InvalidError) Error() string {
	return fmt.Sprintf("projects: invalid %s entry %q: %s", e.Field, e.Entry, e.Reason)
}

// DuplicateError reports a project name, New Relic app or resource group
// that another project already owns, ignoring ASCII case (409 duplicate
// naming the entry and the project; ADR 0004 §2, ADR 0012 §4). Field is
// FieldName, FieldNewRelicApps or FieldResourceGroups. Entry is the value
// as sent, trimmed and cut to MaxEntryBytes; Project is the owning
// project's name.
//
// Entry is user input, and Error quotes it: adapters must not log the
// error or its text.
type DuplicateError struct {
	Field   string
	Entry   string
	Project string
}

// NewDuplicateError returns a DuplicateError for field, with entry cut to
// MaxEntryBytes. The repository builds it from a unique index violation.
func NewDuplicateError(field, entry, project string) *DuplicateError {
	return &DuplicateError{Field: field, Entry: cutEntry(entry), Project: project}
}

// Error implements error. It quotes user input.
func (e *DuplicateError) Error() string {
	return fmt.Sprintf("projects: %s entry %q already belongs to project %q", e.Field, e.Entry, e.Project)
}

// cutEntry cuts s to at most MaxEntryBytes bytes, at the start of a UTF-8
// sequence so a valid value stays valid.
func cutEntry(s string) string {
	if len(s) <= MaxEntryBytes {
		return s
	}
	i := MaxEntryBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}
