import { useMemo } from "react";
import type { InvestigationDetailResponse, InvestigationRunDetail } from "../api/types";
import { DiffView } from "./diff";
import { budgetParts, failureSentence, findingLabel } from "./format";
import { documentMap, ReportText } from "./render";
import { ToolCalls } from "./ToolCalls";

/**
 * RunReport is the body of the shown run (ADR 0027 decisions 6, 8, 14 and
 * 15): why it failed, if it did, then what Claude found, the fix it suggests,
 * its tool calls and what it spent. A part the run does not have shows
 * nothing, not even its heading.
 */
export function RunReport({ detail, id }: { detail: InvestigationDetailResponse; id: number }) {
  const documents = useMemo(() => documentMap(detail.documents), [detail.documents]);
  const { run } = detail;
  if (run === null) {
    return null;
  }
  const { summary, finding, fix, fix_kind: fixKind } = run.report;
  const failure = failureSentence(run);
  return (
    <>
      <div className="card-b oc-inv-body">
        {failure !== null && (
          <div className="banner" role="status">
            <strong>{failure}</strong>
            {finding !== null && <span className="small">The partial finding below is kept.</span>}
          </div>
        )}
        {summary !== null && (
          <div>
            <h3 className="sec-h">Summary</h3>
            <ReportText text={summary} documents={documents} />
          </div>
        )}
        {finding !== null && (
          <div className="glass-sunk oc-inv-finding">
            <h3 className="overline">{findingLabel(run.state)}</h3>
            <ReportText text={finding} documents={documents} />
          </div>
        )}
        {fix !== null && (
          <div>
            <div className="between oc-inv-fix-h">
              <h3 className="sec-h">Suggested fix</h3>
              <span className="small muted">A suggestion only. Nothing has been changed.</span>
            </div>
            {fixKind === "diff" ? (
              <DiffView text={fix} />
            ) : (
              <ReportText text={fix} documents={documents} />
            )}
          </div>
        )}
        <ToolCalls id={id} run={run} displayTZ={detail.display_tz} />
      </div>
      <BudgetRow spend={run.spend} budget={detail.budget} />
    </>
  );
}

/** BudgetRowProps are what the run spent and today's limits. */
type BudgetRowProps = {
  spend: InvestigationRunDetail["spend"];
  budget: InvestigationDetailResponse["budget"];
};

/** BudgetRow shows the spend against the limits; the tooltip holds the exact token count. */
function BudgetRow({ spend, budget }: BudgetRowProps) {
  const parts = budgetParts(spend, budget);
  return (
    <div className="card-f">
      <span className="small muted grow">Budget used</span>
      <span className="small">
        Tokens{" "}
        <span className="mono" title={parts.tokensTitle}>
          {parts.tokens}
        </span>
      </span>
      <span className="small">
        Turns <span className="mono">{parts.turns}</span>
      </span>
      <span className="small">
        Time <span className="mono">{parts.time}</span>
      </span>
    </div>
  );
}
