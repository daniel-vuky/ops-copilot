package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

// The briefings statements (ADR 0018 decisions 7 and 8). The inserts are
// completed by placeholders with at most batchSize groups.
const (
	deleteBriefingCVEsSQL    = `DELETE FROM zero_wire_cves`
	deleteBriefingsSQL       = `DELETE FROM zero_wire_briefings`
	insertBriefingsPrefix    = `INSERT INTO zero_wire_briefings (slug, title, reviewed_at, fetched_at) VALUES `
	insertBriefingCVEsPrefix = `INSERT INTO zero_wire_cves (cve_id, slug) VALUES `
	lastFetchedQuery         = `SELECT max(fetched_at) FROM zero_wire_briefings`
)

// The Zero Wire match of ADR 0018 decision 9, on the finding aliased f.
// Both are reached only when Zero Wire is on (ADR 0018 decision 3).
const (
	// inZeroWireExpr is true when one of the finding's CVE ids is named
	// by a stored briefing: the finding_cves primary key by finding, then
	// the zero_wire_cves primary key by CVE id.
	inZeroWireExpr = `EXISTS (SELECT 1 FROM finding_cves AS fc JOIN zero_wire_cves AS zc ON zc.cve_id = fc.cve_id
	WHERE fc.finding_id = f.id)`
	// markJoin joins, as b, the briefing of the finding's chip: of those
	// naming one of its CVE ids, the latest reviewed_at, then the lowest
	// slug, so a CVE named by two briefings never duplicates the finding.
	markJoin = ` LEFT JOIN zero_wire_briefings AS b ON b.slug = (SELECT zb.slug FROM finding_cves AS fc
	JOIN zero_wire_cves AS zc ON zc.cve_id = fc.cve_id
	JOIN zero_wire_briefings AS zb ON zb.slug = zc.slug
	WHERE fc.finding_id = f.id ORDER BY zb.reviewed_at DESC, zb.slug LIMIT 1)`
	// markColumns are the chip's columns from markJoin; noMarkColumns
	// stand in for them when Zero Wire is off.
	markColumns   = `, b.slug, b.title, b.reviewed_at`
	noMarkColumns = `, NULL, NULL, NULL`
)

// ReplaceBriefings implements cve.Repository (ADR 0018 decision 8): it
// deletes every stored briefing and CVE, then inserts bs and their CVE
// ids in statements of at most batchSize rows, in the caller's Write. An
// empty bs, a zero fetchedAt or a briefing without reviewed_at is refused
// before any statement, so a feed that kept no item never empties the
// stored set (ADR 0018 decision 6).
func (s *Store) ReplaceBriefings(ctx context.Context, bs []cve.Briefing, fetchedAt time.Time) error {
	if fetchedAt.IsZero() {
		return errors.New("cve store: replace briefings: fetchedAt must be set")
	}
	if len(bs) == 0 {
		return errors.New("cve store: replace briefings: no briefing to store")
	}
	for _, b := range bs {
		if b.ReviewedAt.IsZero() {
			return errors.New("cve store: replace briefings: a briefing has no reviewed_at")
		}
	}
	q, err := s.writeTx(ctx)
	if err != nil {
		return fmt.Errorf("cve store: replace briefings: %w", err)
	}
	for _, stmt := range []string{deleteBriefingCVEsSQL, deleteBriefingsSQL} {
		if _, err := q.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("cve store: replace briefings: delete: %w", err)
		}
	}

	type pair struct{ cveID, slug string }
	var pairs []pair
	for start := 0; start < len(bs); start += batchSize {
		batch := bs[start:min(start+batchSize, len(bs))]
		args := make([]any, 0, 4*len(batch))
		for _, b := range batch {
			args = append(args, b.Slug, b.Title, b.ReviewedAt, fetchedAt)
			for _, id := range b.CVEs {
				pairs = append(pairs, pair{id, b.Slug})
			}
		}
		if _, err := q.ExecContext(ctx, insertBriefingsPrefix+placeholders(len(batch), "(?, ?, ?, ?)"), args...); err != nil {
			return fmt.Errorf("cve store: replace briefings: insert briefings: %w", err)
		}
	}
	for start := 0; start < len(pairs); start += batchSize {
		batch := pairs[start:min(start+batchSize, len(pairs))]
		args := make([]any, 0, 2*len(batch))
		for _, p := range batch {
			args = append(args, p.cveID, p.slug)
		}
		if _, err := q.ExecContext(ctx, insertBriefingCVEsPrefix+placeholders(len(batch), "(?, ?)"), args...); err != nil {
			return fmt.Errorf("cve store: replace briefings: insert CVE ids: %w", err)
		}
	}
	return nil
}

// LastFetched implements cve.Repository: MAX(fetched_at) of the stored
// briefings (ADR 0018 decision 10, ADR 0020 decision 21).
func (s *Store) LastFetched(ctx context.Context) (time.Time, bool, error) {
	var at sql.NullInt64
	if err := s.db.Querier(ctx).QueryRowContext(ctx, lastFetchedQuery).Scan(&at); err != nil {
		return time.Time{}, false, fmt.Errorf("cve store: last fetched: %w", err)
	}
	if !at.Valid {
		return time.Time{}, false, nil
	}
	return fromMilli(at.Int64), true, nil
}
