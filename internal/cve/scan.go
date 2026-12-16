package cve

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// getWorkers is how many advisories are read at once (ADR 0020 decision
// 5). The OSV adapter limits itself to the same number.
const getWorkers = 4

// errAdvisoryPanic replaces a panic in the Advisories port (Query or
// Get): a fixed phrase, since the panic value may hold OSV data.
var errAdvisoryPanic = errors.New("cve: advisory read panicked")

// errQueryAnswer reports an Advisories.Query answer with a result count
// other than the query count.
var errQueryAnswer = errors.New("cve: osv query: bad answer")

// attempt is one run of the scan handler (ADR 0020 decision 3).
type attempt struct {
	s     *Service
	jobID int64
	start time.Time
	log   scanLog
	// feed is a good fetch whose Zero Wire line is not written yet;
	// fetchedAt and fetchDur are its time and duration.
	feed      *FeedResult
	fetchedAt time.Time
	fetchDur  time.Duration
}

// scan is the cve.scan handler (ADR 0020 decision 3, ADR 0018 decisions
// 4, 8 and 12). Delivery is at least once (ADR 0006 §1): an attempt whose
// job already has an ok row stores only the fetched briefings. Every exit
// writes the scan line and, when a good fetch is still unlogged, its Zero
// Wire line with outcome not_stored. Error texts are fixed phrases.
func (s *Service) scan(ctx context.Context, job jobs.Job) error {
	a := &attempt{s: s, jobID: job.ID, start: s.clock.Now(), log: scanLog{outcome: outcomeStore}}
	defer func() {
		if a.feed != nil {
			s.logZeroWire(zwLog{outcome: zwNotStored, kept: a.feed.Kept, dropped: a.feed.Dropped, pairs: a.feed.Pairs, dur: a.fetchDur})
		}
		s.logScan(a.log, s.clock.Now().Sub(a.start))
	}()
	return a.run(ctx)
}

// run runs the steps of ADR 0020 decision 3 in order, setting the log's
// outcome for the step it is in.
func (a *attempt) run(ctx context.Context) error {
	s := a.s
	// 3.1: the feed, before anything else and outside any Write.
	if s.zeroWire {
		a.fetch(ctx)
	}

	// 3.2: an earlier attempt that committed its results.
	a.log.outcome = outcomeStore
	row, found, err := s.repo.ScanRow(ctx, a.jobID)
	if err != nil {
		return fmt.Errorf("cve: read scan row: %w", err)
	}
	if found && row.Outcome == OutcomeOK {
		a.log.outcome = outcomeDoneBefore
		a.storeBriefings(ctx)
		return nil
	}

	// 3.3: the inputs.
	in, err := s.readInputs(ctx)
	if err != nil {
		if errors.Is(err, ErrTooManyPackages) {
			a.log.outcome = outcomeTooMany
			return jobs.Permanent(err)
		}
		return fmt.Errorf("cve: read stacks: %w", err)
	}
	a.log.projects, a.log.queries = in.projects, len(in.queries)

	// 3.4: OSV.
	a.log.outcome = outcomeOSV
	results, advs, err := s.queryOSV(ctx, in)
	if err != nil {
		switch {
		case errors.Is(err, ErrTooManyAdvisories):
			a.log.outcome = outcomeTooMany
			return jobs.Permanent(err)
		case errors.Is(err, ErrAnswerTooLarge):
			return jobs.Permanent(err)
		}
		return err
	}
	a.log.advisories = len(advs)

	// 3.5: the findings.
	a.log.outcome = outcomeTooMany
	cands, err := s.buildCandidates(in, results, advs)
	if err != nil {
		return jobs.Permanent(err)
	}
	a.log.findings = len(cands)

	// 3.6: the results Write.
	a.log.outcome = outcomeStore
	if err := a.writeResults(ctx, in, len(advs), cands); err != nil {
		return err
	}
	a.log.outcome = outcomeOK

	// 3.7: the briefings Write.
	a.storeBriefings(ctx)
	return nil
}

