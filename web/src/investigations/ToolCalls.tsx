import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useState } from "react";
import { ApiError, errorText } from "../api/client";
import type { InvestigationRunDetail, InvestigationStepPreview } from "../api/types";
import { detailRootKey, useInvestigationStep } from "./api";
import { formatClock, stepSourceLabel } from "./format";

/** ToolCallsProps feed the list: the investigation's id and the shown run. */
export type ToolCallsProps = { id: number; run: InvestigationRunDetail; displayTZ: string };

/**
 * ToolCalls lists what Claude did in the run (ADR 0027 decision 15). Each
 * call shows a preview; "Show full result" loads the rest. Which calls are
 * open is kept by step id, since a new attempt numbers its steps from 1
 * again: when the server no longer has the step, it is closed and the detail
 * is fetched again (decision 5).
 */
export function ToolCalls({ id, run, displayTZ }: ToolCallsProps) {
  const titleId = useId();
  const queryClient = useQueryClient();
  const [open, setOpen] = useState<ReadonlySet<number>>(new Set());

  /** setStep opens or closes the step stepId. */
  function setStep(stepId: number, show: boolean) {
    setOpen((before) => {
      const after = new Set(before);
      if (show) {
        after.add(stepId);
      } else {
        after.delete(stepId);
      }
      return after;
    });
  }

  return (
    <div>
      <h3 className="sec-h" id={titleId}>
        Tool calls · <span className="mono">{run.steps.length}</span>
      </h3>
      {run.steps.length > 0 && (
        <ol className="timeline" aria-labelledby={titleId}>
          {run.steps.map((step) => (
            <ToolCall
              key={step.id}
              id={id}
              run={run.number}
              step={step}
              displayTZ={displayTZ}
              open={open.has(step.id)}
              onToggle={(show) => setStep(step.id, show)}
              onReplaced={() => {
                setStep(step.id, false);
                void queryClient.invalidateQueries({ queryKey: detailRootKey(id) });
              }}
            />
          ))}
        </ol>
      )}
      {run.steps_omitted > 0 && (
        <p className="small muted oc-inv-omitted">
          {run.steps_omitted} later calls were not kept
        </p>
      )}
    </div>
  );
}

/** ToolCallProps are one step and whether its whole texts are asked for. */
type ToolCallProps = {
  id: number;
  run: number;
  step: InvestigationStepPreview;
  displayTZ: string;
  open: boolean;
  onToggle: (show: boolean) => void;
  /** onReplaced is called when the server has another step, or none, in this one's place. */
  onReplaced: () => void;
};

/**
 * ToolCall is one step, as text: its tool, arguments and answer are untrusted
 * and get no transform and no link (ADR 0027 decision 6). The preview stays
 * until the whole texts are there.
 */
function ToolCall({ id, run, step, displayTZ, open, onToggle, onReplaced }: ToolCallProps) {
  const { data, error } = useInvestigationStep(id, run, step.seq, step.id, open);
  const loaded = data?.step;
  const replaced =
    open &&
    ((loaded !== undefined && loaded.id !== step.id) ||
      (error instanceof ApiError && error.status === 404));
  useEffect(() => {
    if (replaced) {
      onReplaced();
    }
  }, [replaced, onReplaced]);

  const { arguments: args, answer } = open && loaded?.id === step.id ? loaded : step;
  const bad = step.outcome !== "ok";
  const waiting = open && loaded === undefined && !replaced;
  return (
    <li className={bad ? "tool tool-bad oc-inv-step" : "tool oc-inv-step"}>
      <span className="mono small muted" title="Finished at">
        <span className="sr">Finished at </span>
        {formatClock(step.called_at, displayTZ)}
      </span>
      <span className="tag">{stepSourceLabel(step.source)}</span>
      <span className="mono grow oc-inv-call">
        {step.tool} {args}
      </span>
      {bad && <span className="small strong bad-fg">{step.outcome}</span>}
      {(step.arguments_more || step.answer_more) && (
        <button
          className="btn btn-sm"
          type="button"
          aria-expanded={open}
          onClick={() => onToggle(!open)}
        >
          Show full result
        </button>
      )}
      {waiting && error === null && (
        <span className="small muted oc-inv-step-note">Loading the full result…</span>
      )}
      {waiting && error !== null && (
        <p className="small bad-fg oc-inv-step-note" role="alert">
          {errorText(error)}
        </p>
      )}
      {answer !== "" && <pre className="oc-pre mono">{answer}</pre>}
    </li>
  );
}
