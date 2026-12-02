import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useRef, useState } from "react";
import { errorText } from "../api/client";
import type { McpConnection } from "../api/types";
import { connectionsQueryKey, revokeConnection, useConnections } from "./api";
import { formatDateTime } from "./format";
import { ConfirmDialog } from "./Modal";

/**
 * appLabel names a connection's app in a button label and a confirmation:
 * its name, or, when the client gave none, the unnamed app at its redirect
 * host, so the label still tells connections apart.
 */
function appLabel(c: McpConnection): string {
  return c.app.trim() === "" ? `the unnamed app at ${c.redirect_host}` : c.app;
}

/** revokeLabel is the accessible name of a connection's Revoke button (ADR 0014 decision 11). */
function revokeLabel(c: McpConnection): string {
  return `Revoke ${appLabel(c)} for ${c.email}`;
}

/** ConnectionRowProps feed one connection's row. */
type ConnectionRowProps = {
  connection: McpConnection;
  displayTZ: string;
  busy: boolean;
  onRevoke: (c: McpConnection) => void;
  buttonRef: (el: HTMLButtonElement | null) => void;
};

/**
 * ConnectionRow is one live connection: the app (its name and redirect host,
 * "(local app)" after a loopback host), the person, when it connected, when
 * it was last used and when it expires, and Revoke. The app's name is the
 * client's own text and is rendered as text only (ADR 0002 §6). Revoke's
 * name is fixed by ADR 0014 decision 11; its description (the redirect host
 * and the connected time) tells apart two connections of one app and person.
 */
function ConnectionRow({ connection: c, displayTZ, busy, onRevoke, buttonRef }: ConnectionRowProps) {
  const named = c.app.trim() !== "";
  const hostId = useId();
  const connectedId = useId();
  return (
    <tr>
      <td className="oc-st-app">
        {named ? <span className="strong">{c.app}</span> : <span className="muted">The app gave no name</span>}
        <div className="small muted">
          <span className="mono" id={hostId}>
            {c.redirect_host}
          </span>
          {c.loopback && " (local app)"}
        </div>
      </td>
      <td className="small oc-st-person">{c.email}</td>
      <td className="mono small" id={connectedId}>
        {formatDateTime(c.created_at, displayTZ)}
      </td>
      <td className="mono small">
        {c.last_used_at === null ? "never used" : formatDateTime(c.last_used_at, displayTZ)}
      </td>
      <td className="mono small">{formatDateTime(c.expires_at, displayTZ)}</td>
      <td className="r">
        <button
          className="btn btn-sm btn-danger"
          type="button"
          ref={buttonRef}
          disabled={busy}
          aria-label={revokeLabel(c)}
          aria-describedby={`${hostId} ${connectedId}`}
          onClick={() => onRevoke(c)}
        >
          Revoke
        </button>
      </td>
    </tr>
  );
}

/**
 * ConnectionsPanel is the MCP connections panel of Settings (UC-09, ADR 0014
 * decisions 9 and 11): "Your MCP connections" for a member, "MCP
 * connections · everyone" for an admin, as the server lists them (live
 * only; the server decides whose). Revoke asks first, naming the app and
 * the person, then ends the connection's access at once (ADR 0011 §3) and
 * refetches the list. Focus goes back to the Revoke button on Cancel, and
 * to the panel's title once a revoke is sent, since its row then goes away.
 * A list whose refetch fails stays, under a line that says it may be out of
 * date, as the Knowledge list does.
 */
