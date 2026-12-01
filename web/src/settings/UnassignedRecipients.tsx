import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { errorText } from "../api/client";
import type { Project } from "../api/types";
import {
  errorField,
  fromLines,
  projectQueryKey,
  projectsQueryKey,
  sameList,
  setRecipients,
  toLines,
  useProject,
} from "../projects/api";

/** unassignedId is the id of the built-in "Unassigned" project (ADR 0012 §1). */
const unassignedId = 1;

/** RecipientsFormProps feed the form once the project has loaded. */
type RecipientsFormProps = { project: Project; titleId: string };

/**
 * RecipientsForm edits the recipients of "Unassigned", one per line. It
 * starts from the loaded project and then follows only its own saves. A
 * refusal the server ties to recipients is shown next to the field, which
 * then takes focus. The field is read-only while a save is in flight, since
 * the save then shows what the server stored.
 */
function RecipientsForm({ project, titleId }: RecipientsFormProps) {
  const queryClient = useQueryClient();
  const id = useId();
  const hintId = `${id}-hint`;
  const errorId = `${id}-error`;
  const fieldRef = useRef<HTMLTextAreaElement>(null);
  // focusField is set when the field should take focus once its error has
  // rendered, so a screen reader reads the error with the field.
  const focusField = useRef(false);
  const [base, setBase] = useState(project.recipients);
  const [text, setText] = useState(fromLines(project.recipients));
  const [fieldError, setFieldError] = useState<string | null>(null);
  const [formError, setFormError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const mutation = useMutation({
    mutationFn: (recipients: string[]) => setRecipients(unassignedId, recipients),
    onSuccess: (saved) => {
      queryClient.setQueryData(projectQueryKey(saved.id), saved);
      void queryClient.invalidateQueries({ queryKey: projectsQueryKey, exact: true });
      setBase(saved.recipients);
      setText(fromLines(saved.recipients));
      setStatus("Saved.");
    },
    onError: (err) => {
      if (errorField(err) === "recipients") {
        focusField.current = true;
        setFieldError(errorText(err));
      } else {
        setFormError(`Could not save: ${errorText(err)}`);
      }
    },
  });

  useEffect(() => {
    if (focusField.current) {
      focusField.current = false;
      fieldRef.current?.focus();
    }
  }, [fieldError]);

  /** onChange sets the text and drops the server's error and the status line. */
  function onChange(value: string) {
    setText(value);
    setFieldError(null);
    setStatus(null);
  }

  function onSubmit(e: FormEvent) {
    e.preventDefault();
    if (mutation.isPending) {
      return;
    }
    setFieldError(null);
    setFormError(null);
    setStatus(null);
    const list = toLines(text);
    if (sameList(list, base)) {
      setStatus("No changes to save.");
      return;
    }
    mutation.mutate(list);
  }

  const describedBy = [fieldError !== null ? errorId : null, hintId]
    .filter((v) => v !== null)
    .join(" ");

  return (
    <form className="card-b oc-st-form" aria-labelledby={titleId} onSubmit={onSubmit} noValidate>
      <div className="small oc-st-status" role="status">
        {status !== null && <p>{status}</p>}
      </div>
      {formError !== null && (
        <p className="small bad-fg oc-st-problem" role="alert">
          {formError}
        </p>
      )}
      <div className="field">
        <span>
          <label htmlFor={id}>Recipients for the Unassigned project</label>
        </span>
        <textarea
          id={id}
          ref={fieldRef}
          className="input mono oc-st-lines"
          rows={3}
          value={text}
          readOnly={mutation.isPending}
          onChange={(e) => onChange(e.target.value)}
          aria-invalid={fieldError !== null ? true : undefined}
          aria-describedby={describedBy}
          spellCheck={false}
          autoComplete="off"
        />
        {fieldError !== null && (
          <span className="hint oc-st-err" id={errorId}>
            {fieldError}
          </span>
        )}
        <span className="hint" id={hintId}>
          Allowlisted emails only. One per line. Each project sets its own recipients.
        </span>
      </div>
      <div className="row oc-st-actions">
        <button className="btn" type="submit" disabled={mutation.isPending}>
          {mutation.isPending ? "Saving…" : "Save"}
        </button>
      </div>
    </form>
  );
}

/**
 * UnassignedRecipients is the admin-only "Recipients for the Unassigned
 * project" field with Save (UC-12, ADR 0012 §15). It reads and writes project
 * 1 through the projects API (ADR 0012 §4); the server checks that every
 * recipient may receive mail.
 */
export function UnassignedRecipients() {
  const titleId = useId();
  const project = useProject(unassignedId, true);

  let content;
  if (project.isSuccess && project.isFetchedAfterMount) {
    // The form starts from the project once and then saves the whole list,
    // so it waits for an answer fetched now: a cached one could miss a
    // recipient another admin added, and a save would drop it.
    content = <RecipientsForm key={project.data.id} project={project.data} titleId={titleId} />;
  } else if (project.error !== null) {
    content = (
      <div className="state" role="alert">
        <p className="state-title">Could not load the recipients</p>
        <p className="state-body">{errorText(project.error)}</p>
        <button className="btn" type="button" onClick={() => void project.refetch()}>
          Retry
        </button>
      </div>
    );
  } else {
    content = (
      <div className="card-b oc-st-skel" aria-busy="true">
        <span className="sr">Loading the recipients…</span>
        <span className="skel oc-skel-line" />
      </div>
    );
  }

  return (
    <section className="glass" aria-labelledby={titleId}>
      <div className="card-h">
        <h2 className="card-t" id={titleId}>
          Notifications
        </h2>
        <span className="tag">Admin</span>
      </div>
      {content}
    </section>
  );
}
