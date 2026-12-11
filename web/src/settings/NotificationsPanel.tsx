import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useId, useState } from "react";
import { errorText } from "../api/client";
import type { ChannelStatus, NotifyChannel } from "../api/types";
import { channelsQueryKey, sendTestNotification, useChannels } from "./api";
import { formatDateTime } from "./format";
import { UnassignedRecipients } from "./UnassignedRecipients";

/** channelLabel names a channel as the design does. */
function channelLabel(channel: NotifyChannel): string {
  switch (channel) {
    case "email":
      return "Email (SMTP)";
    case "chat":
      return "Google Chat";
    default:
      return String(channel);
  }
}

/** Pill is a channel state's pill: its class and its text. */
type Pill = { className: string; text: string };

/** pillOf is the pill of a channel's state (ADR 0017 decision 19). */
function pillOf(c: ChannelStatus): Pill {
  switch (c.state) {
    case "working":
      return { className: "pill p-success", text: "Working" };
    case "retrying":
      return { className: "pill p-warning", text: `Retrying · ${c.failed_attempts} failed` };
    case "failed":
      return { className: "pill p-danger", text: "Failed" };
    case "none":
      return { className: "pill p-neutral", text: "No sends yet" };
    case "not_configured":
      return { className: "pill p-neutral", text: "Not configured" };
    default:
      return { className: "pill p-neutral", text: String(c.state) };
  }
}

/** ChannelRowProps feed one channel's row. */
type ChannelRowProps = { channel: ChannelStatus; displayTZ: string; admin: boolean };

/**
 * ChannelRow is one channel: its name, target, last send time and pill, and
 * for an admin on a configured channel "Send test". The button is disabled
 * while its own request is in flight; a success says "Test queued.", a
 * refusal shows the server's message. Either way the channels are fetched
 * again, so the pill follows the test send.
 */
function ChannelRow({ channel, displayTZ, admin }: ChannelRowProps) {
  const queryClient = useQueryClient();
  const [status, setStatus] = useState<string | null>(null);
  const [problem, setProblem] = useState<string | null>(null);
  const mutation = useMutation({
    mutationFn: () => sendTestNotification(channel.channel),
    onSuccess: () => {
      setStatus("Test queued.");
    },
    onError: (err) => {
      setProblem(errorText(err));
    },
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: channelsQueryKey, exact: true });
    },
  });
  const label = channelLabel(channel.channel);
  const pill = pillOf(channel);
  const canTest = admin && channel.configured;

  function sendTest() {
    setStatus(null);
    setProblem(null);
    mutation.mutate();
  }

  return (
    <li className="oc-st-channel">
      <div className="between">
        <div className="oc-st-channel-text">
          <span className="strong">{label}</span>
          {channel.target !== null && (
            <span className="mono small muted oc-st-hint">
              <span>{channel.target}</span>
              {channel.last_at !== null && (
                <>
                  {" · last "}
                  <span>{formatDateTime(channel.last_at, displayTZ)}</span>
                </>
              )}
            </span>
          )}
        </div>
        <div className="row">
          <span className={pill.className}>{pill.text}</span>
          {canTest && (
            <button
              className="btn btn-sm"
              type="button"
              disabled={mutation.isPending}
              aria-label={`Send test to ${label}`}
              onClick={sendTest}
            >
              Send test
            </button>
          )}
        </div>
      </div>
      {canTest && (
        <div className="small oc-st-status" role="status">
          {status !== null && <p>{status}</p>}
        </div>
      )}
      {problem !== null && (
        <p className="small bad-fg oc-st-msg" role="alert">
          {problem}
        </p>
      )}
    </li>
  );
}

/** NotificationsPanelProps say whether the signed-in person is an admin. */
type NotificationsPanelProps = { admin: boolean };

/**
 * NotificationsPanel is the Notifications panel of Settings (UC-15, ADR 0017
 * decision 19). Every member sees each channel with its target and state;
 * admins also get "Send test" on configured channels and the recipients of
 * the Unassigned project (ADR 0012 §15). While a send is pending the
 * channels are fetched again every 5 s. Every value is rendered as text.
 */
export function NotificationsPanel({ admin }: NotificationsPanelProps) {
  const titleId = useId();
  const channels = useChannels();

  let content;
  if (channels.data !== undefined) {
    const displayTZ = channels.data.display_tz;
    content = (
      <ul className="oc-st-channels">
        {channels.data.channels.map((c) => (
          <ChannelRow key={c.channel} channel={c} displayTZ={displayTZ} admin={admin} />
        ))}
      </ul>
    );
  } else if (channels.error !== null) {
    content = (
      <div className="state" role="alert">
        <p className="state-title">Could not load the channels</p>
        <p className="state-body">{errorText(channels.error)}</p>
        <button className="btn" type="button" onClick={() => void channels.refetch()}>
          Retry
        </button>
      </div>
    );
  } else {
    content = (
      <div className="oc-st-skel" aria-busy="true">
        <span className="sr">Loading the channels…</span>
        <span className="skel oc-skel-line" />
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
      </div>
      <div className="card-b oc-st-notify">
        {content}
        {admin && <UnassignedRecipients titleId={titleId} />}
      </div>
    </section>
  );
}
