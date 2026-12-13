import { useId } from "react";
import { Link } from "react-router";
import type { ProjectSummary } from "../api/types";

/** The number of skeleton lines shown while the list loads. */
const skeletonLines = 3;

/** ProjectListProps feed the project list card. */
export type ProjectListProps = {
  /** projects is the list, or undefined while it loads or after it failed. */
  projects: ProjectSummary[] | undefined;
  /** loadError is why the list could not be loaded, when it could not. */
  loadError: string | null;
  onRetry: () => void;
  /** selectedId is the id of the project shown in the editor, if any. */
  selectedId: number | null;
  /** onNew opens the new-project form. */
  onNew: () => void;
  /**
   * newCves maps a project id to its number of new CVE findings (GET
   * /api/cve/projects); undefined while it loads or when it failed, and then
   * no count is shown.
   */
  newCves?: ReadonlyMap<number, number>;
  /** newCvesFailed is true when the counts could not be loaded; a quiet line says so under the list. */
  newCvesFailed?: boolean;
};

/** plural is n followed by word, with an s unless n is 1. */
function plural(n: number, word: string) {
  return (
    <>
      <span className="mono">{n}</span> {word}
      {n === 1 ? "" : "s"}
    </>
  );
}

/**
 * ProjectList is the Projects card (ADR 0012 §14): "Unassigned" first (the
 * server's order) with its alert count (ADR 0015 §13), then each project
 * with its New Relic app and resource group counts and, when it has any, its
 * "N new CVE(s)" (ADR 0020 decision 19), and the "New project" button. Each
 * row links to ?project=<id>; names are always rendered as text.
 */
export function ProjectList({
  projects,
  loadError,
  onRetry,
  selectedId,
  onNew,
  newCves,
  newCvesFailed = false,
}: ProjectListProps) {
  const titleId = useId();
  const count = projects?.filter((p) => !p.builtin).length;

  let body;
  if (projects === undefined && loadError !== null) {
    body = (
      <div className="state" role="alert">
        <p className="state-title">Could not load the projects</p>
        <p className="state-body">{loadError}</p>
        <button className="btn" type="button" onClick={onRetry}>
          Retry
        </button>
      </div>
    );
  } else if (projects === undefined) {
    body = (
      <div className="card-b oc-pj-skel" aria-busy="true">
        <span className="sr">Loading the projects…</span>
        {Array.from({ length: skeletonLines }, (_, i) => (
          <span key={i} className="skel oc-skel-line" />
        ))}
      </div>
    );
  } else {
    body = (
      <>
        <ul className="list oc-pj-list">
          {projects.map((p) => {
            const selected = p.id === selectedId;
            const cves = p.builtin ? 0 : (newCves?.get(p.id) ?? 0);
            return (
              <li key={p.id}>
                <Link
                  className={selected ? "li li-sel" : "li"}
                  to={`/projects?project=${p.id}`}
                  aria-current={selected ? "page" : undefined}
                >
                  <span className="grow oc-pj-row">
                    <span className="strong oc-pj-name">{p.name}</span>
                    <span className="small muted">
                      {p.builtin ? (
                        "Alerts that match no project · no repositories"
                      ) : (
                        <>
                          {plural(p.newrelic_app_count, "New Relic app")} ·{" "}
                          {plural(p.resource_group_count, "resource group")}
                        </>
                      )}
                    </span>
                  </span>
                  {p.builtin && <span className="tag">{plural(p.alert_count, "alert")}</span>}
                  {cves > 0 && <span className="tag">{plural(cves, "new CVE")}</span>}
                </Link>
              </li>
            );
          })}
        </ul>
        {newCvesFailed && <p className="small muted oc-doc-msg">New CVE counts could not be loaded.</p>}
      </>
    );
  }

  return (
    <section className="glass" aria-labelledby={titleId}>
      <div className="card-h">
        <h2 className="card-t" id={titleId}>
          Projects
          {count !== undefined && (
            <>
              {" · "}
              <span className="mono">{count}</span>
            </>
          )}
        </h2>
        <button className="btn btn-sm" type="button" onClick={onNew}>
          New project
        </button>
      </div>
      {body}
    </section>
  );
}
