import { useId } from "react";
import type { DashboardResponse } from "../api/types";
import { sourceName, type Pill } from "../investigations/format";
import { channelLabel } from "../settings/format";
import { shortTime } from "../shell/time";
import { channelPill, osvScan, webhookPill } from "./format";

/**
 * InputsOutputs is "Inputs and outputs": what reaches the server and what it
 * sends, each with its state and last time (ADR 0031 decisions 10, 11 and
 * 18). No row names a path or a target.
 */
export function InputsOutputs({ data }: { data: DashboardResponse }) {
  const titleId = useId();
  const scan = osvScan(data.cves.scan);
  const time = (at: string | null) =>
    at === null ? null : shortTime(at, data.now, data.display_tz);
  return (
    <section className="glass" aria-labelledby={titleId}>
      <div className="card-h">
        <h2 className="card-t" id={titleId}>
          Inputs and outputs
        </h2>
      </div>
      <ul className="list oc-dash-list">
        {data.webhooks.map((w) => (
          <Row
            key={w.source}
            name={`${sourceName(w.source)} webhook`}
            pill={webhookPill(w)}
            time={time(w.last_accepted_at)}
          />
        ))}
        <Row name="OSV daily scan" pill={scan.pill} time={time(scan.at)} />
        {data.channels.map((c) => (
          <Row
            key={c.channel}
            name={channelLabel(c.channel)}
            note={c.state === "retrying" ? failedAttempts(c.failed_attempts) : undefined}
            pill={channelPill(c.state)}
            time={time(c.last_at)}
          />
        ))}
      </ul>
    </section>
  );
}

/** failedAttempts counts the attempts of a send that is retried. */
function failedAttempts(n: number): string {
  return n === 1 ? "1 failed attempt" : `${n} failed attempts`;
}

/** RowProps feed one input or output. */
type RowProps = { name: string; note?: string; pill: Pill; time: string | null };

/** Row is one input or output. */
function Row({ name, note, pill, time }: RowProps) {
  return (
    <li className="li">
      <span className="grow">
        {name}
        {note !== undefined && <div className="small muted">{note}</div>}
      </span>
      <span className={pill.className}>{pill.text}</span>
      {time !== null && <span className="mono small muted">{time}</span>}
    </li>
  );
}
