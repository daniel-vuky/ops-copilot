import { useId, useMemo } from "react";
import { Link } from "react-router";
import { errorText } from "../api/client";
import type { InvestigationFilter, InvestigationSummary } from "../api/types";
import { formatDateTime } from "../cve/format";
import { listItems, type useInvestigations } from "./api";
import { displayTitle, investigationsPath, severityPill, sourceName, statePill } from "./format";

/** filterTabs are the filter tabs in display order; All shows no count. */
const filterTabs: { filter: InvestigationFilter; label: string; count: boolean }[] = [
  { filter: "all", label: "All", count: false },
  { filter: "open", label: "Open", count: true },
  { filter: "failed", label: "Failed", count: true },
];

/** InvestigationListProps feed the list: its query and what the address holds. */
export type InvestigationListProps = {
  list: ReturnType<typeof useInvestigations>;
  /** id is the shown investigation, or null. */
  id: number | null;
  filter: InvestigationFilter;
  run: number | null;
  /** named says the address names an investigation, so one column hides the list. */
  named: boolean;
};

/**
 * InvestigationList is the "Queue and history" card (UC-23, ADR 0027
 * decisions 3 and 10). A tab keeps the shown investigation and run; a row
 * keeps the filter and opens the latest run. The tabs stay while the list
 * loads or fails, so another filter can still be picked.
 */
export function InvestigationList({ list, id, filter, run, named }: InvestigationListProps) {
  const titleId = useId();
  const counts = list.data?.pages[0]?.counts;
  const shownRun = id === null ? null : run; // a run belongs to the shown investigation
  return (
    <section
      className={named ? "glass inv-list-narrow" : "glass"}
      aria-labelledby={titleId}
      aria-busy={list.isPending || list.isPlaceholderData ? true : undefined}
    >
      <div className="card-h">
        <h2 className="card-t" id={titleId}>
          Queue and history
        </h2>
        <nav className="tabs" aria-label="Filter investigations">
          {filterTabs.map((t) => (
            <Link
              key={t.filter}
              className="tab"
              to={investigationsPath(id, t.filter, shownRun)}
              aria-current={t.filter === filter ? "page" : undefined}
            >
              {t.label}
              {t.count && counts !== undefined && (
                <>
                  {" "}
                  <span className="mono">{counts[t.filter]}</span>
                </>
              )}
            </Link>
          ))}
        </nav>
      </div>
      <ListBody list={list} id={id} filter={filter} />
    </section>
  );
}

/** ListBody is the rows with "Show more", or why there are none. */
function ListBody({ list, id, filter }: Pick<InvestigationListProps, "list" | "id" | "filter">) {
  const pages = list.data?.pages;
  const items = useMemo(() => listItems(pages ?? []), [pages]);
  const first = pages?.[0];

  if (first === undefined && list.isError) {
    return (
      <div className="state" role="alert">
        <p className="state-title">Could not load the investigations</p>
        <p className="state-body">{errorText(list.error)}</p>
        <button className="btn" type="button" onClick={() => void list.refetch()}>
          Retry
        </button>
      </div>
    );
  }
  // An empty previous list says nothing about the filter that is loading.
  if (first === undefined || (items.length === 0 && list.isPlaceholderData)) {
    return <p className="small muted oc-inv-msg">Loading the investigations…</p>;
  }
  if (items.length === 0) {
    return <p className="small muted oc-inv-msg">No investigation matches this filter.</p>;
  }
  return (
    <>
      <ul className="list oc-inv-list">
        {items.map((item) => (
          <li key={item.id}>
            <Row item={item} displayTZ={first.display_tz} filter={filter} shown={item.id === id} />
          </li>
        ))}
      </ul>
      {list.isFetchNextPageError && (
        <div className="card-f" role="alert">
          <span className="small bad-fg">
            Could not load more investigations: {errorText(list.error)}
          </span>
          <button className="btn btn-sm" type="button" onClick={() => void list.fetchNextPage()}>
            Retry
          </button>
        </div>
      )}
      {list.hasNextPage && !list.isFetchNextPageError && (
        <div className="card-f">
          <button
            className="btn btn-sm"
            type="button"
            disabled={list.isFetchingNextPage}
            onClick={() => void list.fetchNextPage()}
          >
            Show more
          </button>
        </div>
      )}
    </>
  );
}

/** RowProps feed one row of the list. */
type RowProps = {
  item: InvestigationSummary;
  displayTZ: string;
  filter: InvestigationFilter;
  shown: boolean;
};

/**
 * Row links to one investigation. The title and the project name come from
 * alerts and people, so each is isolated: a bidi override in one cannot
 * reorder what is around it.
 */
function Row({ item, displayTZ, filter, shown }: RowProps) {
  const severity = severityPill(item.severity);
  const state = statePill(item.state);
  return (
    <Link
      className={shown ? "li li-sel oc-inv-row" : "li oc-inv-row"}
      to={investigationsPath(item.id, filter, null)}
      aria-current={shown ? "page" : undefined}
    >
      <span className={`${severity.className} oc-inv-sev`}>{severity.text}</span>
      <span className="grow oc-inv-text">
        <span className="strong">
          <span className="mono">#{item.id}</span> · <bdi>{displayTitle(item)}</bdi>
        </span>
        <span className="small muted">
          <bdi>{item.project}</bdi> ·{" "}
          <span className="mono">{formatDateTime(item.opened_at, displayTZ)}</span> ·{" "}
          {sourceName(item.source)}
        </span>
      </span>
      <span className={state.className}>{state.text}</span>
    </Link>
  );
}
