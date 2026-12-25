package investigations

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// RetentionRepository finds and deletes the investigations that are past
// their period (ADR 0032 §6). Every method runs inside a store.Transactor
// Write, with that Write's ctx (ADR 0005 §2), and fails with an error
// wrapping store.ErrNoWriteTx outside one: what it reads decides what the
// same Write deletes. Errors never include the values they were given.
type RetentionRepository interface {
	// OldInvestigations returns the ids of at most limit investigations
	// opened before before, the oldest first. It leaves out one with a run
	// queued or investigating, and one with a send queued or retrying of
	// any delivery of its runs. A zero before and a limit below 1 fail.
	OldInvestigations(ctx context.Context, before time.Time, limit int) ([]int64, error)
	// ReportNotifications returns the ids of the notifications of every
	// delivery of every run of the investigations, in no stated order. A
	// delivery whose notification is gone has none.
	ReportNotifications(ctx context.Context, investigationIDs []int64) ([]int64, error)
	// DeleteInvestigations deletes the investigations with their events,
	// runs, steps and deliveries, and returns how many investigations it
	// deleted.
	DeleteInvestigations(ctx context.Context, ids []int64) (int, error)
}

// ReportNotifications deletes report notifications with their sends, in
// the caller's Write; *notify.Service satisfies it. An id of another kind
// or with no notification is passed over.
type ReportNotifications interface {
	DeleteReports(ctx context.Context, ids []int64) error
}

// Retention deletes old investigations together with their report
// notifications, so no summary and no recipient outlives the report (ADR
// 0032 §6).
type Retention struct {
	repo    RetentionRepository
	reports ReportNotifications
}

// NewRetention returns a Retention on repo and reports; both are required.
func NewRetention(repo RetentionRepository, reports ReportNotifications) (*Retention, error) {
	if repo == nil {
		return nil, errors.New("investigations: retention: nil repository")
	}
	if reports == nil {
		return nil, errors.New("investigations: retention: nil report notifications")
	}
	return &Retention{repo: repo, reports: reports}, nil
}

// Delete deletes at most limit investigations opened before before, the
// oldest first, with everything they own and their report notifications,
// and returns how many investigations. It runs in the caller's Write;
// after an error the caller must return that error from it, so nothing is
// deleted by half.
//
// The ids of the notifications are read first, because the deliveries that
// name them go with the investigations.
func (r *Retention) Delete(ctx context.Context, before time.Time, limit int) (int, error) {
	ids, err := r.repo.OldInvestigations(ctx, before, limit)
	if err != nil {
		return 0, fmt.Errorf("investigations: retention: find the old ones: %w", err)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	notifications, err := r.repo.ReportNotifications(ctx, ids)
	if err != nil {
		return 0, fmt.Errorf("investigations: retention: find their report notifications: %w", err)
	}
	n, err := r.repo.DeleteInvestigations(ctx, ids)
	if err != nil {
		return 0, fmt.Errorf("investigations: retention: delete the investigations: %w", err)
	}
	if err := r.reports.DeleteReports(ctx, notifications); err != nil {
		return 0, fmt.Errorf("investigations: retention: delete their report notifications: %w", err)
	}
	return n, nil
}