export function ConnectionsPanel({ admin }: { admin: boolean }) {
  const queryClient = useQueryClient();
  const titleId = useId();
  const titleRef = useRef<HTMLHeadingElement>(null);
  const list = useConnections();
  const buttons = useRef(new Map<number, HTMLButtonElement>());
  // inFlight holds the ids being revoked, from before the request until the
  // list refetch after it lands, so a second confirm in the same tick sends
  // nothing.
  const inFlight = useRef(new Set<number>());
  // focusAfter is the element that takes focus once the dialog has gone.
  const focusAfter = useRef<HTMLElement | null>(null);
  const [confirming, setConfirming] = useState<McpConnection | null>(null);
  const [revoking, setRevoking] = useState<ReadonlySet<number>>(new Set());
  const [problem, setProblem] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);

  // Once the dialog has unmounted and lifted inert from the page, move focus
  // where closing it should leave it, unless focus has moved meanwhile.
  useEffect(() => {
    if (confirming !== null || focusAfter.current === null) {
      return;
    }
    const active = document.activeElement;
    if (active === null || active === document.body) {
      focusAfter.current.focus();
    }
    focusAfter.current = null;
  }, [confirming]);

  function cancel() {
    if (confirming !== null) {
      focusAfter.current = buttons.current.get(confirming.id) ?? null;
    }
    setConfirming(null);
  }

  async function revoke(c: McpConnection) {
    focusAfter.current = titleRef.current;
    setConfirming(null);
    if (inFlight.current.has(c.id)) {
      return;
    }
    inFlight.current.add(c.id);
    setProblem(null);
    setStatus(null);
    setRevoking(new Set(inFlight.current));
    const what = `${appLabel(c)} for ${c.email}`;
    // A state update after the panel has gone is ignored by React.
    try {
      await revokeConnection(c.id);
      setStatus(`Revoked ${what}.`);
    } catch (err) {
      setProblem(`Could not revoke ${what}: ${errorText(err)}`);
    }
    // The button stays disabled until the refetch lands, so a second click
    // on a row that is going away sends nothing.
    await queryClient.invalidateQueries({ queryKey: connectionsQueryKey, exact: true });
    inFlight.current.delete(c.id);
    setRevoking(new Set(inFlight.current));
  }

  let content;
  if (list.data !== undefined) {
    const displayTZ = list.data.display_tz;
    content =
      list.data.connections.length === 0 ? (
        <div className="state">
          <p className="state-title">No live connections</p>
          <p className="state-body">
            Apps connected to the document MCP show here until they expire or are revoked.
          </p>
        </div>
      ) : (
        <div className="scroll-x">
          <table className="tbl">
            <thead>
              <tr>
                <th scope="col">App</th>
                <th scope="col">Person</th>
                <th scope="col">Connected</th>
                <th scope="col">Last used</th>
                <th scope="col">Expires</th>
                <th scope="col">
                  <span className="sr">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {list.data.connections.map((c) => (
                <ConnectionRow
                  key={c.id}
                  connection={c}
                  displayTZ={displayTZ}
                  busy={revoking.has(c.id)}
                  onRevoke={setConfirming}
                  buttonRef={(el) => {
                    if (el === null) {
                      buttons.current.delete(c.id);
                    } else {
                      buttons.current.set(c.id, el);
                    }
                  }}
                />
              ))}
            </tbody>
          </table>
        </div>
      );
  } else if (list.error !== null) {
    content = (
      <div className="state" role="alert">
        <p className="state-title">Could not load the connections</p>
        <p className="state-body">{errorText(list.error)}</p>
        <button className="btn" type="button" onClick={() => void list.refetch()}>
          Retry
        </button>
      </div>
    );
  } else {
    content = (
      <div className="card-b oc-st-skel" aria-busy="true">
        <span className="sr">Loading the connections…</span>
        <span className="skel oc-skel-line" />
        <span className="skel oc-skel-line" />
      </div>
    );
  }

  return (
    <section className="glass" aria-labelledby={titleId}>
      <div className="card-h">
        <h2 className="card-t oc-st-title" id={titleId} ref={titleRef} tabIndex={-1}>
          {admin ? "MCP connections · everyone" : "Your MCP connections"}
        </h2>
        <span className="small muted">
          Apps that connected to the document MCP. Revoking ends their access at once.
        </span>
      </div>
      <div className="small oc-st-status oc-st-problem" role="status">
        {status !== null && <p>{status}</p>}
      </div>
      {problem !== null && (
        <p className="small bad-fg oc-st-problem" role="alert">
          {problem}
        </p>
      )}
      {list.isError && list.data !== undefined && (
        <p className="small bad-fg oc-st-problem">Could not refresh the list; it may be out of date.</p>
      )}
      {content}
      {confirming !== null && (
        <ConfirmDialog
          title={`Revoke ${appLabel(confirming)} for ${confirming.email}?`}
          body={`The app loses access at once. To use it again, ${confirming.email} has to connect and allow it again.`}
          action="Revoke"
          onConfirm={() => void revoke(confirming)}
          onCancel={cancel}
        />
      )}
    </section>
  );
}
