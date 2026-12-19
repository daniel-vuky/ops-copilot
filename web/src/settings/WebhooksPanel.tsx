import { useQueryClient } from "@tanstack/react-query";
import {
  useEffect,
  useId,
  useRef,
  useState,
  useSyncExternalStore,
  type KeyboardEvent,
} from "react";
import { createPortal } from "react-dom";
import { ApiError, errorText } from "../api/client";
import type { Webhook, WebhookSource } from "../api/types";
import { useUser } from "../auth/UserContext";
import {
  rotateWebhook,
  shownLast4,
  sourceLabel,
  sourcePlace,
  useWebhooks,
  webhooksQueryKey,
} from "./api";
import { formatDateTime } from "./format";
import { makeRestInert } from "./inert";
import { missedSnapshot, setMissed, subscribeMissed } from "./missedWebhooks";

/** Request is one create or rotate: the source and whether a token was set. */
type Request = { source: WebhookSource; last4: string; rotate: boolean };

/** Shown is the one-time URL of a create or rotate and the request it answered. */
type Shown = { request: Request; url: string };

/** URLDialogProps feed the one-time URL dialog. */
type URLDialogProps = {
  request: Request;
  url: string;
  /** onDone closes the dialog and clears the URL from memory. */
  onDone: () => void;
};

/**
 * URLDialog shows a new webhook URL once, with Copy URL and Done (ADR 0012
 * §15). It is a modal dialog rendered at the end of the body, so the shell's
 * containers do not clip the overlay; the rest of the page is inert while it
 * is open. Focus starts on Copy URL and stays in the dialog until Done: Tab
 * cycles between its two buttons, and a click elsewhere in it focuses the
 * dialog itself. If the copy fails, the URL is selected so it can be copied
 * from the keyboard. The URL is never put in a title, a URL or storage.
 */
function URLDialog({ request, url, onDone }: URLDialogProps) {
  const titleId = useId();
  const bodyId = useId();
  const hostRef = useRef<HTMLDivElement>(null);
  const copyRef = useRef<HTMLButtonElement>(null);
  const doneRef = useRef<HTMLButtonElement>(null);
  const urlRef = useRef<HTMLPreElement>(null);
  const [copied, setCopied] = useState<"no" | "yes" | "failed">("no");
  const label = sourceLabel(request.source);

  useEffect(() => {
    const restore = makeRestInert(hostRef.current);
    copyRef.current?.focus();
    return restore;
  }, []);

  async function copy() {
    try {
      await navigator.clipboard.writeText(url);
      setCopied("yes");
    } catch {
      if (urlRef.current !== null) {
        window.getSelection()?.selectAllChildren(urlRef.current);
      }
      setCopied("failed");
    }
  }

  /** trap keeps Tab between the dialog's two buttons. */
  function trap(e: KeyboardEvent<HTMLDivElement>) {
    if (e.key !== "Tab") {
      return;
    }
    const first = copyRef.current;
    const last = doneRef.current;
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault();
      last?.focus();
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      first?.focus();
    } else if (document.activeElement !== first && document.activeElement !== last) {
      e.preventDefault();
      first?.focus();
    }
  }

  const title = request.rotate ? `New ${label} webhook URL` : `${label} webhook URL`;
  const body = request.rotate
    ? `The old URL has stopped working. Paste this one into ${sourcePlace(request.source)} now. It is shown only once.`
    : `Paste this URL into ${sourcePlace(request.source)}. It is shown only once.`;

  return createPortal(
    <div className="oc-root oc-dialog-host" ref={hostRef}>
      <div className="overlay">
        <div
          className="dialog oc-st-dialog"
          role="dialog"
          aria-modal="true"
          tabIndex={-1}
          aria-labelledby={titleId}
          aria-describedby={bodyId}
          onKeyDown={trap}
        >
          <h2 className="h2" id={titleId}>
            {title}
          </h2>
          <p className="small oc-st-dialog-text" id={bodyId}>
            {body}
          </p>
          <pre className="code-block oc-st-url" ref={urlRef}>
            {url}
          </pre>
          <div className="small oc-st-copied" role="status">
            {copied === "yes" && <p>Copied.</p>}
            {copied === "failed" && (
              <p>Could not copy. The URL is selected: copy it with Ctrl+C or Cmd+C.</p>
            )}
          </div>
          <div className="row oc-st-actions">
            <button className="btn" type="button" ref={copyRef} onClick={() => void copy()}>
              Copy URL
            </button>
            <button className="btn btn-primary" type="button" ref={doneRef} onClick={onDone}>
              Done
            </button>
          </div>
        </div>
      </div>
    </div>,
    document.body,
  );
}

/** SourceRowProps feed one source's row. */
type SourceRowProps = {
  hook: Webhook;
  displayTZ: string;
  busy: boolean;
  onAct: (request: Request) => void;
  buttonRef: (el: HTMLButtonElement | null) => void;
};

