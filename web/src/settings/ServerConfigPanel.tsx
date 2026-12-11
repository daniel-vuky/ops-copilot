import { useId } from "react";
import { errorText } from "../api/client";
import type { ServerConfigResponse } from "../api/types";
import { useServerConfig } from "./api";

/** peopleWord is the Allowed people row's word: "email" for one, else "emails". */
function peopleWord(count: number): string {
  return count === 1 ? "email" : "emails";
}

/** listText is a list joined with ", ", or "None" when it is empty. */
function listText(list: string[]): string {
  return list.length === 0 ? "None" : list.join(", ");
}

/** Rows are the rows of the panel, in the order of the design (ADR 0019 decision 1). */
function Rows({ config }: { config: ServerConfigResponse }) {
  return (
    <dl className="kv">
      <dt>Allowed people</dt>
      <dd>
        <span className="mono">{config.allowed_people}</span> {peopleWord(config.allowed_people)}
      </dd>
      <dt>Allowed domains</dt>
      <dd>{listText(config.allowed_domains)}</dd>
      <dt>Admins</dt>
      <dd>{listText(config.admins)}</dd>
    </dl>
  );
}

/**
 * ServerConfigPanel is the read-only "Server configuration" panel of Settings
 * (UC-17, ADR 0019 decision 5), shown to members and admins alike. The values
 * are set in env and change only with a restart, so the panel has no control
 * but Retry. Every value is rendered as text.
 */
export function ServerConfigPanel() {
  const titleId = useId();
  const config = useServerConfig();

  let content;
  if (config.data !== undefined) {
    content = <Rows config={config.data} />;
  } else if (config.error !== null) {
    content = (
      <div className="state" role="alert">
        <p className="state-title">Could not load the server configuration</p>
        <p className="state-body">{errorText(config.error)}</p>
        <button className="btn" type="button" onClick={() => void config.refetch()}>
          Retry
        </button>
      </div>
    );
  } else {
    content = (
      <div className="oc-st-skel" aria-busy="true">
        <span className="sr">Loading the server configuration…</span>
        <span className="skel oc-skel-line" />
        <span className="skel oc-skel-line" />
        <span className="skel oc-skel-line" />
      </div>
    );
  }

  return (
    <section className="glass" aria-labelledby={titleId}>
      <div className="card-h">
        <h2 className="card-t" id={titleId}>
          Server configuration
        </h2>
        <span className="tag">Set in env · restart to change</span>
      </div>
      <div className="card-b">{content}</div>
    </section>
  );
}