// fetch reads the Zero Wire feed (ADR 0018 decision 4). A failure is
// logged at once and never fails the scan; a good result is kept for the
// briefings Write.
func (a *attempt) fetch(ctx context.Context) {
	s := a.s
	start := s.clock.Now()
	res, err := s.fetchFeed(ctx)
	a.fetchedAt = s.clock.Now()
	a.fetchDur = a.fetchedAt.Sub(start)
	if err == nil {
		a.feed = &res
		return
	}
	z := zwLog{outcome: zwNetwork, class: zwOther, dur: a.fetchDur}
	var fe *FeedError
	if errors.As(err, &fe) && fe != nil {
		z.outcome, z.class, z.kept, z.dropped, z.pairs = fe.Outcome, fe.Class, fe.Kept, fe.Dropped, fe.Pairs
	}
	s.logZeroWire(z)
}

// storeBriefings replaces the stored briefings with a good fetch's in a
// Write of its own and logs the Zero Wire line (ADR 0018 decisions 8 and
// 12). A failure is logged with outcome store and leaves the old rows: the
// Write's fn returns ReplaceBriefings' error, so its deletes roll back.
func (a *attempt) storeBriefings(ctx context.Context) {
	if a.feed == nil {
		return
	}
	s, feed := a.s, a.feed
	a.feed = nil
	outcome := zwOK
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		return s.repo.ReplaceBriefings(ctx, feed.Briefings, a.fetchedAt)
	})
	if err != nil {
		outcome = zwStore
	}
	s.logZeroWire(zwLog{outcome: outcome, kept: feed.Kept, dropped: feed.Dropped, pairs: feed.Pairs, dur: a.fetchDur})
}

// scanInputs are a scan's distinct queries and, per project and package,
// the entries they came from (ADR 0020 decision 3.3).
type scanInputs struct {
	// queries are the distinct queries in the order first streamed;
	// index finds one.
	queries []Query
	index   map[Query]int
	// groups are each project's queried entries of one package, in the
	// order first streamed.
	groups []entryGroup
	// projects counts the projects with a queried entry; packages the
	// distinct (project, ecosystem, name, version) queried.
	projects int
	packages int
}

// entryGroup is one project's queried entries of one package.
type entryGroup struct {
	projectID int64
	key       PackageKey
	entries   []stacks.ScanPackage
}

// groupKey names an entryGroup.
type groupKey struct {
	projectID int64
	key       PackageKey
}

// projectVersion is one queried package version of one project.
type projectVersion struct {
	projectID int64
	q         Query
}

