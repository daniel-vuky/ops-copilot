import { useCallback, useEffect, useId, useRef, type ReactNode, type RefObject } from "react";
import { createPortal } from "react-dom";
import { makeRestInert } from "./inert";

/** focusableSelector matches the controls Tab may reach inside a dialog. */
const focusableSelector = [
  "button:not([disabled])",
  "input:not([disabled])",
  "select:not([disabled])",
  "textarea:not([disabled])",
  "a[href]",
  '[tabindex]:not([tabindex="-1"])',
].join(", ");

/** KeyPress is what the dialog reads of a key press, from React or from the document. */
type KeyPress = { key: string; shiftKey: boolean; preventDefault: () => void };

/** ModalProps feed a Settings dialog. */
export type ModalProps = {
  /** role is "alertdialog" for a confirmation, "dialog" otherwise. */
  role?: "dialog" | "alertdialog";
  /** labelledBy and describedBy are the ids of the title and the text that explains it. */
  labelledBy: string;
  describedBy?: string;
  /** initialFocus is the control that takes focus when the dialog opens. */
  initialFocus: RefObject<HTMLElement | null>;
  /** onEscape closes the dialog on Escape; without it, Escape does nothing. */
  onEscape?: () => void;
  children: ReactNode;
};

/**
 * Modal is a modal dialog of the Settings screen (design/ui/Settings.dc.html,
 * ADR 0014 decision 11), rendered at the end of the body so the shell's
 * containers do not clip the overlay; the rest of the page is inert while it
 * is open. Focus starts on initialFocus and stays in the dialog: Tab cycles
 * through its enabled controls, and a click elsewhere in it focuses the
 * dialog itself. If focus still falls to <body> (a click on the overlay
 * beside the dialog), the next key press brings it back into the dialog and
 * acts there, so Escape and Tab keep working. The caller returns focus once
 * the dialog has gone.
 */
export function Modal({
  role = "dialog",
  labelledBy,
  describedBy,
  initialFocus,
  onEscape,
  children,
}: ModalProps) {
  const hostRef = useRef<HTMLDivElement>(null);
  const dialogRef = useRef<HTMLDivElement>(null);
  // onEscapeRef is the latest onEscape, read by the document listener.
  const onEscapeRef = useRef(onEscape);

  useEffect(() => {
    onEscapeRef.current = onEscape;
  }, [onEscape]);

  useEffect(() => {
    const restore = makeRestInert(hostRef.current);
    initialFocus.current?.focus();
    return restore;
  }, [initialFocus]);

  /** handleKey closes on Escape (when allowed) and keeps Tab inside the dialog. */
  const handleKey = useCallback((e: KeyPress) => {
    if (e.key === "Escape") {
      const escape = onEscapeRef.current;
      if (escape !== undefined) {
        e.preventDefault();
        escape();
      }
      return;
    }
    if (e.key !== "Tab" || dialogRef.current === null) {
      return;
    }
    const items = Array.from(dialogRef.current.querySelectorAll<HTMLElement>(focusableSelector));
    if (items.length === 0) {
      e.preventDefault();
      return;
    }
    const first = items[0];
    const last = items[items.length - 1];
    const active = document.activeElement;
    if (!items.some((el) => el === active)) {
      e.preventDefault();
      (e.shiftKey ? last : first).focus();
    } else if (e.shiftKey && active === first) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && active === last) {
      e.preventDefault();
      first.focus();
    }
  }, []);

  // A key pressed while focus is on <body> never reaches the dialog's own
  // handler: bring focus back to the dialog and handle the key there.
  useEffect(() => {
    function onDocumentKey(e: globalThis.KeyboardEvent) {
      const active = document.activeElement;
      if (active !== null && active !== document.body) {
        return;
      }
      dialogRef.current?.focus();
      handleKey(e);
    }
    document.addEventListener("keydown", onDocumentKey);
    return () => document.removeEventListener("keydown", onDocumentKey);
  }, [handleKey]);

  return createPortal(
    <div className="oc-root oc-dialog-host" ref={hostRef}>
      <div className="overlay">
        <div
          className="dialog oc-st-dialog"
          ref={dialogRef}
          role={role}
          aria-modal="true"
          tabIndex={-1}
          aria-labelledby={labelledBy}
          aria-describedby={describedBy}
          onKeyDown={handleKey}
        >
          {children}
        </div>
      </div>
    </div>,
    document.body,
  );
}

/** ConfirmDialogProps feed a confirmation of a destructive step. */
export type ConfirmDialogProps = {
  /** title is the question, such as "Revoke key ci-docs-sync?". */
  title: string;
  /** body says what the step does. */
  body: ReactNode;
  /** action is the label of the confirming button. */
  action: string;
  onConfirm: () => void;
  onCancel: () => void;
};

/**
 * ConfirmDialog asks before a destructive step, such as a revoke or dropping
 * unsaved project edits (design/ui/Settings.dc.html): an alertdialog naming
 * what is affected, with Cancel, which takes focus, and the danger action.
 * Escape cancels.
 */
export function ConfirmDialog({ title, body, action, onConfirm, onCancel }: ConfirmDialogProps) {
  const titleId = useId();
  const bodyId = useId();
  const cancelRef = useRef<HTMLButtonElement>(null);
  return (
    <Modal
      role="alertdialog"
      labelledBy={titleId}
      describedBy={bodyId}
      initialFocus={cancelRef}
      onEscape={onCancel}
    >
      <h2 className="h2 oc-st-dialog-title" id={titleId}>
        {title}
      </h2>
      <p className="small oc-st-dialog-text" id={bodyId}>
        {body}
      </p>
      <div className="row oc-st-actions">
        <button className="btn" type="button" ref={cancelRef} onClick={onCancel}>
          Cancel
        </button>
        <button className="btn btn-danger" type="button" onClick={onConfirm}>
          {action}
        </button>
      </div>
    </Modal>
  );
}
