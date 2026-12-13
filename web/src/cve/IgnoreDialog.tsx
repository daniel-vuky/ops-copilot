import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { errorText } from "../api/client";
import type { CveFindingChange } from "../api/types";
import { Modal } from "../settings/Modal";
import { useIgnoreFinding } from "./api";

/** reasonMaxBytes is the most bytes of a reason after trimming (ADR 0020 decision 12). */
const reasonMaxBytes = 500;

/** FieldError is a message tied to the reason; each one is a new object, so it refocuses the field. */
type FieldError = { text: string };

/** checkReason returns why the form will not send reason, or null; the server checks it again. */
function checkReason(reason: string): string | null {
  const trimmed = reason.trim();
  if (trimmed === "") {
    return "Give a reason for ignoring this finding.";
  }
  if (/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u.test(trimmed)) {
    return "The reason cannot hold line breaks or control characters.";
  }
  if (new TextEncoder().encode(trimmed).length > reasonMaxBytes) {
    return "The reason is too long: 500 bytes at most.";
  }
  return null;
}

/** IgnoreDialogProps feed the ignore dialog of one finding. */
export type IgnoreDialogProps = {
  findingId: number;
  /** advisoryId names the finding in the title; shown as text. */
  advisoryId: string;
  /** onIgnored is called with the server's answer once the finding is ignored. */
  onIgnored: (change: CveFindingChange) => void;
  /** onCancel closes the dialog with nothing sent. */
  onCancel: () => void;
};

/**
 * IgnoreDialog asks for the reason to ignore a finding (ADR 0001 §11, ADR
 * 0020 decision 18) and posts it. Focus starts on the reason, a one-line
 * field (the server refuses line breaks and other Cc, Cf, Zl and Zp
 * characters), so Enter submits. A blank, too long or multi-line reason is
 * shown next to it, which takes focus again; a refusal from the server is
 * shown above the buttons. While the request is in
 * flight nothing can be changed or cancelled, so the answer is never lost.
 * Every CVE query is refetched once it settles. The caller returns focus
 * once the dialog has gone.
 */
export function IgnoreDialog({ findingId, advisoryId, onIgnored, onCancel }: IgnoreDialogProps) {
  const titleId = useId();
  const textId = useId();
  const reasonId = useId();
  const errorId = useId();
  const reasonRef = useRef<HTMLInputElement>(null);
  const [reason, setReason] = useState("");
  const [fieldError, setFieldError] = useState<FieldError | null>(null);
  const [problem, setProblem] = useState<string | null>(null);
  const mutation = useIgnoreFinding();
  const pending = mutation.isPending;

  useEffect(() => {
    if (fieldError !== null) {
      reasonRef.current?.focus();
    }
  }, [fieldError]);

  function submit(e: FormEvent) {
    e.preventDefault();
    if (pending) {
      return;
    }
    const refused = checkReason(reason);
    if (refused !== null) {
      setFieldError({ text: refused });
      return;
    }
    setProblem(null);
    mutation.mutate(
      { id: findingId, reason },
      {
        onSuccess: (change) => onIgnored(change),
        onError: (err) => setProblem(errorText(err)),
      },
    );
  }

  function cancel() {
    if (!pending) {
      onCancel();
    }
  }

  const describedBy = fieldError !== null ? `${errorId} ${textId}` : textId;

  return (
    <Modal labelledBy={titleId} describedBy={textId} initialFocus={reasonRef} onEscape={pending ? undefined : onCancel}>
      <h2 className="h2 oc-st-dialog-title" id={titleId}>
        Ignore {advisoryId}?
      </h2>
      <p className="small oc-st-dialog-text" id={textId}>
        Ignored findings stay out of reports until you reopen them.
      </p>
      <form className="oc-st-form" onSubmit={submit} noValidate>
        <div className="field">
          <span>
            <label htmlFor={reasonId}>Reason</label>
          </span>
          <input
            id={reasonId}
            ref={reasonRef}
            type="text"
            className="input"
            autoComplete="off"
            value={reason}
            readOnly={pending}
            onChange={(e) => {
              setReason(e.target.value);
              setFieldError(null);
            }}
            aria-invalid={fieldError !== null ? true : undefined}
            aria-describedby={describedBy}
          />
          {fieldError !== null && (
            <span className="hint oc-st-err" id={errorId}>
              {fieldError.text}
            </span>
          )}
        </div>
        {problem !== null && (
          <p className="small bad-fg oc-st-problem" role="alert">
            {problem}
          </p>
        )}
        <div className="row oc-st-actions">
          <button className="btn" type="button" aria-disabled={pending ? true : undefined} onClick={cancel}>
            Cancel
          </button>
          <button className="btn btn-primary" type="submit" aria-disabled={pending ? true : undefined}>
            {pending ? "Ignoring…" : "Ignore finding"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
