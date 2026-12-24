import { useId, type ReactNode } from "react";
import { Link, useParams, useSearchParams } from "react-router";
import type { InvestigationFilter } from "../api/types";
import { useUser } from "../auth/UserContext";
import { parsePathId } from "../cve/format";
import { useInvestigation, useInvestigations } from "./api";
import { investigationsPath, readFilter, readRun } from "./format";
import { InvestigationList } from "./InvestigationList";

/**
 * InvestigationsPage is the Investigations screen (UC-23, ADR 0027 decisions
 * 10, 16 and 18) at /investigations and /investigations/:investigationId.
 * The shown investigation, the run and the filter come from the address
 * alone; an invalid ?filter= or ?run= counts as absent. An investigation
 * number that is not a canonical positive decimal shows "Investigation not
 * found" and is never sent. With no investigation on the server, only the
 * empty block shows, whatever the address names.
 */
export function InvestigationsPage() {
  const { investigationId } = useParams();
  const [params] = useSearchParams();
  const filter = readFilter(params);
  const run = readRun(params);
  const list = useInvestigations(filter);

  if (list.data?.pages[0]?.counts.all === 0) {
    return <EmptyState />;
  }

  const named = investigationId !== undefined;
  const id = parsePathId(investigationId);
  let detail: ReactNode;
  if (id !== null) {
    detail = <DetailSlot key={id} id={id} run={run} filter={filter} />;
  } else if (named) {
    detail = <NotFoundCard />;
  } else {
    detail = <Prompt />;
  }
  return (
    <div className="cols-1-2">
      <InvestigationList list={list} id={id} filter={filter} run={run} named={named} />
      <div className="stack">
        {named && (
          <Link className="inv-back" to={investigationsPath(null, filter, null)}>
            Back to the list
          </Link>
        )}
        {detail}
      </div>
    </div>
  );
}

/** DetailSlotProps name the shown investigation, its run (null: the latest) and the list's filter. */
type DetailSlotProps = { id: number; run: number | null; filter: InvestigationFilter };

/** DetailSlot loads the shown investigation and stands in for its detail, which is not built yet. */
function DetailSlot({ id, run }: DetailSlotProps) {
  useInvestigation(id, run, true);
  return (
    <section className="glass glass-strong" aria-busy="true">
      <p className="small muted oc-inv-msg">Loading the investigation…</p>
    </section>
  );
}

/** Prompt fills the detail column while the address names no investigation. */
function Prompt() {
  return (
    <section className="glass">
      <div className="state">
        <p className="state-body">Pick an investigation from the list.</p>
      </div>
    </section>
  );
}

/** NotFoundCard says the address holds no investigation number. */
function NotFoundCard() {
  return (
    <section className="glass">
      <div className="state">
        <p className="state-title">Investigation not found</p>
        <p className="state-body">No investigation has this number.</p>
      </div>
    </section>
  );
}

/** EmptyState is the whole screen while the server has no investigation (ADR 0027 decision 18). */
function EmptyState() {
  const { user } = useUser();
  const titleId = useId();
  return (
    <section className="glass" aria-labelledby={titleId}>
      <div className="state">
        <span className="state-icon">
          <svg
            width="22"
            height="22"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            strokeWidth="2"
            strokeLinecap="round"
            strokeLinejoin="round"
            aria-hidden="true"
          >
            <path d="M11 3a8 8 0 1 0 0 16 8 8 0 0 0 0-16zM21 21l-4.3-4.3" />
          </svg>
        </span>
        <h2 className="state-title" id={titleId}>
          No investigations yet
        </h2>
        <p className="state-body">
          An investigation starts when New Relic or Azure Monitor calls a webhook. Add the webhook
          URLs from Settings to your alert workflows.
        </p>
        {user.role !== "admin" && (
          <p className="state-body">An admin adds the webhook URLs in Settings.</p>
        )}
        <Link className="btn" to="/settings">
          Open webhook settings
        </Link>
      </div>
    </section>
  );
}
