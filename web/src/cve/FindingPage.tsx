import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useRef, useState, type RefObject } from "react";
import { Link, useParams } from "react-router";
import { ApiError, errorText } from "../api/client";
import type { CveFinding, CveFindingChange, CveFindingResponse } from "../api/types";
import { findingQueryKey, useCveFinding, useReopenFinding } from "./api";
import { AdvisoryId } from "./FindingsTable";
import { formatDateTime, parsePathId, severityClass, sourceLabel, stateLabel } from "./format";
import { IgnoreDialog } from "./IgnoreDialog";
import { ZeroWireChip } from "./ZeroWireChip";

/** isNotFound reports whether err is the server's 404. */
function isNotFound(err: unknown): boolean {
  return err instanceof ApiError && err.status === 404;
}

/** FindingNotFound says no finding has the number in the address. */
function FindingNotFound() {
  return (
    <section className="glass">
      <div className="state">
        <p className="state-title">Finding not found</p>
        <p className="state-body">No finding has this number.</p>
        <Link className="link" to="/cve">
          Back to CVE
        </Link>
      </div>
    </section>
  );
}

/**
 * FindingPage is the finding's own page at /cve/findings/:findingId (ADR
 * 0001 §13, ADR 0020 decision 18): every field, the aliases, the OSV link,
 * the Zero Wire chip (ADR 0018 decision 11), the ignore details, and Ignore
 * or Reopen. A number that is not a canonical positive decimal (the rule of
 * the server's path ids) shows "Finding not found" and sends nothing; so
 * does the server's 404. Every string from the server is rendered as text.
 * A successful Retry moves focus to the finding's heading.
 */