/** SourceRow is one source: its state, masked path and last accepted time, and its action. */
function SourceRow({ hook, displayTZ, busy, onAct, buttonRef }: SourceRowProps) {
  const label = sourceLabel(hook.source);
  const set = hook.state === "set";
  return (
    <li className="li">
      <span className={set ? "pill p-success" : "pill p-neutral"}>{set ? "Set" : "Not set"}</span>
      <span className="grow">
        <span className="strong">{label}</span>
        {set && (
          <span className="mono small muted oc-st-hint">
            <span className="oc-st-path">{hook.path_hint ?? ""}</span>
            {" · "}
            {hook.last_accepted_at === null ? (
              "nothing accepted yet"
            ) : (
              <>
                last accepted <span>{formatDateTime(hook.last_accepted_at, displayTZ)}</span>
              </>
            )}
          </span>
        )}
      </span>
      <button
        className="btn btn-sm"
        type="button"
        ref={buttonRef}
        disabled={busy}
        aria-label={set ? `Rotate ${label} token` : `Create ${label} webhook URL`}
        onClick={() =>
          onAct({ source: hook.source, last4: shownLast4(set ? hook.path_hint : null), rotate: set })
        }
      >
        {set ? "Rotate token" : "Create"}
      </button>
    </li>
  );
}

/**
 * isRefusal says whether err is a 4xx answer: the request was refused, by
 * the server or by a proxy in front of it, and changed nothing. A 2xx whose
 * body is not JSON (bad_response) is not a refusal.
 */
function isRefusal(err: unknown): boolean {
  return (
    err instanceof ApiError &&
    err.status >= 400 &&
    err.status < 500 &&
    err.code !== "bad_response"
  );
}

/**
 * problemText is what the panel says when a create or rotate fails. A 409
 * means the source changed since the list loaded, whoever changed it, and
 * nothing was done. Any other 4xx is a refusal: nothing was done either.
 * Anything else (no answer, a 5xx such as a proxy's 504, or an answer that
 * is not JSON) may follow a committed write, so a new token may have been set
 * anyway: the refetched masked path tells.
 */
function problemText(err: unknown, request: Request): string {
  const label = sourceLabel(request.source);
  if (err instanceof ApiError && err.status === 409 && err.code === "duplicate") {
    return `${label} changed since the list loaded, so nothing was done. The list now shows its current state.`;
  }
  const verb = request.rotate ? "rotate the" : "create the";
  const text = `Could not ${verb} ${label} URL: ${errorText(err)}`;
  if (!isRefusal(err)) {
    return request.rotate
      ? `${text}. If its masked path has changed, the old URL has stopped working: rotate again to get a new one.`
      : `${text}. If it now shows as set, rotate its token to get a URL.`;
  }
  return text;
}

/**
 * missedText is what the next panel says about a create or rotate answered
 * after the admin left Settings. failure is null on success; otherwise it
 * wraps the thrown value, which may itself be undefined. It never holds the
 * URL.
 */
function missedText(request: Request, failure: { err: unknown } | null): string {
  const label = sourceLabel(request.source);
  if (failure === null) {
    return request.rotate
      ? `The ${label} token was rotated after you left Settings, so the new URL was not shown and the old URL has stopped working. Rotate its token again to get a URL.`
      : `The ${label} webhook URL was created after you left Settings, so it was not shown. Rotate its token to get a URL.`;
  }
  return `After you left Settings: ${problemText(failure.err, request)}`;
}

/** allSources is the order of the notes while the list has not loaded. */
const allSources: readonly WebhookSource[] = ["newrelic", "azure"];

/**
 * WebhooksPanel is the admin-only Webhooks panel (UC-12, ADR 0012 §15): each
 * source with its state, "Create" when not set, or the masked path, the last
 * accepted time and "Rotate token". A create or rotate sends the last4 the
 * admin saw; the new URL is shown once in a dialog and lives only in this
 * component's state, never in the query or mutation cache, until Done (or
 * leaving the screen) drops it. A 409 means the source changed meanwhile:
 * the panel says so and refetches. An answer that arrives after the admin
 * left is not shown; the panel that admin sees next says so per source
 * (never the URL), until that source's next create or rotate, or Dismiss.
 */
