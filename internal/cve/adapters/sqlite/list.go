package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// viewColumns are the columns of a cve.FindingView after findingColumns,
// on the finding aliased f and its project aliased p; a New column and
// the chip's three columns follow them.
const viewColumns = findingColumns + `, f.first_seen_at, f.ignored_at, f.ignored_by, f.ignore_reason, p.name`

// findingByID reads one finding with its New mark (ADR 0020 decision 12)
// and, in the Zero Wire form, its chip (ADR 0018 decision 9).
const (
	findingByIDHead  = `SELECT ` + viewColumns + `, ` + newExpr
	findingByIDFrom  = ` FROM cve_findings AS f JOIN projects AS p ON p.id = f.project_id`
	findingByIDSQL   = findingByIDHead + noMarkColumns + findingByIDFrom + ` WHERE f.id = ?`
	findingByIDZWSQL = findingByIDHead + markColumns + findingByIDFrom + markJoin + ` WHERE f.id = ?`
)

// severityRankExpr orders the bands of the finding aliased f, critical
// first (ADR 0020 decision 16, ADR 0031 decision 9).
const severityRankExpr = `CASE f.severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2
	ELSE 3 END`

// The list's fragments (ADR 0020 decision 16). The state condition is
// one of the three below; a project condition and, for the Zero Wire
// filter, inZeroWireExpr may follow. Every value is bound.
const (
	stateOpenCond    = `f.state = 'open'`
	stateNewCond     = `f.state = 'open' AND f.new_scan_id = ?`
	stateIgnoredCond = `f.state = 'ignored'`
	projectCond      = ` AND f.project_id = ?`
	inZeroWireCond   = ` AND ` + inZeroWireExpr

	latestOKQueryOrZero = `SELECT ` + latestOKExpr

	// totalPrefix counts the findings of the state and project filters
	// and, with Zero Wire on, those of them in Zero Wire (ADR 0018
	// decision 10).
	totalPrefix   = `SELECT count(*), 0 FROM cve_findings AS f WHERE `
	totalZWPrefix = `SELECT count(*), coalesce(sum(` + inZeroWireExpr + `), 0) FROM cve_findings AS f WHERE `

	// The page: the inner query picks the page's ids in the list order
	// (severity, New first, first_seen_at descending, id) on the
	// cve_findings_state index, or on cve_findings_new for the New filter
	// without a project; the outer one reads their columns, project names
	// and chips for those rows only.
	pageInnerPrefix = `SELECT f.id, ` + severityRankExpr + ` AS sev_rank,
	f.state = 'open' AND f.new_scan_id = ? AS is_new, f.first_seen_at AS seen
FROM cve_findings AS f WHERE `
	pageInnerSuffix = ` ORDER BY sev_rank, is_new DESC, seen DESC, f.id LIMIT ? OFFSET ?`
	pageOuterHead   = `SELECT ` + viewColumns + `, pg.is_new`
	pageOuterFrom   = ` FROM (`
	pageOuterJoin   = `) AS pg JOIN cve_findings AS f ON f.id = pg.id JOIN projects AS p ON p.id = f.project_id`
	pageOuterOrder  = ` ORDER BY pg.sev_rank, pg.is_new DESC, pg.seen DESC, pg.id`

	// tilesPrefix counts open, New and ignored findings per band within
	// the project filter, on the cve_findings_state index.
	tilesPrefix = `SELECT f.severity, sum(f.state = 'open'), sum(f.state = 'open' AND f.new_scan_id = ?),
	sum(f.state = 'ignored') FROM cve_findings AS f WHERE f.state IN ('open', 'ignored')`
	tilesSuffix = ` GROUP BY f.severity`
)

// The stack part of the list, read live from the stack tables (ADR 0020
// decisions 3 and 16). A queried package is one not of ecosystem Other
// and of known version; the not-scanned ones are the rest, on the
// stack_packages_not_scanned partial index, whose WHERE these queries
// repeat word for word. Not-scanned entries are listed once per project,
// ecosystem and name: two files naming one package of unknown version
// make one entry.
const (
	// stackCountsQuery counts projects and queries in one pass over the
	// distinct queried packages.
	stackCountsQuery = `SELECT count(DISTINCT project_id), count(*) FROM (SELECT DISTINCT project_id, ecosystem, name,
	version FROM stack_packages WHERE ecosystem <> 'Other' AND version <> '')`
	notScannedTotalQuery = `SELECT count(*) FROM (SELECT DISTINCT project_id, ecosystem, name FROM stack_packages
	WHERE ecosystem = 'Other' OR version = '')`
	notScannedQuery = `SELECT n.project_id, p.name, n.ecosystem, n.name
FROM (SELECT DISTINCT project_id, ecosystem, name FROM stack_packages WHERE ecosystem = 'Other' OR version = '') AS n
JOIN projects AS p ON p.id = n.project_id
ORDER BY p.name, n.name, n.ecosystem, n.project_id LIMIT ?`
)

