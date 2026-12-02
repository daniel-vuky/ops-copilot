import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { ApiError, errorText } from "../api/client";
import type { ApiKey, CreatedApiKey } from "../api/types";
import { createKey, keysQueryKey, revokeKey, useKeys } from "./api";
import { formatDateTime } from "./format";
import { ConfirmDialog, Modal } from "./Modal";

/** expiryDays are the expiries Create key offers (ADR 0014 decision 11); the server allows 1–365. */
const expiryDays = [30, 90, 180, 365] as const;

/** defaultDays is the expiry the form starts with. */
const defaultDays = 90;

/** nameMax is the most characters of a key name after trimming (ADR 0014 decision 8). */
const nameMax = 100;

/** FieldError is a message tied to the name field; each one is a new object, so it refocuses the field. */
type FieldError = { text: string };

/** CreateKeyDialogProps feed the Create key form. */
type CreateKeyDialogProps = {
  pending: boolean;
  problem: string | null;
  fieldError: FieldError | null;
  onSubmit: (name: string, days: number) => void;
  /** onEdit is called when the name changes, so its error goes. */
  onEdit: () => void;
  onCancel: () => void;
};

/**
 * CreateKeyDialog asks for a key's name and expiry (a select of 30, 90, 180
 * and 365 days). Focus starts on the name. While the create is in flight
 * nothing can be changed or cancelled, so the answer is never lost: Cancel
 * and the submit button are aria-disabled rather than disabled, so the
 * focused one keeps focus, and the panel ignores their clicks. A name the
 * form itself refuses (empty, over 100 characters) is shown next to it,
 * which then takes focus, until the name is edited; a refusal from the
 * server (400 with its fixed reason, 409 past 20 live keys) is shown above
 * the buttons. Escape cancels when nothing is in flight.
 */
function CreateKeyDialog({
  pending,
  problem,
  fieldError,
  onSubmit,
  onEdit,
  onCancel,
}: CreateKeyDialogProps) {
  const titleId = useId();
  const nameId = useId();
  const daysId = useId();
  const hintId = useId();
  const errorId = useId();
  const nameRef = useRef<HTMLInputElement>(null);
  const [name, setName] = useState("");
  const [days, setDays] = useState<number>(defaultDays);

  useEffect(() => {
    if (fieldError !== null) {
      nameRef.current?.focus();
    }
  }, [fieldError]);

  function submit(e: FormEvent) {
    e.preventDefault();
    onSubmit(name, days);
  }

  const describedBy = [fieldError !== null ? errorId : null, hintId].filter((v) => v !== null).join(" ");

  return (
    <Modal labelledBy={titleId} initialFocus={nameRef} onEscape={pending ? undefined : onCancel}>
      <h2 className="h2" id={titleId}>
        Create an API key
      </h2>
      <form className="oc-st-form" onSubmit={submit} noValidate>
        <div className="field">
          <span>
            <label htmlFor={nameId}>Name</label>
          </span>
          <input
            id={nameId}
            ref={nameRef}
            className="input"
            value={name}
            readOnly={pending}
            onChange={(e) => {
              setName(e.target.value);
              onEdit();
            }}
            aria-invalid={fieldError !== null ? true : undefined}
            aria-describedby={describedBy}
            autoComplete="off"
            spellCheck={false}
          />
          {fieldError !== null && (
            <span className="hint oc-st-err" id={errorId}>
              {fieldError.text}
            </span>
          )}
          <span className="hint" id={hintId}>
            Say where the key is used, such as the script or the machine.
          </span>
        </div>
        <div className="field">
          <span>
            <label htmlFor={daysId}>Expires in</label>
          </span>
          <select
            id={daysId}
            className="select"
            value={days}
            disabled={pending}
            onChange={(e) => setDays(Number(e.target.value))}
          >
            {expiryDays.map((d) => (
              <option key={d} value={d}>
                {d} days
              </option>
            ))}
          </select>
        </div>
        {problem !== null && (
          <p className="small bad-fg oc-st-problem" role="alert">
            {problem}
          </p>
        )}
        <div className="row oc-st-actions">
          <button
            className="btn"
            type="button"
            aria-disabled={pending ? true : undefined}
            onClick={onCancel}
          >
            Cancel
          </button>
          <button
            className="btn btn-primary"
            type="submit"
            aria-disabled={pending ? true : undefined}
          >
            {pending ? "Creating…" : "Create key"}
          </button>
        </div>
      </form>
    </Modal>
  );
}

