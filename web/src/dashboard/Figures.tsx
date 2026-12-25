import { Link } from "react-router";
import type { DashboardResponse } from "../api/types";
import { cvePagePath, formatDateTime } from "../cve/format";
import { investigationsPath } from "../investigations/format";
import { formatMB } from "../knowledge/format";
import { newCveFigure } from "./format";

/**
 * Figures are the dashboard's four figures, each a link to its screen (ADR
 * 0031 decisions 5 to 8 and 18).
 */
export function Figures({ data }: { data: DashboardResponse }) {
  const { alerts, runs, documents } = data;
  return (
    <div className="kpis">
      <Link className="glass kpi" to={investigationsPath(null, "all", null)}>
        <span className="overline">Alerts · last 24 h</span>
        <span className="kpi-v">{alerts.newrelic + alerts.azure}</span>
        <span className="small muted">
          <span className="mono">{alerts.newrelic}</span> New Relic ·{" "}
          <span className="mono">{alerts.azure}</span> Azure Monitor
        </span>
      </Link>
      <Link className="glass kpi" to={investigationsPath(null, "open", null)}>
        <span className="overline">Investigating</span>
        <span className="kpi-v">
          {runs.investigating}
          <span className="kpi-u">
            {" "}
            +<span className="mono">{runs.queued}</span> queued
          </span>
        </span>
        <span className="small muted">
          At most <span className="mono">{runs.limit}</span> at a time
        </span>
      </Link>
      <NewCves cves={data.cves} displayTZ={data.display_tz} />
      <Link className="glass kpi" to="/knowledge">
        <span className="overline">Documents</span>
        <span className="kpi-v">{documents.count}</span>
        <span className="small muted">
          <span className="mono">{formatMB(documents.size_bytes)}</span> MB ·{" "}
          <span className="mono">{documents.without_text}</span> without text
        </span>
      </Link>
    </div>
  );
}

/** NewCves is the New CVEs figure, tinted red when a high or critical finding is new. */
function NewCves({ cves, displayTZ }: { cves: DashboardResponse["cves"]; displayTZ: string }) {
  const figure = newCveFigure(cves.new);
  const { last_at: lastAt, failed_at: failedAt } = cves.scan;
  return (
    <Link
      className={figure.urgent ? "glass kpi glass-tint-red" : "glass kpi"}
      to={cvePagePath(null, { state: "new", zeroWire: false })}
    >
      <span className="overline">New CVEs</span>
      <span className={figure.urgent ? "kpi-v bad-fg" : "kpi-v"}>
        {figure.count}
        {figure.band !== null && (
          <span className="kpi-u">
            {" "}
            {figure.band}
            {figure.others.map((o) => (
              <span key={o.band}>
                {" "}
                · <span className="mono">{o.count}</span> {o.band}
              </span>
            ))}
          </span>
        )}
      </span>
      <span className="small muted">
        {lastAt === null ? (
          "Not scanned yet"
        ) : (
          <>
            Scanned <span className="mono">{formatDateTime(lastAt, displayTZ)}</span>
          </>
        )}
        {failedAt !== null && " · last scan failed"}
      </span>
    </Link>
  );
}
