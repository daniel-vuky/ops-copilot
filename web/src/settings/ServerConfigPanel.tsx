import { useId } from "react";
import { errorText } from "../api/client";
import type { ServerConfigResponse } from "../api/types";
import { useServerConfig } from "./api";
import { formatDateTime, formatTokens } from "./format";

/** peopleWord is the Allowed people row's word: "email" for one, else "emails". */
function peopleWord(count: number): string {
  return count === 1 ? "email" : "emails";
}

/** listText is a list joined with ", ", or "None" when it is empty. */
function listText(list: string[]): string {
  return list.length === 0 ? "None" : list.join(", ");
}

/**
 * investigatorText is the Investigator row (ADR 0029 decision 13, ADR 0033
 * decision 12): the pinned Claude CLI in cli mode, the Anthropic Go SDK in api
 * mode, Off when there is no investigator.
 */
function investigatorText(row: ServerConfigResponse["investigator"]): string {
  switch (row.mode) {
    case "cli":
      return `cli · claude -p, Claude Code ${row.cli_version}`;
    case "api":
      return "api · Anthropic Go SDK";
    case "off":
      return "Off";
  }
}

/**
 * zeroWireText is the Zero Wire row (ADR 0020 decision 21, ADR 0018 decision
 * 3): on with the last successful fetch in DISPLAY_TZ, on and not fetched
 * yet, or off.
 */
function zeroWireText(config: ServerConfigResponse): string {
  const zw = config.zero_wire;
  if (!zw.enabled) {
    return "Off";
  }
  if (zw.last_fetched_at === null) {
    return "On · not fetched yet";
  }
  return `On · last fetched ${formatDateTime(zw.last_fetched_at, config.display_tz)}`;
}

/**
 * CompanyMcpValue is the Company MCP row (ADR 0023 decision 10): whether the
 * token is set and, when it is, how many read tools are allowed.
 */
function CompanyMcpValue({ row }: { row: ServerConfigResponse["company_mcp"] }) {
  if (!row.token_set) {
    return <>Token not set</>;
  }
  return (
    <>
      Token set · <span className="mono">{row.allowed_tools}</span> read {row.allowed_tools === 1 ? "tool" : "tools"}{" "}
      allowed
    </>
  );
}

/**
 * BudgetValue is the Budget per run row (ADR 0024 decision 15), for example
 * "200k tokens · 30 turns · 10 min".
 */
function BudgetValue({ row }: { row: ServerConfigResponse["budget"] }) {
  return (
    <>
      <span className="mono">{formatTokens(row.tokens)}</span> tokens · <span className="mono">{row.turns}</span> turns
      · <span className="mono">{row.minutes}</span> min
    </>
  );
}

/**
 * ConcurrencyValue is the Concurrency row (ADR 0024 decision 15), for
 * example "2 running, 20 waiting at most".
 */
function ConcurrencyValue({ row }: { row: ServerConfigResponse["concurrency"] }) {
  return (
    <>
      <span className="mono">{row.running}</span> running, <span className="mono">{row.waiting}</span> waiting at most
    </>
  );
}

/**
 * Rows are the rows of the panel, in the order of the design (ADR 0019
 * decision 1), then the Zero Wire row last (ADR 0020 decision 21).
 */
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
      <dt>Investigator</dt>
      <dd className="mono">{investigatorText(config.investigator)}</dd>
      <dt>Model</dt>
      <dd className="mono">{config.model}</dd>
      <dt>Budget per run</dt>
      <dd>
        <BudgetValue row={config.budget} />
      </dd>
      <dt>Concurrency</dt>
      <dd>
        <ConcurrencyValue row={config.concurrency} />
      </dd>
      <dt>Company MCP</dt>
      <dd>
        <CompanyMcpValue row={config.company_mcp} />
      </dd>
      <dt>Zero Wire</dt>
      <dd>{zeroWireText(config)}</dd>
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