/** NewKeyDialogProps feed the one-time key dialog. */
type NewKeyDialogProps = {
  created: CreatedApiKey;
  displayTZ: string;
  /** zoneNote writes "UTC" after the expiry, when displayTZ is not known yet and UTC stands in. */
  zoneNote: boolean;
  /** onDone closes the dialog and clears the key from memory. */
  onDone: () => void;
};

/**
 * NewKeyDialog shows a new key once, with its name and expiry, Copy key and
 * Done (ADR 0014 decision 11). Focus starts on Copy key; Escape does
 * nothing, so the key is not lost by accident. If the copy fails, the key
 * is selected so it can be copied from the keyboard. The key is never put
 * in a title, a URL or storage.
 */
function NewKeyDialog({ created, displayTZ, zoneNote, onDone }: NewKeyDialogProps) {
  const titleId = useId();
  const bodyId = useId();
  const copyRef = useRef<HTMLButtonElement>(null);
  const keyRef = useRef<HTMLPreElement>(null);
  const [copied, setCopied] = useState<"no" | "yes" | "failed">("no");

  /**
   * copy empties the status line first, so each click refills it and a
   * second copy is announced again, as UseFromClaude does.
   */
  async function copy() {
    setCopied("no");
    try {
      await navigator.clipboard.writeText(created.key);
      setCopied("yes");
    } catch {
      if (keyRef.current !== null) {
        window.getSelection()?.selectAllChildren(keyRef.current);
      }
      setCopied("failed");
    }
  }

  return (
    <Modal labelledBy={titleId} describedBy={bodyId} initialFocus={copyRef}>
      <h2 className="h2" id={titleId}>
        Copy your new key now
      </h2>
      <p className="small oc-st-dialog-text" id={bodyId}>
        This is the only time the full key is shown. It will not be shown again, so store it
        somewhere safe now.
      </p>
      <pre className="code-block oc-st-url" ref={keyRef}>
        {created.key}
      </pre>
      <dl className="kv">
        <dt>Name</dt>
        <dd>{created.name}</dd>
        <dt>Expires</dt>
        <dd className="mono">
          {formatDateTime(created.expires_at, displayTZ)}
          {zoneNote && " UTC"}
        </dd>
      </dl>
      <div className="small oc-st-copied" role="status">
        {copied === "yes" && <p>Copied.</p>}
        {copied === "failed" && (
          <p>Could not copy. The key is selected: copy it with Ctrl+C or Cmd+C.</p>
        )}
      </div>
      <div className="row oc-st-actions">
        <button className="btn" type="button" ref={copyRef} onClick={() => void copy()}>
          Copy key
        </button>
        <button className="btn btn-primary" type="button" onClick={onDone}>
          Done
        </button>
      </div>
    </Modal>
  );
}

/** KeyRowProps feed one key's row. */
type KeyRowProps = {
  apiKey: ApiKey;
  displayTZ: string;
  busy: boolean;
  onRevoke: (k: ApiKey) => void;
  buttonRef: (el: HTMLButtonElement | null) => void;
};

/**
 * KeyRow is one live key: name, owner, last use, display prefix, expiry and
 * Revoke. Revoke's name is fixed by ADR 0014 decision 11; its description
 * (the owner and the prefix) tells apart keys that share a name.
 */
function KeyRow({ apiKey: k, displayTZ, busy, onRevoke, buttonRef }: KeyRowProps) {
  const ownerId = useId();
  const prefixId = useId();
  return (
    <li className="li oc-st-key">
      <span className="grow oc-st-key-name">
        <span className="strong">{k.name}</span>
        <span className="small muted oc-st-hint">
          <span id={ownerId}>{k.owner}</span> ·{" "}
          {k.last_used_at === null ? (
            "never used"
          ) : (
            <>
              last used <span className="mono">{formatDateTime(k.last_used_at, displayTZ)}</span>
            </>
          )}
        </span>
      </span>
      <span className="secret" id={prefixId}>
        {k.prefix}…
      </span>
      <span className="small muted">
        Expires <span className="mono">{formatDateTime(k.expires_at, displayTZ)}</span>
      </span>
      <button
        className="btn btn-sm btn-danger"
        type="button"
        ref={buttonRef}
        disabled={busy}
        aria-label={`Revoke key ${k.name}`}
        aria-describedby={`${ownerId} ${prefixId}`}
        onClick={() => onRevoke(k)}
      >
        Revoke
      </button>
    </li>
  );
}

/**
 * isRefusal says whether err is a 4xx answer: the request was refused and
 * changed nothing. A 2xx whose body is not JSON (bad_response) is not one.
 */