// readInputs streams the stacks (ADR 0020 decision 3.3): Other entries and
// unknown versions are left out, every other version is queried as
// stored, and the 100,001st distinct query fails with ErrTooManyPackages.
func (s *Service) readInputs(ctx context.Context) (*scanInputs, error) {
	in := &scanInputs{index: map[Query]int{}}
	groups := map[groupKey]int{}
	versions := map[projectVersion]bool{}
	projects := map[int64]bool{}
	err := s.stacks.ScanPackages(ctx, func(p stacks.ScanPackage) error {
		if !p.Ecosystem.Scanned() || p.Version == "" {
			return nil
		}
		q := Query{Ecosystem: p.Ecosystem, Name: p.Name, Version: p.Version}
		if _, ok := in.index[q]; !ok {
			if len(in.queries) == MaxQueries {
				return ErrTooManyPackages
			}
			in.index[q] = len(in.queries)
			in.queries = append(in.queries, q)
		}
		gk := groupKey{p.ProjectID, keyOf(q)}
		gi, ok := groups[gk]
		if !ok {
			gi = len(in.groups)
			groups[gk] = gi
			in.groups = append(in.groups, entryGroup{projectID: p.ProjectID, key: gk.key})
		}
		in.groups[gi].entries = append(in.groups[gi].entries, p)
		versions[projectVersion{p.ProjectID, q}] = true
		projects[p.ProjectID] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	in.projects, in.packages = len(projects), len(versions)
	return in, nil
}

// keyOf returns the package of q.
func keyOf(q Query) PackageKey {
	return PackageKey{Ecosystem: q.Ecosystem, Name: stacks.Normalize(q.Ecosystem, q.Name)}
}

// advisoryPackage is one (advisory, package) pair.
type advisoryPackage struct {
	id  string
	key PackageKey
}

// queryOSV sends every query and reads each distinct advisory once, with
// the packages whose queries returned it (ADR 0020 decisions 3.4, 4 and
// 6). It returns, per query, the ids OSV returned, and the advisories
// kept (a withdrawn one is left out). Past MaxPairs pairs, MaxAdvisories
// advisories or MaxFixedEvents fixed events it fails with
// ErrTooManyAdvisories. With no query it calls nothing.
func (s *Service) queryOSV(ctx context.Context, in *scanInputs) ([][]string, map[string]Advisory, error) {
	if len(in.queries) == 0 {
		return nil, map[string]Advisory{}, nil
	}
	results, err := s.queryAdvisories(ctx, in.queries)
	if err != nil {
		return nil, nil, fmt.Errorf("cve: query advisories: %w", err)
	}
	if len(results) != len(in.queries) {
		return nil, nil, errQueryAnswer
	}
	pairs := 0
	pkgs := map[string][]PackageKey{}
	seen := map[advisoryPackage]bool{}
	for qi, ids := range results {
		pairs += len(ids)
		if pairs > MaxPairs {
			return nil, nil, ErrTooManyAdvisories
		}
		key := keyOf(in.queries[qi])
		for _, id := range ids {
			if !ValidID(id) || seen[advisoryPackage{id, key}] {
				continue
			}
			seen[advisoryPackage{id, key}] = true
			if _, ok := pkgs[id]; !ok && len(pkgs) == MaxAdvisories {
				return nil, nil, ErrTooManyAdvisories
			}
			pkgs[id] = append(pkgs[id], key)
		}
	}
	ids := slices.Sorted(maps.Keys(pkgs))
	advs, err := s.readAdvisories(ctx, ids, pkgs)
	if err != nil {
		return nil, nil, err
	}
	return results, advs, nil
}

// readAdvisories reads ids with a fixed pool of getWorkers goroutines
// (ADR 0020 decision 5). The first error cancels the reads in flight and
// stops the rest; a panic in the port becomes an error; every worker has
// exited when it returns. A withdrawn advisory is left out. Past
// MaxFixedEvents fixed events in all it fails with ErrTooManyAdvisories.
func (s *Service) readAdvisories(ctx context.Context, ids []string, pkgs map[string][]PackageKey) (map[string]Advisory, error) {
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		mu    sync.Mutex
		out   = make(map[string]Advisory, len(ids))
		fixed int
		first error
	)
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if first == nil {
			first = err
			cancel()
		}
	}
	keep := func(id string, adv Advisory) {
		n := 0
		for _, d := range adv.Packages {
			n += len(d.Fixed)
		}
		mu.Lock()
		fixed += n
		over := fixed > MaxFixedEvents
		if !over {
			out[id] = adv
		}
		mu.Unlock()
		if over {
			fail(ErrTooManyAdvisories)
		}
	}

	work := make(chan string)
	var wg sync.WaitGroup
	for range getWorkers {
		wg.Go(func() {
			for id := range work {
				if wctx.Err() != nil {
					continue
				}
				adv, ok, err := s.getAdvisory(wctx, id, pkgs[id])
				switch {
				case err != nil:
					fail(fmt.Errorf("cve: read advisory: %w", err))
				case ok:
					keep(id, adv)
				}
			}
		})
	}
send:
	for _, id := range ids {
		select {
		case work <- id:
		case <-wctx.Done():
			break send
		}
	}
	close(work)
	wg.Wait()

	if first != nil {
		return nil, first
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("cve: read advisories: %w", err)
	}
	return out, nil
}

// errFeedPanic replaces a panic in the Briefings port. It is not a
// *FeedError, so the fetch is logged as network/other and the scan goes on
// (ADR 0018 decision 4).
var errFeedPanic = errors.New("cve: feed fetch panicked")

// fetchFeed calls Briefings.Fetch, turning a panic into errFeedPanic.
func (s *Service) fetchFeed(ctx context.Context) (res FeedResult, err error) {
	defer func() {
		if recover() != nil {
			res, err = FeedResult{}, errFeedPanic
		}
	}()
	return s.briefings.Fetch(ctx)
}

// queryAdvisories calls Advisories.Query, turning a panic into
// errAdvisoryPanic (retryable, outcome osv).
func (s *Service) queryAdvisories(ctx context.Context, qs []Query) (results [][]string, err error) {
	defer func() {
		if recover() != nil {
			results, err = nil, errAdvisoryPanic
		}
	}()
	return s.advisories.Query(ctx, qs)
}

// getAdvisory calls Advisories.Get, turning a panic into errAdvisoryPanic.
func (s *Service) getAdvisory(ctx context.Context, id string, pkgs []PackageKey) (adv Advisory, ok bool, err error) {
	defer func() {
		if recover() != nil {
			adv, ok, err = Advisory{}, false, errAdvisoryPanic
		}
	}()
	return s.advisories.Get(ctx, id, pkgs)
}

