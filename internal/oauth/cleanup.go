package oauth

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// KindCleanup is the recurring job kind that deletes stale clients and
// expired codes (ADR 0011 §10).
const KindCleanup = "oauth.cleanup"

// The schedule and cut-offs of the cleanup job (ADR 0011 §10).
const (
	cleanupEvery = time.Hour
	// staleClientAge is how long a client without completed_at is kept.
	staleClientAge = 24 * time.Hour
	// expiredCodeGrace is how long a code is kept after it expired.
	expiredCodeGrace = 10 * time.Minute
)

// CleanupKind returns the oauth.cleanup job kind (ADR 0011 §10, applying
// ADR 0006 §5): recurring every hour, with the default attempts and
// timeout of ADR 0006 §4. Register it on the scheduler before Recover.
func (s *Service) CleanupKind() jobs.Kind {
	return jobs.Kind{
		Name:    KindCleanup,
		Handler: s.cleanup,
		Every:   cleanupEvery,
	}
}

// cleanup is the oauth.cleanup handler. In one write transaction it
// deletes the clients without completed_at created more than 24 hours ago,
// with their codes and connections, and the codes that expired more than
// 10 minutes ago. Expired tokens and connections stay for retention
// (SU-12). Both deletes depend only on the time, so a repeated attempt is
// harmless (ADR 0006 §1).
func (s *Service) cleanup(ctx context.Context, _ jobs.Job) error {
	now := s.clock.Now()
	var clients, codes int
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		var err error
		// The repository's cut-offs are exclusive: created_at < now-24h is
		// "more than 24 hours ago".
		if clients, err = s.repo.DeleteStaleClients(ctx, now.Add(-staleClientAge)); err != nil {
			return err
		}
		codes, err = s.repo.DeleteExpiredCodes(ctx, now.Add(-expiredCodeGrace))
		return err
	})
	if err != nil {
		return fmt.Errorf("oauth: cleanup: %w", err)
	}
	if clients > 0 || codes > 0 {
		s.log.InfoContext(ctx, "oauth: cleanup", slog.Int("clients", clients), slog.Int("codes", codes))
	}
	return nil
}
