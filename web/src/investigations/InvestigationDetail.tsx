import { useEffect, useId, useRef, useState, type ReactNode, type RefObject } from "react";
import { Link } from "react-router";
import { ApiError, errorText } from "../api/client";
import type { InvestigationDetailResponse, InvestigationFilter } from "../api/types";
import { formatDateTime } from "../cve/format";
import { Actions } from "./Actions";
import { detailPollMs, useInvestigation } from "./api";
import { DeliveryPanel } from "./DeliveryPanel";
import { displayTitle, investigationsPath, severityPill, sourceName, statePill } from "./format";
import { RunHistory } from "./RunHistory";
import { RunReport } from "./RunReport";

/** InvestigationDetailProps name the shown investigation, its run (null: the latest) and the list's filter. */
export type InvestigationDetailProps = {
  id: number;
  run: number | null;
  filter: InvestigationFilter;
};

/** Answer is an answer about the investigation and when it arrived. */
type Answer = { data: InvestigationDetailResponse; at: number };

/** isNotFound reports whether err is the server's 404. */
function isNotFound(err: unknown): boolean {
  return err instanceof ApiError && err.status === 404;
}

/** changeText says what became of the latest run between two answers, or is null when nothing did. */
function changeText(
  before: InvestigationDetailResponse,
  after: InvestigationDetailResponse,
): string | null {
  const { latest_run: run, state } = after.investigation;
  const same = run === before.investigation.latest_run && state === before.investigation.state;
  return same || run === null || state === null ? null : `Run ${run} is now ${state}`;
}

/**
 * InvestigationDetail is one investigation (ADR 0027 decisions 10-13, 16 and
 * 17, ADR 0030 decisions 8 and 9): its header, Stop or Run again, Resend
 * report, the run history and the shown run, then, in a card of its own, the
 * delivery of that run's report. The page renders it with the investigation's
 * id as key, so nothing here passes to another one. The header, Stop or Run
 * again and the history show the newest answer whichever run it was asked
 * for, so they stay, with the focus in them, while another run loads. Resend
 * report needs the shown run, so it waits for that one. A change of the
 * latest run between two answers is announced politely. A successful Retry
 * moves focus to the title.
 */
export function InvestigationDetail({ id, run, filter }: InvestigationDetailProps) {
  const loaded = useInvestigation(id, run, true);
  const { data, dataUpdatedAt } = loaded;
  const [newest, setNewest] = useState<Answer | null>(null);
  const [announcement, setAnnouncement] = useState("");
  const headingRef = useRef<HTMLHeadingElement>(null);
  const retried = useRef(false);
  const hasData = data !== undefined;

  // Going back to a run seen before first gives its cached answer, which may
  // be older than the newest one: that is no change of the latest run.
  if (
    data !== undefined &&
    (newest === null ||
      dataUpdatedAt > newest.at ||
      (dataUpdatedAt === newest.at && data !== newest.data))
  ) {
    setNewest({ data, at: dataUpdatedAt });
    const change = newest === null ? null : changeText(newest.data, data);
    if (change !== null) {
      setAnnouncement(change);
    }
  }

  useEffect(() => {
    if (hasData && retried.current) {
      retried.current = false;
      if (document.activeElement === null || document.activeElement === document.body) {
        headingRef.current?.focus();
      }
    }
  }, [hasData]);

  if (isNotFound(loaded.error)) {
    return <NotFoundCard filter={filter} />;
  }
  const failure =
    data === undefined && loaded.isError ? (
      <div className="state" role="alert">
        <p className="state-title">
          {newest === null ? "Could not load the investigation" : "Could not load the run"}
        </p>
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
    ) : null;
  if (newest === null) {
    return (
      <section className="glass glass-strong" aria-busy={failure === null ? true : undefined}>
        {failure ?? <p className="small muted oc-inv-msg">Loading the investigation…</p>}
      </section>
    );
  }
  const shown = newest.data;
  const shownRun = run ?? shown.investigation.latest_run;
  const loadedRun = data?.run?.number ?? null;
  return (
    <>
      <DetailCard
        detail={shown}
        shownRun={shownRun}
        resendRun={loadedRun === shown.resend_run ? loadedRun : null}
        headingRef={headingRef}
        announcement={announcement}
      >
        {hasData && loaded.isError && (
          <p className="small muted oc-inv-msg">
            {detailPollMs(data, loaded.error) === false
              ? "Could not refresh."
              : "Could not refresh; retrying."}
          </p>
        )}
        <RunHistory
          id={id}
          filter={filter}
          runs={shown.runs}
          total={shown.runs_total}
          shown={shownRun}
          displayTZ={shown.display_tz}
        />
        {failure ?? <ShownRun detail={data} id={id} run={run} />}
      </DetailCard>
      {data !== undefined && data.run !== null && (
        <DeliveryPanel run={data.run} displayTZ={data.display_tz} />
      )}
    </>
  );
}