// maxNotScanned is the most not-scanned entries the list names (ADR 0020
// decision 16).
const maxNotScanned = 50

// FindingByID implements cve.Repository with one statement.
func (s *Store) FindingByID(ctx context.Context, id int64, zeroWire bool) (cve.FindingView, bool, error) {
	query := findingByIDSQL
	if zeroWire {
		query = findingByIDZWSQL
	}
	var r viewRow
	err := s.db.Querier(ctx).QueryRowContext(ctx, query, id).Scan(r.dest()...)
	if errors.Is(err, sql.ErrNoRows) {
		return cve.FindingView{}, false, nil
	}
	if err != nil {
		return cve.FindingView{}, false, fmt.Errorf("cve store: finding: %w", err)
	}
	v, err := r.view()
	if err != nil {
		return cve.FindingView{}, false, fmt.Errorf("cve store: finding: %w", err)
	}
	return v, true, nil
}

// viewRow holds the scanned columns of viewColumns, New and the chip.
type viewRow struct {
	storedRow
	firstSeen   int64
	ignoredAt   sql.NullInt64
	ignoredBy   sql.NullString
	reason      sql.NullString
	project     string
	isNew       bool
	slug, title sql.NullString
	reviewedAt  sql.NullInt64
}

// dest returns the scan destinations of a view row.
func (r *viewRow) dest() []any {
	return append(r.storedRow.dest(), &r.firstSeen, &r.ignoredAt, &r.ignoredBy, &r.reason, &r.project, &r.isNew,
		&r.slug, &r.title, &r.reviewedAt)
}

// view converts the scanned row.
func (r *viewRow) view() (cve.FindingView, error) {
	f, err := r.finding()
	if err != nil {
		return cve.FindingView{}, err
	}
	v := cve.FindingView{
		StoredFinding: f, Project: r.project, FirstSeenAt: fromMilli(r.firstSeen), New: r.isNew,
		IgnoredAt: timeOf(r.ignoredAt), IgnoredBy: r.ignoredBy.String, IgnoreReason: r.reason.String,
	}
	if r.slug.Valid {
		if !r.title.Valid || !r.reviewedAt.Valid {
			return cve.FindingView{}, fmt.Errorf("finding %d has an incomplete Zero Wire mark", f.ID)
		}
		v.ZeroWire = &cve.ZeroWireMark{Slug: r.slug.String, Title: r.title.String, ReviewedAt: fromMilli(r.reviewedAt.Int64)}
	}
	return v, nil
}

// List implements cve.Repository (ADR 0020 decision 16, ADR 0018
// decisions 9 and 10). Its statements read one state of the database.
// With zeroWire false it does no Zero Wire join and ignores f.ZeroWire.
func (s *Store) List(ctx context.Context, f cve.ListFilter, zeroWire bool) (cve.ListPage, error) {
	if f.Offset < 0 {
		return cve.ListPage{}, errors.New("cve store: list: negative offset")
	}
	switch f.State {
	case cve.FilterOpen, cve.FilterNew, cve.FilterIgnored:
	default:
		return cve.ListPage{}, errors.New("cve store: list: unknown state filter")
	}
	var page cve.ListPage
	err := s.read(ctx, func(q platformsqlite.Querier) error {
		var err error
		page, err = readList(ctx, q, f, zeroWire)
		return err
	})
	if err != nil {
		return cve.ListPage{}, fmt.Errorf("cve store: list: %w", err)
	}
	return page, nil
}

