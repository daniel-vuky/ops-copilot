import { useEffect, useId, useMemo, useRef, useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { ApiError, errorText } from "../api/client";
import type {
  CveFinding,
  CveFindingsResponse,
  CveListState,
  CveSeverity,
  CveTiles,
  ProjectSummary,
} from "../api/types";
import { useProjects } from "../projects/api";
import { useCveFindings, useReopenFinding, useScanNow } from "./api";
import { FindingsTable } from "./FindingsTable";
import {
  cvePagePath,
  formatDateTime,
  notScannedNote,
  parseProjectId,
  readListFilter,
  scanPill,
  severities,
  zeroWireHeader,
  type ListFilter,
} from "./format";
import { IgnoreDialog } from "./IgnoreDialog";

/** isNotFound reports whether err is the server's 404. */
function isNotFound(err: unknown): boolean {
  return err instanceof ApiError && err.status === 404;
}

/** ProjectNotFound says no project has the number in the address. */
function ProjectNotFound() {
  return (
    <section className="glass">
      <div className="state">
        <p className="state-title">Project not found</p>
        <p className="state-body">No project has this number.</p>
        <Link className="link" to="/cve">
          Back to CVE
        </Link>
      </div>
    </section>
  );
}

/**
 * CvePage is the CVE screen (UC-16, ADR 0020 decision 18, ADR 0018 decision
 * 11) at /cve and at /cve/projects/:projectId, which fixes the project
 * filter (the new-findings notification links there). A project number
 * that is not a canonical positive decimal shows "Project not found" and
 * sends nothing.
 */
export function CvePage() {
  const { projectId } = useParams();
  if (projectId === undefined) {
    return <CveScreen project={null} />;
  }
  const project = parseProjectId(projectId);
  if (project === null) {
    return <ProjectNotFound />;
  }
  return <CveScreen project={project} />;
}

/** plural is n in mono followed by word, with an s unless n is 1. */
function plural(n: number, word: string) {
  return (
    <>
      <span className="mono">{n}</span> {word}
      {n === 1 ? "" : "s"}
    </>
  );
}

/** ScanCard is the header: the scan pill and times, Zero Wire, the stack counts, Edit stacks and Scan now. */
function ScanCard({ first }: { first: CveFindingsResponse }) {
  const tz = first.display_tz;
  const { scan, stack } = first;
  const pill = scanPill(scan);
  const mutation = useScanNow();
  const [problem, setProblem] = useState<string | null>(null);
  // conflict is a 409: its sentence is shown only while that scan is active.
  const [conflict, setConflict] = useState(false);

  function startScan() {
    setProblem(null);
    setConflict(false);
    mutation.mutate(undefined, {
      onError: (err) => {
        if (err instanceof ApiError && err.status === 409) {
          setConflict(true);
        } else {
          setProblem(errorText(err));
        }
      },
    });
  }

  return (
    <section className="glass oc-cve-head" aria-label="Scan">
      <div className="between">
        <div className="row">
          <span className={pill.className}>{pill.text}</span>
          <span>
            {scan.last_at !== null ? (
              <>
                Last OSV scan <span className="mono">{formatDateTime(scan.last_at, tz)}</span>
              </>
            ) : (
              "No OSV scan yet"
            )}
            {scan.next_at !== null && (
              <>
                {" · next "}
                <span className="mono">{formatDateTime(scan.next_at, tz)}</span>
              </>
            )}
          </span>
          <span className="muted small">{zeroWireHeader(first.zero_wire, tz)}</span>
          {stack !== undefined && (
            <span className="muted small">
              {plural(stack.projects, "project")} · {plural(stack.packages, "package")}
            </span>
          )}
        </div>
        <div className="row">
          <Link className="btn btn-sm" to="/projects">
            Edit stacks
          </Link>
          <button
            className="btn btn-sm btn-primary"
            type="button"
            disabled={scan.active || mutation.isPending}
            onClick={startScan}
          >
            Scan now
          </button>
        </div>
      </div>
      <div className="small oc-cve-status" role="status">
        {conflict && scan.active && <p>A scan is already queued or running</p>}
        {problem !== null && <p>{problem}</p>}
      </div>
    </section>
  );
}

/** bandLabels name the bands as the design does. */
const bandLabels: Record<CveSeverity, string> = {
  critical: "Critical",
  high: "High",
  medium: "Medium",
  low: "Low",
};

/** tileTint is a band's tile class and number class when it has open findings. */
function tileTint(band: CveSeverity, open: number): { tile: string; value: string } {
  if (open === 0) {
    return { tile: "", value: "" };
  }
  switch (band) {
    case "critical":
    case "high":
      return { tile: " glass-tint-red", value: " bad-fg" };
    case "medium":
      return { tile: " glass-tint-amber", value: " warn-fg" };
    default:
      return { tile: "", value: "" };
  }
}

/** Tiles are the four severity tiles: open count, with new and ignored when not zero. */
function Tiles({ tiles }: { tiles: CveTiles }) {
  return (
    <div className="kpis">
      {severities.map((band) => {
        const c = tiles[band];
        const tint = tileTint(band, c.open);
        return (
          <div key={band} className={`glass kpi${tint.tile}`}>
            <span className="overline">{bandLabels[band]}</span>
            <span className={`kpi-v${tint.value}`}>{c.open}</span>
            <span className="small muted">
              open
              {c.new > 0 && (
                <>
                  {" · "}
                  <span className="mono">{c.new}</span> new
                </>
              )}
              {c.ignored > 0 && (
                <>
                  {" · "}
                  <span className="mono">{c.ignored}</span> ignored
                </>
              )}
            </span>
          </div>
        );
      })}
    </div>
  );
}

/** stateTabs are the state tabs in display order. */
const stateTabs: { state: CveListState; label: string }[] = [
  { state: "open", label: "Open" },
  { state: "new", label: "New" },
  { state: "ignored", label: "Ignored" },
];

/** CveScreenProps feed the loaded screen: the project filter, or null for all projects. */
type CveScreenProps = { project: number | null };

/**
 * CveScreen loads and shows the list for the project and the query string
 * (?state=, ?zero_wire=1). The header, the note and the tiles come from the
 * first page, so "Show more" keeps them. Ignore opens a dialog; Reopen acts
 * at once. While a scan is active the list is fetched every 5 s.
 */
function CveScreen({ project }: CveScreenProps) {
  const [params] = useSearchParams();
  const filter = readListFilter(params);
  const navigate = useNavigate();
  const list = useCveFindings({ state: filter.state, project, zeroWire: filter.zeroWire });
  const projects = useProjects();
  const reopen = useReopenFinding();
  const [ignoring, setIgnoring] = useState<CveFinding | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const [problem, setProblem] = useState<string | null>(null);
  const focusAfter = useRef<HTMLElement | null>(null);
  const titleRef = useRef<HTMLHeadingElement>(null);
  const titleId = useId();
  const selectId = useId();

  const pages = list.data?.pages;
  const findings = useMemo(() => {
    const seen = new Set<number>();
    const all: CveFinding[] = [];
    for (const p of pages ?? []) {
      for (const f of p.findings) {
        if (!seen.has(f.id)) {
          seen.add(f.id);
          all.push(f);
        }
      }
    }
    return all;
  }, [pages]);

  // Focus goes back once the dialog has gone (its cleanup has undone inert).
  useEffect(() => {
    if (ignoring !== null) {
      return;
    }
    const target = focusAfter.current;
    focusAfter.current = null;
    if (target === null) {
      return;
    }
    if (target.isConnected) {
      target.focus();
    } else {
      titleRef.current?.focus();
    }
  }, [ignoring]);

  if (project !== null && isNotFound(list.error)) {
    return <ProjectNotFound />;
  }
  const first = pages?.[0];
  if (first === undefined) {
    if (list.isError) {
      return (
        <section className="glass">
          <div className="state" role="alert">
            <p className="state-title">Could not load the findings</p>
            <p className="state-body">{errorText(list.error)}</p>
            <button className="btn" type="button" onClick={() => void list.refetch()}>
              Retry
            </button>
          </div>
        </section>
      );
    }
    return (
      <section className="glass" aria-busy="true">
        <p className="small muted oc-cve-msg">Loading the findings…</p>
      </section>
    );
  }

  const tz = first.display_tz;
  const note = first.stack !== undefined ? notScannedNote(first.stack) : null;
  const choices: ProjectSummary[] = (projects.data?.projects ?? []).filter((p) => !p.builtin);
  const known = project === null || choices.some((p) => p.id === project);

  function go(nextProject: number | null, next: ListFilter) {
    void navigate(cvePagePath(nextProject, next));
  }

  function openIgnore(f: CveFinding, button: HTMLButtonElement) {
    setStatus(null);
    setProblem(null);
    focusAfter.current = button;
    setIgnoring(f);
  }

  function doReopen(f: CveFinding) {
    setStatus(null);
    setProblem(null);
    reopen.mutate(f.id, {
      onSuccess: () => {
        setStatus(`${f.advisory_id} reopened.`);
        // The row leaves the Ignored list, so focus goes to the heading.
        titleRef.current?.focus();
      },
      onError: (err) => setProblem(`Could not reopen ${f.advisory_id}: ${errorText(err)}`),
    });
  }

  return (
    <div className="oc-cve">
      <ScanCard first={first} />

      {note !== null && (
        <div className="notice" role="note">
          <strong>{note.title}</strong>
          <span className="small oc-cve-note">{note.lines.join(" ")}</span>
        </div>
      )}

      {first.tiles !== undefined && <Tiles tiles={first.tiles} />}

      <section className="glass" aria-labelledby={titleId} aria-busy={list.isPlaceholderData ? true : undefined}>
        <div className="card-h">
          <h2 className="card-t oc-cve-title" id={titleId} ref={titleRef} tabIndex={-1}>
            Findings
          </h2>
          <div className="row">
            <nav className="tabs" aria-label="Filter by state">
              {stateTabs.map((t) => (
                <Link
                  key={t.state}
                  className="tab"
                  to={cvePagePath(project, { ...filter, state: t.state })}
                  aria-current={filter.state === t.state ? "page" : undefined}
                >
                  {t.label} <span className="mono">{first.counts[t.state]}</span>
                </Link>
              ))}
            </nav>
            <div className="field oc-cve-project">
              <span>
                <label htmlFor={selectId}>Project</label>
              </span>
              <select
                id={selectId}
                className="select oc-cve-select"
                value={project === null ? "" : String(project)}
                onChange={(e) => go(e.target.value === "" ? null : Number(e.target.value), filter)}
              >
                <option value="">All projects</option>
                {choices.map((p) => (
                  <option key={p.id} value={String(p.id)}>
                    {p.name}
                  </option>
                ))}
                {!known && <option value={String(project)}>Project {project}</option>}
              </select>
            </div>
            {first.zero_wire.enabled && (
              <div className="tabs">
                <button
                  className="tab"
                  type="button"
                  aria-pressed={filter.zeroWire}
                  onClick={() => go(project, { ...filter, zeroWire: !filter.zeroWire })}
                >
                  In Zero Wire <span className="mono">{first.zero_wire.match_count}</span>
                </button>
              </div>
            )}
          </div>
        </div>
        <div className="small oc-cve-status oc-cve-msg" role="status">
          {status !== null && <p>{status}</p>}
        </div>
        {problem !== null && (
          <p className="small bad-fg oc-cve-msg" role="alert">
            {problem}
          </p>
        )}
        <FindingsTable
          findings={findings}
          displayTZ={tz}
          state={filter.state}
          zeroWire={filter.zeroWire && first.zero_wire.enabled}
          loading={list.isPlaceholderData}
          busyId={reopen.isPending ? (reopen.variables ?? null) : null}
          onIgnore={openIgnore}
          onReopen={doReopen}
        />
        {list.isFetchNextPageError && (
          <div className="oc-cve-msg" role="alert">
            <p className="small bad-fg">Could not load more findings: {errorText(list.error)}</p>
            <button className="btn btn-sm" type="button" onClick={() => void list.fetchNextPage()}>
              Retry
            </button>
          </div>
        )}
        {list.hasNextPage && !list.isFetchNextPageError && (
          <div className="oc-cve-more">
            <span className="small muted">
              <span className="mono">{findings.length}</span> of <span className="mono">{first.total}</span> shown
            </span>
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
        <div className="card-f">
          <span className="small muted">
            Ignoring a finding asks for a reason. Ignored findings stay out of reports until you reopen them.
          </span>
        </div>
      </section>

      {ignoring !== null && (
        <IgnoreDialog
          findingId={ignoring.id}
          advisoryId={ignoring.advisory_id}
          onIgnored={() => {
            setStatus(`${ignoring.advisory_id} ignored.`);
            focusAfter.current = titleRef.current;
            setIgnoring(null);
          }}
          onCancel={() => setIgnoring(null)}
        />
      )}
    </div>
  );
}
