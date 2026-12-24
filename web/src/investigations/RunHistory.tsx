import { useId } from "react";
import { Link } from "react-router";
import type { InvestigationFilter, InvestigationRunSummary } from "../api/types";
import { formatDateTime } from "../cve/format";
import { investigationsPath, originText, statePill, stopText } from "./format";

/** RunHistoryProps feed the history: the newest runs, newest first, and what the address holds. */
export type RunHistoryProps = {
  id: number;
  filter: InvestigationFilter;
  runs: InvestigationRunSummary[];
  /** total counts every run, those left out of runs included. */
  total: number;
  /** shown is the number of the shown run, or null. */
  shown: number | null;
  displayTZ: string;
};

/**
 * RunHistory lists the runs of an investigation, each a link that shows it
 * (ADR 0027 decision 13): what started it, when, its state, and who stopped
 * it or asked to. An investigation with no run shows nothing here.
 */
export function RunHistory({ id, filter, runs, total, shown, displayTZ }: RunHistoryProps) {
  const titleId = useId();
  if (runs.length === 0) {
    return null;
  }
  return (
    <div className="oc-inv-runs">
      <h3 className="sec-h" id={titleId}>
        Run history
      </h3>
      <ul className="list oc-inv-list" aria-labelledby={titleId}>
        {runs.map((run) => {
          const current = run.number === shown;
          const stop = stopText(run);
          return (
            <li key={run.number}>
              <Link
                className={current ? "li li-sel" : "li"}
                to={investigationsPath(id, filter, run.number)}
                aria-current={current ? "true" : undefined}
              >
                <span className="grow small oc-inv-run">
                  <span className="strong">
                    Run <span className="mono">{run.number}</span>
                  </span>{" "}
                  · {originText(run)} ·{" "}
                  <span className="mono">{formatDateTime(run.created_at, displayTZ)}</span> ·{" "}
                  {statePill(run.state).text}
                  {stop !== null && ` · ${stop}`}
                </span>
              </Link>
            </li>
          );
        })}
      </ul>
      {total > 50 && <p className="small muted oc-inv-runs-note">Showing the 50 newest runs</p>}
    </div>
  );
}