export function WebhooksPanel() {
  const queryClient = useQueryClient();
  const { user } = useUser();
  const titleId = useId();
  const hooks = useWebhooks(true);
  const notes = useSyncExternalStore(subscribeMissed, missedSnapshot);
  const buttons = useRef(new Map<WebhookSource, HTMLButtonElement>());
  // titleRef takes focus after Dismiss, which removes the focused button.
  const titleRef = useRef<HTMLHeadingElement>(null);
  // inFlight is set before the request and cleared when it settles, so a
  // second click in the same tick (before pending renders) sends nothing.
  const inFlight = useRef(false);
  // mounted is false once the panel has gone, so an outcome that arrives
  // later goes to the note for the panel shown next instead of this one.
  const mounted = useRef(true);
  // focusAfter is the source whose button takes focus once the dialog is gone.
  const focusAfter = useRef<WebhookSource | null>(null);
  const [problem, setProblem] = useState<string | null>(null);
  const [pending, setPending] = useState(false);
  const [shown, setShown] = useState<Shown | null>(null);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  async function act(request: Request) {
    if (inFlight.current) {
      return;
    }
    // owner is who started the request, captured now: only that admin sees
    // a note about it.
    const owner = user.email;
    inFlight.current = true;
    setProblem(null);
    setMissed(request.source, null);
    setPending(true);
    try {
      const { url } = await rotateWebhook(request.source, request.last4);
      if (mounted.current) {
        setShown({ request, url });
      } else {
        setMissed(request.source, { owner, text: missedText(request, null) });
      }
    } catch (err) {
      if (mounted.current) {
        setProblem(problemText(err, request));
      } else {
        setMissed(request.source, { owner, text: missedText(request, { err }) });
      }
    } finally {
      inFlight.current = false;
      setPending(false);
      // Not awaited: the URL shows at once even if the refetch stalls.
      void queryClient.invalidateQueries({ queryKey: webhooksQueryKey, exact: true });
    }
  }

  function done() {
    focusAfter.current = shown?.request.source ?? null;
    setShown(null);
  }

  const dialogOpen = shown !== null;
  // busy disables the row buttons while a create or rotate is in flight and
  // while the list refetch after it is: until the new masked path shows, a
  // rotate would send a stale last4 and be refused with 409.
  const busy = pending || hooks.isFetching;

  // After the dialog has unmounted and lifted inert from the page, return
  // focus to the button that opened it, once that button is enabled again,
  // but only if focus is still where closing the dialog left it: if the
  // admin has moved it meanwhile, a late move would steal the next key press.
  useEffect(() => {
    if (dialogOpen || busy || focusAfter.current === null) {
      return;
    }
    const active = document.activeElement;
    if (active === null || active === document.body) {
      buttons.current.get(focusAfter.current)?.focus();
    }
    focusAfter.current = null;
  }, [dialogOpen, busy]);

  const sources = hooks.data?.webhooks.map((hook) => hook.source) ?? allSources;
  const missed = sources.flatMap((source) => {
    const note = notes[source];
    return note !== undefined && note.owner === user.email ? [{ source, text: note.text }] : [];
  });

  let content;
  if (hooks.data !== undefined) {
    const displayTZ = hooks.data.display_tz;
    content = (
      <ul className="list oc-st-list">
        {hooks.data.webhooks.map((hook) => (
          <SourceRow
            key={hook.source}
            hook={hook}
            displayTZ={displayTZ}
            busy={busy}
            onAct={(request) => void act(request)}
            buttonRef={(el) => {
              if (el === null) {
                buttons.current.delete(hook.source);
              } else {
                buttons.current.set(hook.source, el);
              }
            }}
          />
        ))}
      </ul>
    );
  } else if (hooks.error !== null) {
    content = (
      <div className="state" role="alert">
        <p className="state-title">Could not load the webhooks</p>
        <p className="state-body">{errorText(hooks.error)}</p>
        <button className="btn" type="button" onClick={() => void hooks.refetch()}>
          Retry
        </button>
      </div>
    );
  } else {
    content = (
      <div className="card-b oc-st-skel" aria-busy="true">
        <span className="sr">Loading the webhooks…</span>
        <span className="skel oc-skel-line" />
        <span className="skel oc-skel-line" />
      </div>
    );
  }

  return (
    <section className="glass" aria-labelledby={titleId}>
      <div className="card-h">
        <h2 className="card-t oc-st-title" id={titleId} ref={titleRef} tabIndex={-1}>
          Webhooks
        </h2>
        <span className="tag">Admin</span>
      </div>
      {missed.map(({ source, text }) => (
        <div className="row oc-st-problem oc-st-missed" key={source}>
          <p className="small bad-fg grow" role="alert">
            {text}
          </p>
          <button
            className="btn btn-sm"
            type="button"
            aria-label={`Dismiss the ${sourceLabel(source)} note`}
            onClick={() => {
              setMissed(source, null);
              titleRef.current?.focus();
            }}
          >
            Dismiss
          </button>
        </div>
      ))}
      {problem !== null && (
        <p className="small bad-fg oc-st-problem" role="alert">
          {problem}
        </p>
      )}
      {content}
      <div className="card-f">
        <span className="small muted">
          The token is part of the URL you paste into the source. Rotating stops the old URL at
          once, so update the source right after.
        </span>
      </div>
      {shown !== null && <URLDialog request={shown.request} url={shown.url} onDone={done} />}
    </section>
  );
}