function isRefusal(err: unknown): boolean {
  return (
    err instanceof ApiError && err.status >= 400 && err.status < 500 && err.code !== "bad_response"
  );
}

/**
 * hasKey says whether a create's answer carries the key. A 2xx with an empty
 * body (which a proxy can send) reaches here as undefined.
 */
function hasKey(answer: unknown): answer is CreatedApiKey {
  return (
    typeof answer === "object" &&
    answer !== null &&
    typeof (answer as { key?: unknown }).key === "string"
  );
}

/**
 * createProblem is what the form says when a create fails. A refusal (409
 * for the 21st live key, 400, 413) created nothing and shows the server's
 * message. Anything else (no answer, a 5xx, a 2xx that is not JSON or
 * carries no key) may follow a committed create whose key was never shown:
 * the refetched list tells, and that key is better revoked.
 */
function createProblem(err: unknown): string {
  const text = `Could not create the key: ${errorText(err)}`;
  return isRefusal(err)
    ? text
    : `${text}. If a new key shows in the list, revoke it and create another.`;
}

/**
 * ApiKeysPanel is the API keys panel of Settings (UC-09, ADR 0014 decisions
 * 8 and 11): "Your API keys" for a member, "API keys · everyone" for an
 * admin, as the server lists them (live only; the server decides whose).
 * Create key asks for a name and an expiry; the key is created with a plain
 * await, as WebhooksPanel does, and lives only in this component's state,
 * never in the query or mutation cache, until Done (or leaving the screen)
 * drops it. Revoke asks first, naming the key, its prefix and its owner,
 * and its button stays disabled until the list refetch after it lands. A
 * state update after the panel has gone is ignored by React, so a late
 * answer sets nothing. A list whose refetch fails stays, under a line that
 * says it may be out of date, as the Knowledge list does.
 */