// scoreKey caches an advisory's score for one package.
type scoreKey = advisoryPackage

type score struct {
	value  float64
	scored bool
}

// memberVersion is one version a member was returned for.
type memberVersion struct {
	id      string
	version string
}

// buildCandidates builds every project's findings in memory (ADR 0020
// decisions 7–10): per project and package, the kept advisories its
// queried versions returned, as members grouped by BuildCandidates. Past
// MaxFindings it fails with ErrTooManyFindings.
func (s *Service) buildCandidates(in *scanInputs, results [][]string, advs map[string]Advisory) ([]Candidate, error) {
	scores := map[scoreKey]score{}
	var out []Candidate
	for _, g := range in.groups {
		idx := map[string]int{}
		seen := map[memberVersion]bool{}
		var members []Member
		for _, e := range g.entries {
			qi, ok := in.index[Query{Ecosystem: e.Ecosystem, Name: e.Name, Version: e.Version}]
			if !ok || qi >= len(results) {
				continue
			}
			for _, id := range results[qi] {
				adv, ok := advs[id]
				if !ok {
					continue
				}
				mi, ok := idx[id]
				if !ok {
					det := adv.Packages[g.key]
					sk := scoreKey{id, g.key}
					sc, cached := scores[sk]
					if !cached {
						sc.value, sc.scored = AdvisoryScore(det.Vectors, s.scorer)
						scores[sk] = sc
					}
					mi = len(members)
					idx[id] = mi
					members = append(members, Member{
						ID: id, Summary: adv.Summary, Aliases: adv.Aliases,
						Score: sc.value, Scored: sc.scored, Fixed: det.Fixed,
					})
				}
				if mv := (memberVersion{id, e.Version}); !seen[mv] {
					seen[mv] = true
					members[mi].Versions = append(members[mi].Versions, e.Version)
				}
			}
		}
		if len(members) == 0 {
			continue
		}
		out = append(out, BuildCandidates(g.projectID, g.key, g.entries, members)...)
		if len(out) > MaxFindings {
			return nil, ErrTooManyFindings
		}
	}
	return out, nil
}

// writeResults is the results Write (ADR 0020 decision 11): the ok scan
// row, the findings reconciled against the rows stored now, and one Queue
// per project with a finding that became New. Any error returns from fn,
// so nothing of the scan is kept. The scan's time is the clock when the
// Write starts.
func (a *attempt) writeResults(ctx context.Context, in *scanInputs, advisories int, cands []Candidate) error {
	s := a.s
	var newCount, resolved, notified int
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		at := s.clock.Now()
		projects, packages, zero, zero2 := in.projects, in.packages, 0, 0
		scanID, err := s.repo.InsertScan(ctx, ScanRow{
			JobID: a.jobID, StartedAt: a.start, FinishedAt: at, Outcome: OutcomeOK,
			Projects: &projects, Packages: &packages, Advisories: &advisories, NewCount: &zero, ResolvedCount: &zero2,
		})
		if err != nil {
			return fmt.Errorf("cve: insert scan: %w", err)
		}
		stored, err := s.repo.StoredFindings(ctx)
		if err != nil {
			return fmt.Errorf("cve: read findings: %w", err)
		}
		ch := Reconcile(stored, cands, scanID)
		if err := s.repo.Apply(ctx, scanID, at, ch); err != nil {
			return fmt.Errorf("cve: apply findings: %w", err)
		}
		ids := slices.Sorted(maps.Keys(ch.New))
		n := 0
		for _, pid := range ids {
			name, rcpts, err := s.projects.NameAndRecipients(ctx, pid)
			if err != nil {
				return fmt.Errorf("cve: read project: %w", err)
			}
			if _, err := s.notifier.Queue(ctx, NotificationFor(pid, name, ch.New[pid], s.filter), rcpts); err != nil {
				return fmt.Errorf("cve: queue notification: %w", err)
			}
			n++
		}
		newCount, resolved, notified = 0, len(ch.Resolve), n
		for _, counts := range ch.New {
			for _, c := range counts {
				newCount += c
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	a.log.newCount, a.log.resolved, a.log.notified = newCount, resolved, notified
	return nil
}
