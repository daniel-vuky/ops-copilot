import { useId, useState, type ReactNode, type RefObject } from "react";
import { Link } from "react-router";
import type { DashboardAlert, DashboardFinding, DashboardResponse } from "../api/types";
import { formatDateTime, sourceLabel, stateLabel } from "../cve/format";
import {
  displayTitle,
  investigationsPath,
  severityPill,
  sourceName,
  statePill,
  type Pill,
} from "../investigations/format";
import { alertNote, alertRows, findingRows, mergeActivity, type ActivityRow } from "./format";

/** ActivityFilter is which rows Recent activity shows. */
type ActivityFilter = "all" | "alerts" | "cve";

/** filterTabs are the filter's buttons in display order, each with what an empty table says. */
const filterTabs: { filter: ActivityFilter; label: string; empty: string }[] = [
  { filter: "all", label: "All", empty: "No alerts or findings yet." },
  { filter: "alerts", label: "Alerts", empty: "No alerts yet." },
  { filter: "cve", label: "CVE", empty: "No CVE findings yet." },
];

/** rowsOf are the rows filter shows, from the answer already here. */
function rowsOf(
  { alerts, findings }: DashboardResponse["activity"],
  filter: ActivityFilter,
): ActivityRow[] {
  switch (filter) {
    case "alerts":
      return alertRows(alerts);
    case "cve":
      return findingRows(findings);
    default:
      return mergeActivity(alerts, findings);
  }
}

/** ActivityProps feed Recent activity. */
export type ActivityProps = {
  data: DashboardResponse;
  /** headingRef is the card's title, which takes the focus after a Retry. */
  headingRef: RefObject<HTMLHeadingElement | null>;
};

/**
 * Activity is "Recent activity": the newest alert events and CVE findings
 * (ADR 0031 decisions 9 and 18). The filter needs no request. Titles, project
 * names and packages come from alerts and people, so each is text, isolated:
 * a bidi override in one cannot reorder what is around it.
 */
export function Activity({ data, headingRef }: ActivityProps) {
  const titleId = useId();
  const [filter, setFilter] = useState<ActivityFilter>("all");
  const rows = rowsOf(data.activity, filter);
  return (
    <section className="glass" aria-labelledby={titleId}>
      <div className="card-h">
        <h2 className="card-t oc-dash-title" id={titleId} ref={headingRef} tabIndex={-1}>
          Recent activity
        </h2>
        <div className="tabs" role="group" aria-label="Filter activity">
          {filterTabs.map((t) => (
            <button
              key={t.filter}
              className="tab"
              type="button"
              aria-pressed={t.filter === filter}
              onClick={() => setFilter(t.filter)}
            >
              {t.label}
            </button>
          ))}
        </div>
      </div>
      <div className="scroll-x">
        <table className="tbl">
          <thead>
            <tr>
              <th scope="col">Time</th>
              <th scope="col">Severity</th>
              <th scope="col">Event</th>
              <th scope="col">Project</th>
              <th scope="col">State</th>
            </tr>
          </thead>
          <tbody>
            {rows.length === 0 && (
              <tr>
                <td colSpan={5} className="small muted">
                  {filterTabs.find((t) => t.filter === filter)?.empty}
                </td>
              </tr>
            )}
            {rows.map((row) =>
              row.kind === "alert" ? (
                <AlertRow
                  key={`alert-${row.alert.event_id}`}
                  alert={row.alert}
                  budgetTurns={data.budget.turns}
                  displayTZ={data.display_tz}
                />
              ) : (
                <FindingRow
                  key={`finding-${row.finding.finding_id}`}
                  finding={row.finding}
                  displayTZ={data.display_tz}
                />
              ),
            )}
          </tbody>
        </table>
      </div>
    </section>
  );
}

/** AlertRow is a firing alert event, linked to its investigation. */
function AlertRow({
  alert,
  budgetTurns,
  displayTZ,
}: {
  alert: DashboardAlert;
  budgetTurns: number;
  displayTZ: string;
}) {
  const title = <bdi>{displayTitle(alert)}</bdi>;
  return (
    <Row
      time={formatDateTime(alert.at, displayTZ)}
      severity={alert.severity}
      to={investigationsPath(alert.investigation_id, "all", null)}
      title={
        alert.first ? (
          <>
            #{alert.investigation_id} · {title}
          </>
        ) : (
          title
        )
      }
      source={sourceName(alert.source)}
      project={alert.project}
      state={statePill(alert.state)}
      note={alertNote(alert, budgetTurns)}
    />
  );
}

/** FindingRow is a CVE finding, linked to its own page. */
function FindingRow({ finding, displayTZ }: { finding: DashboardFinding; displayTZ: string }) {
  return (
    <Row
      time={formatDateTime(finding.at, displayTZ)}
      severity={finding.severity}
      to={`/cve/findings/${finding.finding_id}`}
      title={
        <>
          <bdi>{finding.advisory_id}</bdi> in <bdi>{finding.package}</bdi>{" "}
          <bdi>{finding.installed}</bdi>
        </>
      }
      source={`OSV · ${sourceLabel(finding.source)}`}
      project={finding.project}
      state={stateLabel(finding)}
      note={finding.fixed === null ? null : `Fixed in ${finding.fixed}`}
    />
  );
}

/** RowProps are the cells of one row. */
type RowProps = {
  time: string;
  severity: string;
  to: string;
  title: ReactNode;
  source: string;
  project: string;
  state: Pill;
  note: string | null;
};

/** Row is one row of the table, whichever its kind. */
function Row({ time, severity, to, title, source, project, state, note }: RowProps) {
  const sev = severityPill(severity);
  return (
    <tr>
      <td className="mono small oc-dash-time">{time}</td>
      <td>
        <span className={sev.className}>{sev.text}</span>
      </td>
      <td className="oc-dash-event">
        <Link className="link" to={to}>
          {title}
        </Link>
        <div className="small muted">{source}</div>
      </td>
      <td className="oc-dash-project">
        <span className="tag oc-dash-tag">{project}</span>
      </td>
      <td className="oc-dash-state">
        <span className={state.className}>{state.text}</span>
        {note !== null && <div className="small muted">{note}</div>}
      </td>
    </tr>
  );
}
