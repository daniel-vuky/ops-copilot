package cve

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Bounds of an ignore (ADR 0020 decision 12, and the cve_findings CHECKs
// of decision 15).
const (
	// maxReasonBytes is the longest ignore reason, after trimming.
	maxReasonBytes = 500
	// maxIgnoredByBytes is the longest ignored_by, the member's email.
	maxIgnoredByBytes = 254
)

// The actions of the ignore and reopen log lines (ADR 0020 decision 17).
const (
	actionIgnore = "ignore"
	actionReopen = "reopen"
)

// errBadIgnoredBy reports a member email the ignored_by column refuses.
var errBadIgnoredBy = errors.New("cve: ignore: member email must be 1 to 254 bytes")

// validReason reports whether reason, already trimmed, is 1 to 500 bytes
// of valid UTF-8 without Cc, Cf, Zl or Zp characters (ADR 0020 decision
// 12).
func validReason(reason string) bool {
	if reason == "" || len(reason) > maxReasonBytes || !utf8.ValidString(reason) {
		return false
	}
	for _, r := range reason {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return false
		}
	}
	return true
}

// Ignore marks finding id ignored by member by, with reason trimmed of
// surrounding white space (ADR 0020 decision 12). It returns ErrBadReason
// before any Write for a reason validReason refuses, and ErrNotFound for
// an unknown finding. One Write reads the finding and, when it is open or
// resolved, ignores it, keeping resolved_at; an ignored finding is left as
// it is. It answers the finding as stored after the Write.
func (s *Service) Ignore(ctx context.Context, id int64, by, reason string) (FindingView, error) {
	reason = strings.TrimSpace(reason)
	if !validReason(reason) {
		return FindingView{}, ErrBadReason
	}
	if by == "" || len(by) > maxIgnoredByBytes {
		return FindingView{}, errBadIgnoredBy
	}
	return s.changeState(ctx, id, actionIgnore, func(ctx context.Context, f FindingView) error {
		if f.State == Ignored {
			return nil
		}
		if err := s.repo.SetIgnored(ctx, id, s.clock.Now(), by, reason); err != nil {
			return fmt.Errorf("cve: ignore: %w", err)
		}
		return nil
	})
}

// Reopen moves ignored finding id back (ADR 0020 decision 12): to open,
// clearing resolved_at, when it was last seen in the latest ok scan; else
// to resolved, keeping resolved_at or setting it to now when it has none.
// new_scan_id is left as it is. One Write reads the finding and the latest
// ok scan; a finding that is not ignored is left as it is. It returns
// ErrNotFound for an unknown finding and answers the finding as stored
// after the Write.
func (s *Service) Reopen(ctx context.Context, id int64) (FindingView, error) {
	return s.changeState(ctx, id, actionReopen, func(ctx context.Context, f FindingView) error {
		if f.State != Ignored {
			return nil
		}
		latest, ok, err := s.repo.LatestOK(ctx)
		if err != nil {
			return fmt.Errorf("cve: reopen: latest scan: %w", err)
		}
		now := s.clock.Now()
		state, resolvedAt := Open, (*time.Time)(nil)
		if !ok || f.LastSeenScanID != latest {
			state, resolvedAt = Resolved, f.ResolvedAt
			if resolvedAt == nil {
				resolvedAt = &now
			}
		}
		if err := s.repo.SetReopened(ctx, id, state, resolvedAt, now); err != nil {
			return fmt.Errorf("cve: reopen: %w", err)
		}
		return nil
	})
}

// changeState runs one Write that reads finding id, calls change with it,
// and reads it again with its Zero Wire mark; then it logs the action
// with the finding id only (ADR 0020 decision 17). The store has no state
// guard, so change decides from the row read in the same Write.
func (s *Service) changeState(ctx context.Context, id int64, action string,
	change func(ctx context.Context, f FindingView) error,
) (FindingView, error) {
	var out FindingView
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		f, ok, err := s.repo.FindingByID(ctx, id, false)
		if err != nil {
			return fmt.Errorf("cve: %s: read finding: %w", action, err)
		}
		if !ok {
			return ErrNotFound
		}
		if err := change(ctx, f); err != nil {
			return err
		}
		out, ok, err = s.repo.FindingByID(ctx, id, s.zeroWire)
		if err != nil {
			return fmt.Errorf("cve: %s: read finding: %w", action, err)
		}
		if !ok {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return FindingView{}, err
	}
	s.log.Info("cve finding changed", "finding_id", id, "action", action)
	return out, nil
}
