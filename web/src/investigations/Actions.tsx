import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { errorText } from "../api/client";
import type { InvestigationRunState } from "../api/types";
import { detailRootKey, investigationsQueryKey, rerunInvestigation, stopRun } from "./api";

/** ActionsProps name the investigation and its latest run (null: it has none). */
export type ActionsProps = {
  id: number;
  latestRun: number | null;
  state: InvestigationRunState | null;
};

/** Action is one press: stop run number, or start a new run. */
type Action = { kind: "stop"; run: number } | { kind: "rerun" };

/**
 * Actions is Stop while the latest run is queued or investigating, else Run
 * again, with what came of the last press (ADR 0027 decision 12). Once a
 * press settles, accepted or refused, every query of the screen is fetched
 * again. It is one button whose label follows the state, so focus stays on
 * it when a poll changes the state. A press disables it, though, and a
 * browser may drop focus from a disabled button: once the detail has been
 * fetched again, focus goes back to it, unless the person has moved on.
 */
export function Actions({ id, latestRun, state }: ActionsProps) {
  const queryClient = useQueryClient();
  const buttonRef = useRef<HTMLButtonElement>(null);
  // refetched counts the presses whose refetch has ended; focused, those whose focus move is done.
  const [refetched, setRefetched] = useState(0);
  const focused = useRef(0);
  const action = useMutation({
    mutationFn: (a: Action) => (a.kind === "stop" ? stopRun(id, a.run) : rerunInvestigation(id)),
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: investigationsQueryKey });
      // Joins the detail's fetch started above, and waits for it alone.
      void queryClient
        .refetchQueries({ queryKey: detailRootKey(id), type: "active" }, { cancelRefetch: false })
        .then(() => setRefetched((n) => n + 1));
    },
  });
  const pending = action.isPending;

  useEffect(() => {
    if (pending || focused.current === refetched) {
      return;
    }
    focused.current = refetched;
    const active = document.activeElement;
    if (active === null || active === document.body || active === buttonRef.current) {
      buttonRef.current?.focus();
    }
  }, [pending, refetched]);

  const open = latestRun !== null && (state === "queued" || state === "investigating");
  let className = "btn btn-sm";
  if (open) {
    className = "btn btn-sm btn-danger";
  } else if (state === "failed") {
    className = "btn btn-sm btn-primary";
  }
  const skipped = action.variables?.kind === "rerun" && action.data?.run.state === "skipped";
  return (
    <>
      <div className="row">
        <button
          ref={buttonRef}
          className={className}
          type="button"
          disabled={pending}
          onClick={() => action.mutate(open ? { kind: "stop", run: latestRun } : { kind: "rerun" })}
        >
          {open ? "Stop" : "Run again"}
        </button>
      </div>
      <div className="small oc-inv-status" role="status">
        {skipped && "The queue is full, so this run was skipped."}
      </div>
      {action.isError && (
        <p className="small bad-fg oc-inv-problem" role="alert">
          {errorText(action.error)}
        </p>
      )}
    </>
  );
}
