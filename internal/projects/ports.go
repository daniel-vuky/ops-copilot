package projects

import (
	"context"
	"time"
)

// Repository keeps the projects of ADR 0012 §1. Insert, UpdateCore,
// SetRepositories and SetRecipients must run inside a store.Transactor
// Write, with that Write's ctx (ADR 0005 §2). The reads run inside a Write
// too when given its ctx, and then see its uncommitted rows.
//
// The writes take values the Service has already checked and collapsed;
// the repository adds no rule of its own beyond the schema. Each write
// replaces whole lists and sets the project's UpdatedAt to at, which must
// be set. A New Relic app, resource group or project name that another
// project owns, ignoring ASCII case, fails with *DuplicateError, mapped
// from the unique index (ADR 0012 §4). A write to an unknown id fails with
// ErrNotFound.
type Repository interface {
	// List returns every project with the length of each list: the
	// built-in project first, then by name ignoring ASCII case.
	List(ctx context.Context) ([]Summary, error)
	// Get returns project id with all its lists, or false and no error
	// when there is none.
	Get(ctx context.Context, id int64) (Project, bool, error)
	// Insert stores c as a new project, not built in, created and updated
	// at at, and returns its id, which is never reused.
	Insert(ctx context.Context, c Core, at time.Time) (int64, error)
	// UpdateCore replaces the name, New Relic apps and resource groups of
	// project id.
	UpdateCore(ctx context.Context, id int64, c Core, at time.Time) error
	// SetRepositories replaces the repositories of project id.
	SetRepositories(ctx context.Context, id int64, repos []string, at time.Time) error
	// SetRecipients replaces the report recipients of project id.
	SetRecipients(ctx context.Context, id int64, emails []string, at time.Time) error
	// FindOwner returns the id of the project whose New Relic apps
	// (KindNewRelicApp) or resource groups (KindResourceGroup) hold name,
	// ignoring ASCII case (ADR 0012 §1), or false and no error when none
	// does. Any other kind is an error. Its error text never holds name.
	FindOwner(ctx context.Context, kind ResourceKind, name string) (int64, bool, error)
}
