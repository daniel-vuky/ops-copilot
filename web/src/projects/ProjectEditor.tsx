import { useQueryClient } from "@tanstack/react-query";
import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
  type Ref,
} from "react";
import { useBlocker, type Blocker, type BlockerFunction } from "react-router";
import { errorText } from "../api/client";
import type { Project, ProjectField } from "../api/types";
import { ConfirmDialog } from "../settings/Modal";
import {
  createProject,
  errorField,
  fromLines,
  projectQueryKey,
  projectsQueryKey,
  sameList,
  setRecipients,
  setRepositories,
  toLines,
  updateProject,
} from "./api";

/** Control is an editor field's input or textarea. */
type Control = HTMLInputElement | HTMLTextAreaElement;

/** FieldErrors holds the server's message for each field it named. */
type FieldErrors = Partial<Record<ProjectField, string>>;

/** Section is one part of a project that one write replaces (ADR 0012 §4). */
type Section = "core" | "repositories" | "recipients";

/** Step is one write of a save: the section it replaces and the call. */
type Step = { section: Section; run: () => Promise<Project> };

/** sectionLabels name each section in the status line. */
const sectionLabels: Record<Section, string> = {
  core: "name, New Relic apps and resource groups",
  repositories: "repositories",
  recipients: "report recipients",
};

/**
 * partialStatus says which sections a save stored before a refusal and which
 * it did not, e.g. "Saved: name, New Relic apps and resource groups. Not
 * saved: report recipients.", or only "Not saved: …" when the first write
 * was refused.
 */
function partialStatus(written: Section[], unsaved: Section[]): string {
  const list = (sections: Section[]) => sections.map((s) => sectionLabels[s]).join("; ");
  const notSaved = `Not saved: ${list(unsaved)}.`;
  return written.length === 0 ? notSaved : `Saved: ${list(written)}. ${notSaved}`;
}

/**
 * mergeSection is current with section replaced by what saved holds; every
 * other section stays as current has it (ADR 0012 §4: one write replaces one
 * section).
 */
function mergeSection(current: Project, section: Section, saved: Project): Project {
  switch (section) {
    case "core":
      return {
        ...current,
        name: saved.name,
        newrelic_apps: saved.newrelic_apps,
        resource_groups: saved.resource_groups,
        updated_at: saved.updated_at,
      };
    case "repositories":
      return { ...current, repositories: saved.repositories, updated_at: saved.updated_at };
    case "recipients":
      return { ...current, recipients: saved.recipients, updated_at: saved.updated_at };
  }
}

/** FieldProps describe one labelled field of the editor. */
type FieldProps = {
  label: string;
  value: string;
  onChange: (value: string) => void;
  /** multiline makes a one-entry-per-line textarea. */
  multiline?: boolean;
  readOnly: boolean;
  /** adminOnly adds the "Admin only" tag, which is part of the field's description. */
  adminOnly?: boolean;
  hint?: ReactNode;
  /** error is the server's message about this field. */
  error?: string;
  wide?: boolean;
  /** inputRef is the control of a one-line field; areaRef that of a multiline one. */
  inputRef?: Ref<HTMLInputElement>;
  areaRef?: Ref<HTMLTextAreaElement>;
};

/**
 * Field is a label, its control, the "Admin only" tag, a hint and the
 * server's error, all tied to the control by aria-describedby. Values are
 * always text.
 */
function Field(props: FieldProps) {
  const { label, value, onChange, multiline, readOnly, adminOnly, hint, error, wide } = props;
  const { inputRef, areaRef } = props;
  const id = useId();
  const tagId = `${id}-tag`;
  const hintId = `${id}-hint`;
  const errorId = `${id}-error`;
  const describedBy = [
    error !== undefined ? errorId : null,
    adminOnly ? tagId : null,
    hint !== undefined ? hintId : null,
  ]
    .filter((v) => v !== null)
    .join(" ");
  const common = {
    id,
    value,
    readOnly,
    "aria-invalid": error !== undefined ? true : undefined,
    "aria-describedby": describedBy === "" ? undefined : describedBy,
    onChange: (e: { target: { value: string } }) => onChange(e.target.value),
    spellCheck: false,
    autoComplete: "off",
  };
  return (
    <div className={wide ? "field oc-pj-wide" : "field"}>
      <span>
        <label htmlFor={id}>{label}</label>
        {adminOnly && (
          <span className="tag oc-pj-tag" id={tagId}>
            Admin only
          </span>
        )}
      </span>
      {multiline ? (
        <textarea
          {...common}
          ref={areaRef}
          className="input mono oc-pj-lines"
          rows={4}
        />
      ) : (
        <input
          {...common}
          ref={inputRef}
          className="input"
          type="text"
        />
      )}
      {error !== undefined && (
        <span className="hint oc-pj-err" id={errorId}>
          {error}
        </span>
      )}
      {hint !== undefined && (
        <span className="hint" id={hintId}>
          {hint}
        </span>
      )}
    </div>
  );
}

