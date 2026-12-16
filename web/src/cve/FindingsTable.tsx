import { Link } from "react-router";
import type { CveFinding, CveListState } from "../api/types";
import { formatDay, osvLink, severityClass, sourceLabel, stateLabel } from "./format";
import { ZeroWireChip } from "./ZeroWireChip";

/** AdvisoryId is a finding's advisory id: a link to OSV in a new tab when the id matches the pattern. */
export function AdvisoryId({ id }: { id: string }) {
  const href = osvLink(id);
  if (href === null) {
    return <span className="mono small oc-cve-cell">{id}</span>;
  }
  return (
    <a className="link mono small oc-cve-cell" href={href} target="_blank" rel="noopener noreferrer">
      {id}
    </a>
  );
}

/** emptyText is what an empty list says for state and the Zero Wire filter. */
function emptyText(state: CveListState, zeroWire: boolean): string {
  if (zeroWire) {
    return "No finding in Zero Wire matches these filters.";
  }
  switch (state) {
    case "new":
      return "No new findings.";
    case "ignored":
      return "No ignored findings.";
    default:
      return "No open findings.";
  }
}

/** FindingsTableProps feed the findings table. */
export type FindingsTableProps = {
  findings: CveFinding[];
  displayTZ: string;
  state: CveListState;
  zeroWire: boolean;
  /** loading is true while the rows are a previous filter's, shown until this one's answer arrives. */
  loading?: boolean;
  /** busyId is the finding whose reopen is in flight, if any. */
  busyId: number | null;
  /** onIgnore opens the ignore dialog for f; button is the control to give focus back to. */
  onIgnore: (f: CveFinding, button: HTMLButtonElement) => void;
  /** onReopen reopens f at once. */
  onReopen: (f: CveFinding) => void;
};

/**
 * FindingsTable is the design's findings table (design/ui/Cve.dc.html, ADR
 * 0020 decision 18): severity, advisory with its OSV link, Zero Wire chip
 * and summary (linking to the finding's own page), package and ecosystem,
 * installed version ("From a range" when guessed), fixed-in version ("—"
 * when none), project and source, first seen, state, and Ignore or Reopen.
 * Every string from the server is rendered as text.
 */
export function FindingsTable({
  findings,
  displayTZ,
  state,
  zeroWire,
  loading = false,
  busyId,
  onIgnore,
  onReopen,
}: FindingsTableProps) {
  return (
    <div className="scroll-x">
      <table className="tbl">
        <thead>
          <tr>
            <th scope="col">Severity</th>
            <th scope="col">Advisory</th>
            <th scope="col">Package</th>
            <th scope="col">Installed</th>
            <th scope="col">Fixed in</th>
            <th scope="col">Project and source</th>
            <th scope="col">First seen</th>
            <th scope="col">State</th>
            <th scope="col">
              <span className="sr">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {findings.length === 0 && (
            <tr>
              <td colSpan={9} className="small muted">
                {loading ? "Loading the findings…" : emptyText(state, zeroWire)}
              </td>
            </tr>
          )}
          {findings.map((f) => {
            const pill = stateLabel(f);
            const ignored = f.state === "ignored";
            return (
              <tr key={f.id}>
                <td>
                  <span className={severityClass(f.severity)}>{f.severity}</span>
                </td>
                <td>
                  <div className="oc-cve-adv">
                    <AdvisoryId id={f.advisory_id} />
                    <ZeroWireChip mark={f.zero_wire} />
                  </div>
                  <div className="small muted">
                    <Link className="oc-cve-sum" to={`/cve/findings/${f.id}`}>
                      {f.summary !== "" ? f.summary : "Finding details"}
                    </Link>
                  </div>
                </td>
                <td>
                  <span className="mono small oc-cve-cell">{f.package}</span>
                  <div className="small muted">{f.ecosystem}</div>
                </td>
                <td className="mono small oc-cve-cell">
                  {f.installed}
                  {f.guessed && <div className="small warn-fg oc-cve-sans">From a range</div>}
                </td>
                <td className="mono small oc-cve-cell">{f.fixed ?? "—"}</td>
                <td>
                  <span className="tag oc-cve-tag">{f.project}</span>
                  <div className="small muted oc-cve-cell">{sourceLabel(f.source)}</div>
                </td>
                <td className="mono small oc-cve-day">{formatDay(f.first_seen_at, displayTZ)}</td>
                <td>
                  <span className={pill.className}>{pill.text}</span>
                </td>
                <td className="r">
                  {ignored ? (
                    <button
                      className="btn btn-sm btn-ghost"
                      type="button"
                      aria-label={`Reopen ${f.advisory_id}`}
                      disabled={busyId === f.id}
                      onClick={() => onReopen(f)}
                    >
                      Reopen
                    </button>
                  ) : (
                    <button
                      className="btn btn-sm btn-ghost"
                      type="button"
                      aria-label={`Ignore ${f.advisory_id}`}
                      onClick={(e) => onIgnore(f, e.currentTarget)}
                    >
                      Ignore
                    </button>
                  )}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
