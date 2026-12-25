import { useEffect, useRef, useState } from "react";
import { errorText } from "../api/client";
import { Activity } from "./Activity";
import { useDashboard } from "./api";
import { CurrentRuns } from "./CurrentRuns";
import { Figures } from "./Figures";
import { InputsOutputs } from "./InputsOutputs";

/**
 * DashboardPage is the Main dashboard (UC-25, ADR 0031 decisions 4 to 11, 14,
 * 15 and 18). A failed fetch keeps the last figures under an error with
 * Retry; before the first answer only the error shows. Refreshed figures are
 * not announced. A successful Retry moves the focus to the first card's
 * title, since the button is gone.
 */
export function DashboardPage() {
  const { data, error, isSuccess, refetch } = useDashboard();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const retried = useRef(false);
  // A server that never answered goes back to pending, with no error, each
  // time it is asked again; its last error stays on screen meanwhile. It is
  // this page's own: opened again, the page loads afresh.
  const [lastError, setLastError] = useState<Error | null>(null);
  if (error !== null && error !== lastError) {
    setLastError(error);
  }

  useEffect(() => {
    if (isSuccess && retried.current) {
      retried.current = false;
      if (document.activeElement === null || document.activeElement === document.body) {
        headingRef.current?.focus();
      }
    }
  }, [isSuccess]);

  const retry = () => {
    retried.current = true;
    void refetch();
  };

  if (data === undefined) {
    const failed = lastError !== null;
    return (
      <section className="glass" aria-busy={failed ? undefined : true}>
        {failed ? (
          <div className="state" role="alert">
            <p className="state-title">Could not load the dashboard</p>
            <p className="state-body">{errorText(lastError)}</p>
            <button className="btn" type="button" onClick={retry}>
              Retry
            </button>
          </div>
        ) : (
          <p className="small muted oc-dash-msg">Loading the dashboard…</p>
        )}
      </section>
    );
  }
  return (
    <>
      {error !== null && (
        <div className="banner" role="alert">
          <span className="grow">
            <strong>Could not refresh the dashboard.</strong> {errorText(error)}
          </span>
          <button className="btn btn-sm" type="button" onClick={retry}>
            Retry
          </button>
        </div>
      )}
      <Figures data={data} />
      <div className="cols-2-1">
        <Activity data={data} headingRef={headingRef} />
        <div className="stack">
          <CurrentRuns data={data} />
          <InputsOutputs data={data} />
        </div>
      </div>
    </>
  );
}