// readList reads the page of f with q.
func readList(ctx context.Context, q platformsqlite.Querier, f cve.ListFilter, zeroWire bool) (cve.ListPage, error) {
	var latest int64
	if err := q.QueryRowContext(ctx, latestOKQueryOrZero).Scan(&latest); err != nil {
		return cve.ListPage{}, fmt.Errorf("latest scan: %w", err)
	}

	var cond string
	var args []any
	switch f.State {
	case cve.FilterOpen:
		cond = stateOpenCond
	case cve.FilterNew:
		cond, args = stateNewCond, append(args, latest)
	case cve.FilterIgnored:
		cond = stateIgnoredCond
	}
	if f.ProjectID != 0 {
		cond, args = cond+projectCond, append(args, f.ProjectID)
	}
	zwFilter := zeroWire && f.ZeroWire

	page := cve.ListPage{Findings: []cve.FindingView{}}
	totalQuery := totalPrefix + cond
	if zeroWire {
		totalQuery = totalZWPrefix + cond
	}
	var count int
	if err := q.QueryRowContext(ctx, totalQuery, args...).Scan(&count, &page.ZeroWireMatch); err != nil {
		return cve.ListPage{}, fmt.Errorf("total: %w", err)
	}
	page.Total = count
	if zwFilter {
		page.Total = page.ZeroWireMatch
	}

	pageCond := cond
	if zwFilter {
		pageCond += inZeroWireCond
	}
	outer := pageOuterHead + noMarkColumns
	join := ""
	if zeroWire {
		outer, join = pageOuterHead+markColumns, markJoin
	}
	query := outer + pageOuterFrom + pageInnerPrefix + pageCond + pageInnerSuffix + pageOuterJoin + join + pageOuterOrder
	pageArgs := append(append([]any{latest}, args...), cve.ListPageSize, f.Offset)
	findings, err := readViews(ctx, q, query, pageArgs)
	if err != nil {
		return cve.ListPage{}, fmt.Errorf("page: %w", err)
	}
	page.Findings = findings

	tiles, err := readTiles(ctx, q, latest, f.ProjectID)
	if err != nil {
		return cve.ListPage{}, fmt.Errorf("tiles: %w", err)
	}
	for _, c := range tiles {
		page.Counts.Open += c.Open
		page.Counts.New += c.New
		page.Counts.Ignored += c.Ignored
	}

	if zeroWire {
		var at sql.NullInt64
		if err := q.QueryRowContext(ctx, lastFetchedQuery).Scan(&at); err != nil {
			return cve.ListPage{}, fmt.Errorf("zero wire fetched: %w", err)
		}
		page.ZeroWireFetchedAt = timeOf(at)
	}

	if f.Offset == 0 {
		page.Tiles = tiles
		stack, err := readStack(ctx, q)
		if err != nil {
			return cve.ListPage{}, fmt.Errorf("stack: %w", err)
		}
		page.Stack = &stack
	}
	return page, nil
}

// readViews runs a query of view rows.
func readViews(ctx context.Context, q platformsqlite.Querier, query string, args []any) ([]cve.FindingView, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []cve.FindingView{}
	for rows.Next() {
		var r viewRow
		if err := rows.Scan(r.dest()...); err != nil {
			return nil, err
		}
		v, err := r.view()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// readTiles counts open, New and ignored findings per band, within
// project when it is not 0. Every band has an entry.
func readTiles(ctx context.Context, q platformsqlite.Querier, latest, project int64) (map[cve.Severity]cve.StateCounts, error) {
	query, args := tilesPrefix+tilesSuffix, []any{latest}
	if project != 0 {
		query, args = tilesPrefix+projectCond+tilesSuffix, append(args, project)
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	tiles := map[cve.Severity]cve.StateCounts{cve.Critical: {}, cve.High: {}, cve.Medium: {}, cve.Low: {}}
	for rows.Next() {
		var (
			sev string
			c   cve.StateCounts
		)
		if err := rows.Scan(&sev, &c.Open, &c.New, &c.Ignored); err != nil {
			return nil, err
		}
		if _, ok := tiles[cve.Severity(sev)]; !ok {
			return nil, errors.New("a finding has an unknown severity")
		}
		tiles[cve.Severity(sev)] = c
	}
	return tiles, rows.Err()
}

// readStack reads the stack summary.
func readStack(ctx context.Context, q platformsqlite.Querier) (cve.StackSummary, error) {
	s := cve.StackSummary{NotScanned: []cve.NotScanned{}}
	if err := q.QueryRowContext(ctx, stackCountsQuery).Scan(&s.Projects, &s.Packages); err != nil {
		return cve.StackSummary{}, err
	}
	if err := q.QueryRowContext(ctx, notScannedTotalQuery).Scan(&s.NotScannedTotal); err != nil {
		return cve.StackSummary{}, err
	}
	rows, err := q.QueryContext(ctx, notScannedQuery, maxNotScanned)
	if err != nil {
		return cve.StackSummary{}, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			n   cve.NotScanned
			eco string
			ok  bool
		)
		if err := rows.Scan(&n.ProjectID, &n.Project, &eco, &n.Name); err != nil {
			return cve.StackSummary{}, err
		}
		if n.Ecosystem, ok = stacks.ParseEcosystem(eco); !ok {
			return cve.StackSummary{}, fmt.Errorf("a package of project %d has an unknown ecosystem", n.ProjectID)
		}
		n.Reason = cve.ReasonUnknownVersion
		if n.Ecosystem == stacks.Other {
			n.Reason = cve.ReasonOther
		}
		s.NotScanned = append(s.NotScanned, n)
	}
	return s, rows.Err()
}