/** ProjectEditorProps feed the editor. */
export type ProjectEditorProps = {
  /** project is the project to edit, or null for the new-project form. */
  project: Project | null;
  /** isAdmin says whether the person may change repositories and recipients. */
  isAdmin: boolean;
  /** notice is a message to show at once, such as "Project created."; the heading then takes focus. */
  notice?: string | null;
  /** onNoticeShown is called once the editor has taken notice, so the parent can drop it. */
  onNoticeShown?: () => void;
  /** onCreated is called with the project a create returned. */
  onCreated: (project: Project) => void;
};

/**
 * ProjectEditor is the project form (ADR 0012 §14): name, New Relic apps and
 * resource groups for every member; repositories and report recipients for
 * admins, read-only and marked "Admin only" for members. Lists are one entry
 * per line. Save sends, in order, only the sections that changed (each one
 * write, ADR 0012 §4) and stops at the first refusal, whose message is shown
 * next to the field the server names. "Unassigned" keeps its name and has no
 * lists but recipients. The new-project form has the core fields only.
 * The parent mounts one editor per project (key), so the fields start from
 * that project and then follow only this editor's saves. Leaving with
 * unsaved edits (another project, New project, another page, Back, or a
 * reload) asks first; an in-app move while a save is in flight does not.
 */
