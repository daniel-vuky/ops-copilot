import { useId } from "react";
import { Link } from "react-router";
import type { DashboardResponse, DashboardRun } from "../api/types";
import { budgetParts, displayTitle, investigationsPath, statePill } from "../investigations/format";
import { shortTime } from "../shell/time";
import { budgetPercent } from "./format";

/**
 * CurrentRuns is "Investigating now": each run being investigated with its
 * turns, tokens and time against today's budget (ADR 0031 decisions 6 and
 * 18), or one line when there is none.
 */
export function CurrentRuns({ data }: { data: DashboardResponse }) {
  const titleId = useId();
  const { current } = data.runs;
  const pill = statePill("investigating");
  return (
    <section className="glass glass-tint-blue" aria-labelledby={titleId}>
      <div className="card-h">
        <h2 className="card-t" id={titleId}>
          Investigating now
        </h2>
        {current.length > 0 && <span className={pill.className}>{pill.text}</span>}
      </div>
      {current.length === 0 ? (
        <p className="small muted oc-dash-msg">Nothing is being investigated.</p>
      ) : (
        current.map((run) => (
          <CurrentRun key={`${run.investigation_id}-${run.number}`} run={run} data={data} />
        ))
      )}
    </section>
  );
}

/** CurrentRun is one run: a link to its investigation and what it spent so far. */
function CurrentRun({ run, data }: { run: DashboardRun; data: DashboardResponse }) {
  const { budget } = data;
  const spent = budgetParts(run, budget);
  return (
    <div className="card-b oc-dash-run">
      <div>
        <Link className="link" to={investigationsPath(run.investigation_id, "all", null)}>
          <span className="mono">#{run.investigation_id}</span> · <bdi>{displayTitle(run)}</bdi>
        </Link>
        <div className="small muted">
          {run.started_at === null ? (
            "Turn "
          ) : (
            <>
              Started{" "}
              <span className="mono">{shortTime(run.started_at, data.now, data.display_tz)}</span> ·
              turn{" "}
            </>
          )}
          <span className="mono">{run.turns}</span> of <span className="mono">{budget.turns}</span>
        </div>
      </div>
      <div className="field">
        <span className="between small">
          <span>Tokens</span>
          <span className="mono" title={spent.tokensTitle}>
            {spent.tokens}
          </span>
        </span>
        <Bar name="token" percent={budgetPercent(run.tokens, budget.tokens)} />
      </div>
      <div className="field">
        <span className="between small">
          <span>Time</span>
          <span className="mono">{spent.time}</span>
        </span>
        <Bar name="time" percent={budgetPercent(run.running_ms, budget.minutes * 60_000)} />
      </div>
    </div>
  );
}

/** Bar is a budget's meter. Its width is an SVG attribute: the CSP allows no style attribute. */
function Bar({ name, percent }: { name: "token" | "time"; percent: number }) {
  return (
    <svg className="bar oc-dash-bar" role="img" aria-label={`${percent}% of the ${name} budget used`}>
      <rect width={`${percent}%`} height="100%" rx="3" />
    </svg>
  );
}