/**
 * DetailCardProps feed the card: the newest answer, the run in the address,
 * that run when its report can be resent (else null), and what goes under the
 * card's header.
 */
type DetailCardProps = {
  detail: InvestigationDetailResponse;
  shownRun: number | null;
  resendRun: number | null;
  headingRef: RefObject<HTMLHeadingElement | null>;
  announcement: string;
  children: ReactNode;
};

/**
 * DetailCard is the card with its header and the live region. The title, the
 * project name and the incident reference come from alerts and people, so
 * each is isolated: a bidi override in one cannot reorder what is around it.
 */
function DetailCard({
  detail,
  shownRun,
  resendRun,
  headingRef,
  announcement,
  children,
}: DetailCardProps) {
  const titleId = useId();
  const { investigation: inv, display_tz: tz, investigator } = detail;
  const severity = severityPill(inv.severity);
  const state = statePill(inv.state);
  const mode = investigator.mode === "off" ? "Investigator off" : investigator.mode;
  return (
    <section className="glass glass-strong" aria-labelledby={titleId}>
      <div className="card-h">
        <div className="oc-inv-head">
          <div className="row">
            <span className={severity.className}>{severity.text}</span>
            <span className={state.className}>{state.text}</span>
            <span className="tag oc-inv-tag">
              <bdi>{inv.project}</bdi>
            </span>
            <span className="tag tag-agent oc-inv-tag">{`${mode} · ${investigator.model}`}</span>
          </div>
          <h2 className="h2 oc-inv-title" id={titleId} ref={headingRef} tabIndex={-1}>
            <span className="mono">#{inv.id}</span> · <bdi>{displayTitle(inv)}</bdi>
          </h2>
          <span className="small muted">
            From {sourceName(inv.source)} ·{" "}
            <span className="mono">{formatDateTime(inv.opened_at, tz)}</span>
            {inv.more_alerts > 0 && (
              <>
                {" "}
                · <span className="mono">{inv.more_alerts}</span> more alerts attached
              </>
            )}
          </span>
          {inv.incident_ref !== "" && (
            <span className="small muted">
              Incident <bdi className="mono">{inv.incident_ref}</bdi>
            </span>
          )}
          {inv.alert_resolved_at !== null && (
            <span className="small muted">
              Alert resolved{" "}
              <span className="mono">{formatDateTime(inv.alert_resolved_at, tz)}</span>
            </span>
          )}
        </div>
        <Actions
          id={inv.id}
          latestRun={inv.latest_run}
          state={inv.state}
          shownRun={shownRun}
          resendRun={resendRun}
        />
      </div>
      <div className="sr" aria-live="polite">
        {announcement}
      </div>
      {children}
    </section>
  );
}

/** ShownRunProps are the answer for the run the address names; undefined while it loads. */
type ShownRunProps = {
  detail: InvestigationDetailResponse | undefined;
  id: number;
  run: number | null;
};

/** ShownRun is the shown run's report, or why there is none to show. */
function ShownRun({ detail, id, run }: ShownRunProps) {
  let text = "This investigation has no run.";
  if (detail === undefined) {
    text = "Loading the run…";
  } else if (detail.run !== null) {
    return <RunReport detail={detail} id={id} />;
  } else if (run !== null) {
    text = `Run ${run} does not exist.`;
  }
  return <p className="small muted oc-inv-msg">{text}</p>;
}

/** NotFoundCard says no investigation has the number in the address. */
function NotFoundCard({ filter }: { filter: InvestigationFilter }) {
  return (
    <section className="glass">
      <div className="state">
        <p className="state-title">Investigation not found</p>
        <p className="state-body">No investigation has this number.</p>
        <Link className="link" to={investigationsPath(null, filter, null)}>
          Back to Investigations
        </Link>
      </div>
    </section>
  );
}