export function FindingPage() {
  const { findingId } = useParams();
  const id = parsePathId(findingId);
  const loaded = useCveFinding(id ?? 0, id !== null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const retried = useRef(false);
  const hasData = loaded.data !== undefined;

  useEffect(() => {
    if (hasData && retried.current) {
      retried.current = false;
      headingRef.current?.focus();
    }
  }, [hasData]);

  if (id === null || isNotFound(loaded.error)) {
    return <FindingNotFound />;
  }
  const data = loaded.data;
  if (data === undefined) {
    if (loaded.isError) {
      return (
        <section className="glass">
          <div className="state" role="alert">
            <p className="state-title">Could not load the finding</p>
            <p className="state-body">{errorText(loaded.error)}</p>
            <button
              className="btn"
              type="button"
              onClick={() => {
                retried.current = true;
                void loaded.refetch();
              }}
            >
              Retry
            </button>
          </div>
        </section>
      );
    }
    return (
      <section className="glass" aria-busy="true">
        <p className="small muted oc-doc-msg">Loading the finding…</p>
      </section>
    );
  }
  return <FindingCard key={data.finding.id} data={data} headingRef={headingRef} />;
}

/** FindingCardProps feed the card of a loaded finding. */
type FindingCardProps = {
  data: CveFindingResponse;
  headingRef: RefObject<HTMLHeadingElement | null>;
};

/**
 * FindingCard shows a loaded finding and its action: Ignore (from open or
 * resolved) opens the reason dialog, Reopen (from ignored) acts at once.
 * The action is one button whose label follows the state, so focus stays
 * on it across an ignore or a reopen. Every CVE query is refetched after
 * each write, and the page shows the refetched finding; only when that
 * refetch fails does the write's own answer replace the cached finding.
 */
function FindingCard({ data, headingRef }: FindingCardProps) {
  const f = data.finding;
  const tz = data.display_tz;
  const queryClient = useQueryClient();
  const reopen = useReopenFinding();
  const [ignoring, setIgnoring] = useState(false);
  const [status, setStatus] = useState<string | null>(null);
  const [problem, setProblem] = useState<string | null>(null);
  const actionRef = useRef<HTMLButtonElement>(null);
  const returnFocus = useRef(false);
  const titleId = useId();
  const ignored = f.state === "ignored";
  const pending = reopen.isPending;

  // Focus goes back to the action once the dialog has gone (its cleanup has undone inert).
  useEffect(() => {
    if (!ignoring && returnFocus.current) {
      returnFocus.current = false;
      actionRef.current?.focus();
    }
  }, [ignoring]);

  /** show puts the answer in the cache when the refetch after the write failed; a refetch that succeeded is newer and stays. */
  function show(change: CveFindingChange) {
    const key = findingQueryKey(f.id);
    if (queryClient.getQueryState(key)?.status !== "error") {
      return;
    }
    queryClient.setQueryData<CveFindingResponse>(key, (old) =>
      old === undefined ? old : { ...old, display_tz: change.display_tz, finding: change.finding },
    );
  }

  function act() {
    setStatus(null);
    setProblem(null);
    if (!ignored) {
      returnFocus.current = true;
      setIgnoring(true);
      return;
    }
    if (pending) {
      return;
    }
    reopen.mutate(f.id, {
      onSuccess: (change) => {
        show(change);
        setStatus(`${f.advisory_id} reopened.`);
      },
      onError: (err) => setProblem(`Could not reopen ${f.advisory_id}: ${errorText(err)}`),
    });
  }

  return (
    <div className="oc-cve">
      <section className="glass" aria-labelledby={titleId}>
        <div className="card-h">
          <div className="oc-doc-head">
            <h2 className="card-t oc-cve-title oc-cve-cell" id={titleId} ref={headingRef} tabIndex={-1}>
              {f.advisory_id}
            </h2>
            <span className="small muted mono">finding {f.id}</span>
          </div>
          <button
            ref={actionRef}
            className="btn btn-sm"
            type="button"
            aria-disabled={ignored && pending ? true : undefined}
            onClick={act}
          >
            {ignored ? "Reopen" : "Ignore"}
          </button>
        </div>
        <div className="small oc-cve-status oc-cve-msg" role="status">
          {status !== null && <p>{status}</p>}
        </div>
        {problem !== null && (
          <p className="small bad-fg oc-cve-msg" role="alert">
            {problem}
          </p>
        )}
        <div className="card-b">
          <Fields f={f} displayTZ={tz} />
        </div>
      </section>

      {ignoring && (
        <IgnoreDialog
          findingId={f.id}
          advisoryId={f.advisory_id}
          onIgnored={(change) => {
            show(change);
            setStatus(`${f.advisory_id} ignored.`);
            setIgnoring(false);
          }}
          onCancel={() => setIgnoring(false)}
        />
      )}
    </div>
  );
}

/** Fields are the finding's rows; times are shown in display_tz. */
function Fields({ f, displayTZ }: { f: CveFinding; displayTZ: string }) {
  const pill = stateLabel(f);
  return (
    <dl className="kv">
      <dt>Severity</dt>
      <dd>
        <span className={severityClass(f.severity)}>{f.severity}</span>
      </dd>
      <dt>Advisory</dt>
      <dd>
        <div className="oc-cve-adv">
          <AdvisoryId id={f.advisory_id} />
          <ZeroWireChip mark={f.zero_wire} />
        </div>
      </dd>
      <dt>Aliases</dt>
      <dd className={f.aliases.length === 0 ? undefined : "mono"}>
        {f.aliases.length === 0 ? "None" : f.aliases.join(", ")}
      </dd>
      <dt>Summary</dt>
      <dd>{f.summary !== "" ? f.summary : "—"}</dd>
      <dt>Package</dt>
      <dd className="mono">{f.package}</dd>
      <dt>Ecosystem</dt>
      <dd>{f.ecosystem}</dd>
      <dt>Installed</dt>
      <dd className="mono">
        {f.installed}
        {f.guessed && <div className="small warn-fg oc-cve-sans">From a range</div>}
      </dd>
      <dt>Fixed in</dt>
      <dd className="mono">{f.fixed ?? "—"}</dd>
      <dt>Project</dt>
      <dd>
        <Link className="link" to={`/cve/projects/${f.project_id}`}>
          {f.project}
        </Link>
      </dd>
      <dt>Source</dt>
      <dd>{sourceLabel(f.source)}</dd>
      <dt>First seen</dt>
      <dd className="mono">{formatDateTime(f.first_seen_at, displayTZ)}</dd>
      {f.resolved_at !== null && (
        <>
          <dt>Resolved</dt>
          <dd className="mono">{formatDateTime(f.resolved_at, displayTZ)}</dd>
        </>
      )}
      <dt>State</dt>
      <dd>
        <span className={pill.className}>{pill.text}</span>
      </dd>
      {f.ignored !== null && (
        <>
          <dt>Ignored by</dt>
          <dd>{f.ignored.by}</dd>
          <dt>Ignored on</dt>
          <dd className="mono">{formatDateTime(f.ignored.at, displayTZ)}</dd>
          <dt>Reason</dt>
          <dd>{f.ignored.reason}</dd>
        </>
      )}
    </dl>
  );
}