export function ProjectEditor(props: ProjectEditorProps) {
  const { project, isAdmin, notice, onNoticeShown, onCreated } = props;
  const queryClient = useQueryClient();
  const titleId = useId();
  const titleRef = useRef<HTMLHeadingElement>(null);
  const [base, setBase] = useState<Project | null>(project);
  const [name, setName] = useState(project?.name ?? "");
  const [apps, setApps] = useState(fromLines(project?.newrelic_apps ?? []));
  const [groups, setGroups] = useState(fromLines(project?.resource_groups ?? []));
  const [repos, setRepos] = useState(fromLines(project?.repositories ?? []));
  const [recipients, setRecipientsText] = useState(fromLines(project?.recipients ?? []));
  const [errors, setErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(notice ?? null);
  const [saving, setSaving] = useState(false);
  // busy is set before a create or save starts and cleared when it ends, so a
  // second submit in the same tick (before saving renders) sends nothing.
  const busy = useRef(false);
  // focusNext is the control to focus once its error has rendered, so a
  // screen reader reads the error with the field.
  const focusNext = useRef<Control | null>(null);
  const alive = useRef(true);
  const nameRef = useRef<HTMLInputElement>(null);
  const appsRef = useRef<HTMLTextAreaElement>(null);
  const groupsRef = useRef<HTMLTextAreaElement>(null);
  const reposRef = useRef<HTMLTextAreaElement>(null);
  const recipientsRef = useRef<HTMLTextAreaElement>(null);
  // leaving is set once a create hands over to the new project, so that
  // navigation does not ask. It only matters between setSaving(false) and
  // the commit of the router's transition to the new project, while saving
  // no longer holds the blocker off.
  const leaving = useRef(false);
  // answered is the blocker the dialog last answered, so a second click in
  // the same tick does not answer it again, while a new blocked move (a new
  // blocker, even before the answer has rendered) can still be answered.
  const answered = useRef<Blocker | null>(null);
  // confirmed is the blocker "Discard edits" answered: the dialog closes and
  // focus returns first, then the move proceeds.
  const [confirmed, setConfirmed] = useState<Blocker | null>(null);
  // invoker is the element that had focus when the move was blocked.
  const invoker = useRef<HTMLElement | null>(null);
  // focusTitleAfter asks for the title to take focus once the dialog has gone.
  const focusTitleAfter = useRef(false);

  useEffect(() => {
    alive.current = true;
    if (notice) {
      titleRef.current?.focus();
      onNoticeShown?.();
    }
    return () => {
      alive.current = false;
    };
    // Only on mount: notice belongs to the project this editor was mounted for.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    focusNext.current?.focus();
    focusNext.current = null;
  }, [errors]);

  const isNew = base === null;
  const builtin = base?.builtin ?? false;
  const coreEditable = !builtin;
  const showAdminFields = !isNew;
  const showRepositories = showAdminFields && !builtin;
  const canSave = coreEditable || (isAdmin && showAdminFields);

  /**
   * apply shows what the server stored for section after a successful write
   * and returns the new base. Only that section is taken from saved: another
   * section the answer shows changed by someone else stays as this editor
   * last knew it, so its unedited text is not sent back over their change.
   */
  function apply(current: Project, section: Section, saved: Project): Project {
    const next = mergeSection(current, section, saved);
    setBase(next);
    queryClient.setQueryData(projectQueryKey(saved.id), saved);
    if (section === "core") {
      setName(saved.name);
      setApps(fromLines(saved.newrelic_apps));
      setGroups(fromLines(saved.resource_groups));
    } else if (section === "repositories") {
      setRepos(fromLines(saved.repositories));
    } else {
      setRecipientsText(fromLines(saved.recipients));
    }
    return next;
  }

  /**
   * edit is the change handler of field: it sets the text, drops the
   * server's error about that field and clears the status line.
   */
  function edit(field: ProjectField, set: (value: string) => void) {
    return (value: string) => {
      set(value);
      setStatus(null);
      setErrors((prev) => {
        if (prev[field] === undefined) {
          return prev;
        }
        const next = { ...prev };
        delete next[field];
        return next;
      });
    };
  }

  /** control is the shown control of field, or null when the form does not show it. */
  function control(field: ProjectField): Control | null {
    switch (field) {
      case "name":
        return nameRef.current;
      case "newrelic_apps":
        return appsRef.current;
      case "resource_groups":
        return groupsRef.current;
      case "repositories":
        return reposRef.current;
      case "recipients":
        return recipientsRef.current;
    }
  }

  /**
   * fail shows err next to the field it names, which then takes focus, or
   * above the fields. Focusing a field that already has focus announces
   * nothing, so when the named field has focus already fail returns the
   * message for the caller to put in the status line; otherwise it returns
   * null.
   */
  function fail(err: unknown, verb: string): string | null {
    const field = errorField(err);
    const shown = field === null ? null : control(field);
    if (field !== null && shown !== null) {
      setErrors({ [field]: errorText(err) });
      if (shown === document.activeElement) {
        return errorText(err);
      }
      focusNext.current = shown;
    } else {
      setFormError(`Could not ${verb}: ${errorText(err)}`);
    }
    return null;
  }

  /** steps are the writes of a save: each section that differs from what the server holds. */
  function steps(current: Project): Step[] {
    const out: Step[] = [];
    const core = {
      name: name.trim(),
      newrelic_apps: toLines(apps),
      resource_groups: toLines(groups),
    };
    if (
      coreEditable &&
      (core.name !== current.name ||
        !sameList(core.newrelic_apps, current.newrelic_apps) ||
        !sameList(core.resource_groups, current.resource_groups))
    ) {
      out.push({ section: "core", run: () => updateProject(current.id, core) });
    }
    if (isAdmin && showRepositories) {
      const list = toLines(repos);
      if (!sameList(list, current.repositories)) {
        out.push({ section: "repositories", run: () => setRepositories(current.id, list) });
      }
    }
    if (isAdmin) {
      const list = toLines(recipients);
      if (!sameList(list, current.recipients)) {
        out.push({ section: "recipients", run: () => setRecipients(current.id, list) });
      }
    }
    return out;
  }

  /** hasUnsavedEdits says whether the fields hold text the server does not. */
  function hasUnsavedEdits(): boolean {
    if (base === null) {
      return name.trim() !== "" || toLines(apps).length > 0 || toLines(groups).length > 0;
    }
    return steps(base).length > 0;
  }

  // A save in flight is not "unsaved" in-app: it keeps writing after the
  // editor unmounts, so moving to another project or page does not ask.
  const blockLeave = !saving && hasUnsavedEdits();
  const shouldBlock = useCallback<BlockerFunction>(
    ({ currentLocation, nextLocation }) =>
      !leaving.current &&
      blockLeave &&
      (currentLocation.pathname !== nextLocation.pathname ||
        currentLocation.search !== nextLocation.search),
    [blockLeave],
  );
  const blocker = useBlocker(shouldBlock);

  // A reload or a closed tab ends a save in flight too, so the browser asks
  // then as well.
  const preventUnload = saving || hasUnsavedEdits();
  useEffect(() => {
    if (!preventUnload) {
      return;
    }
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      e.preventDefault();
    };
    window.addEventListener("beforeunload", onBeforeUnload);
    return () => window.removeEventListener("beforeunload", onBeforeUnload);
  }, [preventUnload]);

  // Record what had focus before the dialog's Cancel takes it.
  useLayoutEffect(() => {
    if (blocker.state !== "blocked") {
      return;
    }
    const active = document.activeElement;
    invoker.current = active instanceof HTMLElement && active !== document.body ? active : null;
  }, [blocker.state]);

  useEffect(() => {
    if (blocker.state === "blocked" || !focusTitleAfter.current) {
      return;
    }
    focusTitleAfter.current = false;
    const active = document.activeElement;
    if (active === null || active === document.body) {
      titleRef.current?.focus();
    }
  }, [blocker.state]);

  // Once the dialog of the confirmed blocker has gone (and the page behind
  // it is no longer inert), focus returns to what was clicked, then the move
  // proceeds; proceeding first would unmount the editor in the same commit
  // and leave focus on <body>.
  useEffect(() => {
    if (confirmed === null || confirmed !== blocker || blocker.state !== "blocked") {
      return;
    }
    const target = invoker.current;
    invoker.current = null;
    const active = document.activeElement;
    if (target !== null && target.isConnected && (active === null || active === document.body)) {
      target.focus();
    }
    blocker.proceed();
  }, [confirmed, blocker]);

  /** confirmLeave drops the edits and goes where the blocked move was going. */
  function confirmLeave() {
    if (blocker.state !== "blocked" || answered.current === blocker) {
      return;
    }
    answered.current = blocker;
    focusTitleAfter.current = false;
    setConfirmed(blocker);
  }

  /** cancelLeave keeps the edits and the title takes focus once the dialog has gone. */
  function cancelLeave() {
    if (blocker.state !== "blocked" || answered.current === blocker) {
      return;
    }
    answered.current = blocker;
    focusTitleAfter.current = true;
    blocker.reset();
  }

  async function create() {
    setSaving(true);
    try {
      const created = await createProject({
        name: name.trim(),
        newrelic_apps: toLines(apps),
        resource_groups: toLines(groups),
      });
      queryClient.setQueryData(projectQueryKey(created.id), created);
      void queryClient.invalidateQueries({ queryKey: projectsQueryKey, exact: true });
      if (alive.current) {
        // The create hands over to the new project, whose navigation must not ask.
        leaving.current = true;
        onCreated(created);
      }
    } catch (err) {
      const spoken = fail(err, "create the project");
      if (spoken !== null) {
        setStatus(spoken);
      }
    } finally {
      setSaving(false);
    }
  }

  async function save(current: Project) {
    const todo = steps(current);
    if (todo.length === 0) {
      setStatus("No changes to save.");
      return;
    }
    setSaving(true);
    const written: Section[] = [];
    let next = current;
    try {
      for (const step of todo) {
        next = apply(next, step.section, await step.run());
        written.push(step.section);
      }
      setStatus("Saved.");
    } catch (err) {
      const spoken = fail(err, "save");
      const parts: string[] = [];
      if (written.length > 0 || todo.length > 1) {
        const unsaved = todo.slice(written.length).map((step) => step.section);
        parts.push(partialStatus(written, unsaved));
      }
      if (spoken !== null) {
        parts.push(spoken);
      }
      if (parts.length > 0) {
        setStatus(parts.join(" "));
      }
    } finally {
      setSaving(false);
      if (written.length > 0) {
        void queryClient.invalidateQueries({ queryKey: projectsQueryKey, exact: true });
      }
    }
  }

  function onSubmit(e: FormEvent) {
    e.preventDefault();
    if (busy.current || !canSave) {
      return;
    }
    busy.current = true;
    setErrors({});
    setFormError(null);
    setStatus(null);
    void (base === null ? create() : save(base)).finally(() => {
      busy.current = false;
    });
  }

  const title = base === null ? "New project" : `${base.name} · where to look`;
  const buttonLabel = isNew ? (saving ? "Creating…" : "Create") : saving ? "Saving…" : "Save";
  // Every control is read-only while a save is in flight: the save then
  // shows what the server stored, which would replace text typed meanwhile.
  const adminReadOnly = !isAdmin || saving;

  return (
    <>
      <form className="glass glass-strong" aria-labelledby={titleId} onSubmit={onSubmit} noValidate>
        <div className="card-h">
          <h2 className="card-t oc-pj-title" id={titleId} ref={titleRef} tabIndex={-1}>
            {title}
          </h2>
          {canSave && (
            <button className="btn btn-sm btn-primary" type="submit" disabled={saving}>
              {buttonLabel}
            </button>
          )}
        </div>
        <div className="card-b oc-pj-body">
          <div className="small oc-pj-status" role="status">
            {status !== null && <p>{status}</p>}
          </div>
          {formError !== null && (
            <p className="small bad-fg oc-pj-form-err" role="alert">
              {formError}
            </p>
          )}
          {builtin && (
            <p className="small muted oc-pj-note">
              Alerts that match no project land here. Its name is fixed, and it has no New Relic
              apps, resource groups or repositories.
            </p>
          )}
          {isNew && isAdmin && (
            <p className="small muted oc-pj-note">
              Repositories and report recipients can be set once the project is created.
            </p>
          )}
          <div className="oc-pj-fields">
            <Field
              label="Name"
              value={name}
              onChange={edit("name", setName)}
              readOnly={!coreEditable || saving}
              error={errors.name}
              inputRef={nameRef}
            />
            {showAdminFields && (
              <Field
                label="Report recipients"
                value={recipients}
                onChange={edit("recipients", setRecipientsText)}
                multiline
                readOnly={adminReadOnly}
                adminOnly
                hint="Allowlisted emails only. One per line."
                error={errors.recipients}
                areaRef={recipientsRef}
              />
            )}
            {coreEditable && (
              <>
                <Field
                  label="New Relic apps"
                  value={apps}
                  onChange={edit("newrelic_apps", setApps)}
                  multiline
                  readOnly={saving}
                  hint="One per line. Alerts from these apps open investigations here."
                  error={errors.newrelic_apps}
                  areaRef={appsRef}
                />
                <Field
                  label="Azure resource groups"
                  value={groups}
                  onChange={edit("resource_groups", setGroups)}
                  multiline
                  readOnly={saving}
                  hint="One per line."
                  error={errors.resource_groups}
                  areaRef={groupsRef}
                />
              </>
            )}
            {showRepositories && (
              <Field
                label="Repositories on the company MCP"
                value={repos}
                onChange={edit("repositories", setRepos)}
                multiline
                readOnly={adminReadOnly}
                adminOnly
                hint="One per line, as owner/name. Investigations of this project may read these repositories and no others, through the company MCP. Nothing here clones or indexes code."
                error={errors.repositories}
                areaRef={reposRef}
                wide
              />
            )}
          </div>
        </div>
      </form>
      {blocker.state === "blocked" && blocker !== confirmed && (
        <ConfirmDialog
          title="Discard unsaved edits?"
          body={
            base === null
              ? "This project has not been created. If you leave, what you typed is lost."
              : `Your edits to ${base.name} are not saved. If you leave, they are lost.`
          }
          action="Discard edits"
          onConfirm={confirmLeave}
          onCancel={cancelLeave}
        />
      )}
    </>
  );
}
