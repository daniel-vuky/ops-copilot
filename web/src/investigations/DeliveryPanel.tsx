import { Fragment, useId } from "react";
import type { DeliveryChannel, InvestigationRunDetail, InvestigationRunState } from "../api/types";
import { formatDateTime } from "../cve/format";
import { deliveryNote, deliveryPill, leftOutText } from "./format";

/** DeliveryPanelProps are the shown run and the zone its times are shown in. */
export type DeliveryPanelProps = { run: InvestigationRunDetail; displayTZ: string };

/**
 * DeliveryPanel is the "Report delivery" panel (ADR 0030 decision 8): for
 * each channel, whether the shown run's report was sent, to whom and when,
 * and who resent it. Addresses and targets are shown as text, each isolated:
 * a bidi override in one cannot reorder what is around it.
 */
export function DeliveryPanel({ run, displayTZ }: DeliveryPanelProps) {
  const titleId = useId();
  const { requested_by: by, requested_at: at, channels } = run.delivery;
  return (
    <section className="glass" aria-labelledby={titleId}>
      <div className="card-h">
        <h2 className="card-t" id={titleId}>
          Report delivery
        </h2>
        {by !== null && (
          <span className="small muted oc-inv-resent">
            Resent by <bdi>{by}</bdi>
            {at !== null && (
              <>
                {" "}
                · <span className="mono">{formatDateTime(at, displayTZ)}</span>
              </>
            )}
          </span>
        )}
      </div>
      <ul className="list oc-inv-list">
        {channels.map((c) => (
          <ChannelRow key={c.channel} channel={c} runState={run.state} displayTZ={displayTZ} />
        ))}
      </ul>
    </section>
  );
}

/** ChannelRowProps are one channel's delivery and the state of its run. */
type ChannelRowProps = {
  channel: DeliveryChannel;
  runState: InvestigationRunState;
  displayTZ: string;
};

/** ChannelRow is one channel: its pill, whom it reaches, who was left out, and why or when. */
function ChannelRow({ channel, runState, displayTZ }: ChannelRowProps) {
  const pill = deliveryPill(channel);
  const note = deliveryNote(channel.state, runState);
  const time = sentAt(channel);
  return (
    <li className="li oc-inv-channel">
      <span className={pill.className}>{pill.text}</span>
      <div className="grow oc-inv-reach">
        <Reach channel={channel} />
        {channel.skipped.length > 0 && (
          <ul className="small muted oc-inv-list">
            {channel.skipped.map((s, i) => (
              <li key={`${i}:${s.email}`}>
                <bdi>{s.email}</bdi>: {leftOutText(s.reason)}
              </li>
            ))}
          </ul>
        )}
      </div>
      {(note !== null || time !== null) && (
        <span className="small muted">
          {note}
          {note !== null && time !== null && " · "}
          {time !== null && <span className="mono">{formatDateTime(time, displayTZ)}</span>}
        </span>
      )}
    </li>
  );
}

/** Reach names the channel and whom it reaches: the recipients of the email, or the Chat space. */
function Reach({ channel }: { channel: DeliveryChannel }) {
  switch (channel.channel) {
    case "email":
      return (
        <span>
          Email to the project&apos;s recipients
          {channel.recipients.map((r, i) => (
            <Fragment key={`${i}:${r}`}>
              {i === 0 ? " · " : ", "}
              <bdi>{r}</bdi>
            </Fragment>
          ))}
        </span>
      );
    case "chat":
      return (
        <span>
          Google Chat
          {channel.target !== null && (
            <>
              {" · "}
              <bdi>{channel.target}</bdi>
            </>
          )}
        </span>
      );
    default:
      return <span>{String(channel.channel)}</span>;
  }
}

/** sentAt is when the channel's send last changed, or null for a state that shows no time. */
function sentAt({ state, at }: DeliveryChannel): string | null {
  switch (state) {
    case "retrying":
    case "sent":
    case "failed":
    case "skipped":
      return at;
    default:
      return null;
  }
}