export function ApiKeysPanel({ admin }: { admin: boolean }) {
  const queryClient = useQueryClient();
  const titleId = useId();
  const titleRef = useRef<HTMLHeadingElement>(null);
  const createRef = useRef<HTMLButtonElement>(null);
  const keys = useKeys();
  const buttons = useRef(new Map<number, HTMLButtonElement>());
  // creating is set before a create and cleared when it settles;
  // revokingIds holds the ids being revoked, from before the request until
  // the list refetch after it lands. Either way a second click in the same
  // tick sends nothing.
  const creating = useRef(false);
  const revokingIds = useRef(new Set<number>());
  // focusAfter is the element that takes focus once a dialog has gone.
  const focusAfter = useRef<HTMLElement | null>(null);
  const [formOpen, setFormOpen] = useState(false);
  const [pending, setPending] = useState(false);
  const [formProblem, setFormProblem] = useState<string | null>(null);
  const [fieldError, setFieldError] = useState<FieldError | null>(null);
  const [created, setCreated] = useState<CreatedApiKey | null>(null);
  const [confirming, setConfirming] = useState<ApiKey | null>(null);
  const [revoking, setRevoking] = useState<ReadonlySet<number>>(new Set());
  const [problem, setProblem] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);

  const dialogOpen = formOpen || created !== null || confirming !== null;

  // Once a dialog has unmounted and lifted inert from the page, move focus
  // where closing it should leave it, unless focus has moved meanwhile.
  useEffect(() => {
    if (dialogOpen || focusAfter.current === null) {
      return;
    }
    const active = document.activeElement;
    if (active === null || active === document.body) {
      focusAfter.current.focus();
    }
    focusAfter.current = null;
  }, [dialogOpen]);

  function openForm() {
    setFormProblem(null);
    setFieldError(null);
    setStatus(null);
    setFormOpen(true);
  }

  function closeForm() {
    if (creating.current) {
      return;
    }
    focusAfter.current = createRef.current;
    setFormOpen(false);
  }

  async function create(rawName: string, days: number) {
    if (creating.current) {
      return;
    }
    const name = rawName.trim();
    if (name === "") {
      setFieldError({ text: "Enter a name." });
      return;
    }
    if ([...name].length > nameMax) {
      setFieldError({ text: `Use at most ${nameMax} characters.` });
      return;
    }
    creating.current = true;
    setFieldError(null);
    setFormProblem(null);
    setPending(true);
    try {
      const answer: unknown = await createKey(name, days);
      if (!hasKey(answer)) {
        // The create may have committed: say so, as for an answer that is not JSON.
        throw new ApiError(201, "bad_response", "The server answered without the key");
      }
      setFormOpen(false);
      setCreated(answer);
    } catch (err) {
      setFormProblem(createProblem(err));
    } finally {
      creating.current = false;
      setPending(false);
      // Not awaited: the key shows at once even if the refetch stalls.
      void queryClient.invalidateQueries({ queryKey: keysQueryKey, exact: true });
    }
  }

  function done() {
    focusAfter.current = createRef.current;
    setCreated(null);
  }

  function cancelRevoke() {
    if (confirming !== null) {
      focusAfter.current = buttons.current.get(confirming.id) ?? null;
    }
    setConfirming(null);
  }

  async function revoke(k: ApiKey) {
    focusAfter.current = titleRef.current;
    setConfirming(null);
    if (revokingIds.current.has(k.id)) {
      return;
    }
    revokingIds.current.add(k.id);
    setProblem(null);
    setStatus(null);
    setRevoking(new Set(revokingIds.current));
    try {
      await revokeKey(k.id);
      setStatus(`Revoked key ${k.name}.`);
    } catch (err) {
      setProblem(`Could not revoke key ${k.name}: ${errorText(err)}`);
    }
    // The button stays disabled until the refetch lands, so a second click
    // on a row that is going away sends nothing.
    await queryClient.invalidateQueries({ queryKey: keysQueryKey, exact: true });
    revokingIds.current.delete(k.id);
    setRevoking(new Set(revokingIds.current));
  }

  const displayTZ = keys.data?.display_tz ?? "UTC";
  let content;
  if (keys.data !== undefined) {
    content =
      keys.data.keys.length === 0 ? (
        <div className="state">
          <p className="state-title">No live keys</p>
          <p className="state-body">Create one for a script or a tool that reads documents.</p>
        </div>
      ) : (
        <ul className="list oc-st-list">
          {keys.data.keys.map((k) => (
            <KeyRow
              key={k.id}
              apiKey={k}
              displayTZ={displayTZ}
              busy={revoking.has(k.id)}
              onRevoke={setConfirming}
              buttonRef={(el) => {
                if (el === null) {
                  buttons.current.delete(k.id);
                } else {
                  buttons.current.set(k.id, el);
                }
              }}
            />
          ))}
        </ul>
      );
  } else if (keys.error !== null) {
    content = (
      <div className="state" role="alert">
        <p className="state-title">Could not load the keys</p>
        <p className="state-body">{errorText(keys.error)}</p>
        <button className="btn" type="button" onClick={() => void keys.refetch()}>
          Retry
        </button>
      </div>
    );
  } else {
    content = (
      <div className="card-b oc-st-skel" aria-busy="true">
        <span className="sr">Loading the keys…</span>
        <span className="skel oc-skel-line" />
        <span className="skel oc-skel-line" />
      </div>
    );
  }

  return (
    <section className="glass" aria-labelledby={titleId}>
      <div className="card-h">
        <h2 className="card-t oc-st-title" id={titleId} ref={titleRef} tabIndex={-1}>
          {admin ? "API keys · everyone" : "Your API keys"}
        </h2>
        <button className="btn btn-sm" type="button" ref={createRef} onClick={openForm}>
          Create key
        </button>
      </div>
      <div className="small oc-st-status oc-st-problem" role="status">
        {status !== null && <p>{status}</p>}
      </div>
      {problem !== null && (
        <p className="small bad-fg oc-st-problem" role="alert">
          {problem}
        </p>
      )}
      {keys.isError && keys.data !== undefined && (
        <p className="small bad-fg oc-st-problem">Could not refresh the list; it may be out of date.</p>
      )}
      {content}
      <div className="card-f">
        <span className="small muted">
          Keys read documents only (<span className="mono">docs:read</span>) and expire within{" "}
          <span className="mono">365</span> days. Send one as{" "}
          <span className="mono">Authorization: Bearer</span> or{" "}
          <span className="mono">x-api-key</span>.
        </span>
      </div>
      {formOpen && (
        <CreateKeyDialog
          pending={pending}
          problem={formProblem}
          fieldError={fieldError}
          onSubmit={(name, days) => void create(name, days)}
          onEdit={() => setFieldError(null)}
          onCancel={closeForm}
        />
      )}
      {created !== null && (
        <NewKeyDialog
          created={created}
          displayTZ={displayTZ}
          zoneNote={keys.data === undefined}
          onDone={done}
        />
      )}
      {confirming !== null && (
        <ConfirmDialog
          title={`Revoke key ${confirming.name}?`}
          body={`Anything that sends this key (${confirming.prefix}…) loses access at once. It belongs to ${confirming.owner}.`}
          action="Revoke"
          onConfirm={() => void revoke(confirming)}
          onCancel={cancelRevoke}
        />
      )}
    </section>
  );
}
