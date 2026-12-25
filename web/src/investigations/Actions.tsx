import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from "react";
import { errorText } from "../api/client";
import type { InvestigationRunAccepted, InvestigationRunState } from "../api/types";
import {
  detailRootKey,
  investigationsQueryKey,
  rerunInvestigation,
  resendReport,
  stopRun,
} from "./api";

/**
 * ActionsProps name the investigation, its latest run (null: it has none),
 * the run in the address, loaded or not, and that run when its report can be
 * resent (else null).
 */
export type ActionsProps = {
  id: number;
  latestRun: number | null;
  state: InvestigationRunState | null;
  shownRun: number | null;
  resendRun: number | null;
};

/** Action is one press: stop run number, start a new run, or send the report of run number again. */
type Action = { kind: "stop"; run: number } | { kind: "rerun" } | { kind: "resend"; run: number };

/** send sends the request of a on investigation id. */
function send(id: number, a: Action): Promise<InvestigationRunAccepted> {
  switch (a.kind) {
    case "stop":
      return stopRun(id, a.run);
    case "rerun":
      return rerunInvestigation(id);
    case "resend":
      return resendReport(id, a.run);
  }
}

/** focusIsNowhere reports whether no element has the focus. */
function focusIsNowhere(): boolean {
  return document.activeElement === null || document.activeElement === document.body;
}

/**
 * Actions is Stop while the latest run is queued or investigating, else Run
 * again and, for the run whose report can be resent, Resend report, with what
 * came of the last press (ADR 0027 decision 12, ADR 0030 decision 9). What
 * came of a resend shows only while the run it was about is shown. Once a
 * press settles, accepted or refused, every query of the screen is fetched
 * again. Stop and Run again are one button whose label follows the state, so
 * focus stays on it when a poll changes the state; when Resend report goes
 * away with the focus on it, the first button takes the focus. A press disables
 * both, though, and a browser may drop focus from a disabled button: once the
 * detail has been fetched again, focus goes back to the one pressed, or to
 * the first when that is gone, unless the person has moved on.
 */
export function Actions({ id, latestRun, state, shownRun, resendRun }: ActionsProps) {
  const queryClient = useQueryClient();
  const buttonRef = useRef<HTMLButtonElement>(null);
  const resendRef = useRef<HTMLButtonElement>(null);
  // resendHadFocus is set when Resend report goes away with the focus on it.
  const resendHadFocus = useRef(false);
  // refetched counts the presses whose refetch has ended; focused, those whose focus move is done.
  const [refetched, setRefetched] = useState(0);
  const focused = useRef(0);
  const action = useMutation({
    mutationFn: (a: Action) => send(id, a),
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: investigationsQueryKey });
      // Joins the detail's fetch started above, and waits for it alone.
      void queryClient
        .refetchQueries({ queryKey: detailRootKey(id), type: "active" }, { cancelRefetch: false })
        .then(() => setRefetched((n) => n + 1));
    },
  });
  const pending = action.isPending;
  const pressed = action.variables?.kind;
  const open = latestRun !== null && (state === "queued" || state === "investigating");
  const canResend = resendRun !== null && !open;

  useEffect(() => {
    if (pending || focused.current === refetched) {
      return;
    }
    focused.current = refetched;
    const target = (pressed === "resend" ? resendRef.current : null) ?? buttonRef.current;
    if (focusIsNowhere() || document.activeElement === target) {
      target?.focus();
    }
  }, [pending, pressed, refetched]);

  // While a press is in flight the first button is disabled and refuses the
  // focus; the effect above then gives it once the press is over.
  useEffect(() => {
    if (!canResend && resendHadFocus.current && focusIsNowhere()) {
      buttonRef.current?.focus();
    }
    resendHadFocus.current = false;
  }, [canResend]);

  let className = "btn btn-sm";
  if (open) {
    className = "btn btn-sm btn-danger";
  } else if (state === "failed") {
    className = "btn btn-sm btn-primary";
  }
  const skipped = pressed === "rerun" && action.data?.run.state === "skipped";
  const resent = pressed === "resend" && action.isSuccess;
  const aboutShown = action.variables?.kind !== "resend" || action.variables.run === shownRun;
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
        {canResend && (
          <ResendButton
            buttonRef={resendRef}
            hadFocus={resendHadFocus}
            disabled={pending}
            onPress={() => action.mutate({ kind: "resend", run: resendRun })}
          />
        )}
      </div>
      <div className="small oc-inv-status" role="status">
        {skipped && "The queue is full, so this run was skipped."}
        {resent && aboutShown && "Report queued for sending."}
      </div>
      {action.isError && aboutShown && (
        <p className="small bad-fg oc-inv-problem" role="alert">
          {errorText(action.error)}
        </p>
      )}
    </>
  );
}

/** ResendButtonProps are the button's ref, its press, and where it notes that it left with the focus. */
type ResendButtonProps = {
  buttonRef: RefObject<HTMLButtonElement | null>;
  hadFocus: RefObject<boolean>;
  disabled: boolean;
  onPress: () => void;
};

/**
 * ResendButton is Resend report. It is a component of its own because only
 * the clean-up of its layout effect runs while the button is still in the
 * page: once it is removed, nothing tells that it had the focus.
 */
function ResendButton({ buttonRef, hadFocus, disabled, onPress }: ResendButtonProps) {
  useLayoutEffect(() => {
    const button = buttonRef.current;
    return () => {
      hadFocus.current = button !== null && document.activeElement === button;
    };
  }, [buttonRef, hadFocus]);
  return (
    <button ref={buttonRef} className="btn btn-sm" type="button" disabled={disabled} onClick={onPress}>
      Resend report
    </button>
  );
}
