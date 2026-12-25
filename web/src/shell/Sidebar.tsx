import { useState } from "react";
import { NavLink, useLocation } from "react-router";
import type {
  CompanyMcpState,
  InvestigatorState,
  SchedulerState,
  StatusResponse,
} from "../api/types";
import { navGroups } from "./nav";

/** SidebarProps holds what the Sidebar shows. */
export type SidebarProps = {
  /** user is the signed-in person shown at the foot. */
  user: { name: string; initials: string; role: string };
  /** onSignOut ends the session; it rejects when sign-out failed. */
  onSignOut: () => Promise<void>;
  /** status is the server's last answer, "unknown" after a failed fetch, null before the first answer. */
  status: StatusResponse | "unknown" | null;
  /** lastRun is when the scheduler last started a job, as shown; null when it never did. */
  lastRun: string | null;
};

/** Health is the dot and the word of a System row. */
type Health = { dot: "dot-ok" | "dot-bad" | "dot-off"; word: string };

/** unknown is the health of a part whose state is not known. */
const unknown: Health = { dot: "dot-off", word: "Unknown" };

// The dot and word of each state (ADR 0031 decision 17).
const investigatorHealth: Record<InvestigatorState, Health> = {
  ready: { dot: "dot-ok", word: "Ready" },
  checking: { dot: "dot-off", word: "Checking" },
  disabled: { dot: "dot-bad", word: "Disabled" },
  off: { dot: "dot-off", word: "Off" },
};
const schedulerHealth: Record<SchedulerState, Health> = {
  running: { dot: "dot-ok", word: "Running" },
  stalled: { dot: "dot-bad", word: "Stalled" },
};
const companyMcpHealth: Record<CompanyMcpState, Health> = {
  reachable: { dot: "dot-ok", word: "Reachable" },
  checking: { dot: "dot-off", word: "Checking" },
  unreachable: { dot: "dot-bad", word: "Unreachable" },
  off: { dot: "dot-off", word: "Not configured" },
};
const secretFilterHealth: Record<StatusResponse["secret_filter"]["state"], Health> = {
  on: { dot: "dot-ok", word: "On" },
};

/** SystemRow is one row of the System panel; health is null before the first answer. */
type SystemRow = { label: string; health: Health | null; detail: string | null };

/** systemRows are the rows of the System panel, in display order. */
function systemRows(status: SidebarProps["status"], lastRun: string | null): SystemRow[] {
  if (status === null || status === "unknown") {
    const health = status === null ? null : unknown;
    return ["Investigator", "Scheduler", "Company MCP", "Secret filter"].map((label) => ({
      label,
      health,
      detail: null,
    }));
  }
  const { investigator, scheduler, company_mcp, secret_filter } = status;
  // A state this build does not know is Unknown, never healthy.
  const investigatorNow = investigatorHealth[investigator.state] ?? unknown;
  const schedulerNow = schedulerHealth[scheduler.state] ?? unknown;
  return [
    {
      label: "Investigator",
      health: investigatorNow,
      detail:
        investigator.state === "off" || investigatorNow === unknown ? null : investigator.mode,
    },
    {
      label: "Scheduler",
      health: schedulerNow,
      detail: schedulerNow === unknown ? null : lastRun,
    },
    {
      label: "Company MCP",
      health: companyMcpHealth[company_mcp.state] ?? unknown,
      detail: null,
    },
    {
      label: "Secret filter",
      health: secretFilterHealth[secret_filter.state] ?? unknown,
      detail: null,
    },
  ];
}

/** Badge is the count beside a nav link and its accessible text. */
type Badge = { count: number; label: string; className: string };

/** navBadge is the badge of the nav item key, or null when it has none or its count is 0. */
function navBadge(key: string, status: SidebarProps["status"]): Badge | null {
  if (status === null || status === "unknown") {
    return null;
  }
  const { investigating, new_urgent_findings: urgent } = status.badges;
  if (key === "investigations" && investigating > 0) {
    return {
      count: investigating,
      label: `${investigating} investigating`,
      className: "nav-badge",
    };
  }
  if (key === "cve" && urgent > 0) {
    return {
      count: urgent,
      label: `${urgent} new high or critical findings`,
      className: "nav-badge nav-badge-urgent",
    };
  }
  return null;
}

/** NavBadge shows badge; the comma parts its text from the link's label in the accessible name. */
function NavBadge({ badge }: { badge: Badge }) {
  return (
    <span className={badge.className}>
      <span aria-hidden="true">{badge.count}</span>
      <span className="sr">{`, ${badge.label}`}</span>
    </span>
  );
}

/** SystemValue is the word of a System row and its second value, if it has one. */
function SystemValue({ row }: { row: SystemRow }) {
  if (row.health === null) {
    return (
      <span className="oc-sys-value">
        <span aria-hidden="true">—</span>
        <span className="sr">loading</span>
      </span>
    );
  }
  return (
    <span className="oc-sys-value">
      {row.health.word}
      {row.detail !== null && (
        <>
          {" · "}
          <span className="mono">{row.detail}</span>
        </>
      )}
    </span>
  );
}

/**
 * Sidebar is the main navigation (design/ui/Sidebar.dc.html): the brand, the
 * Operate and Configure links with their badges, the System panel with the
 * server's live state (ADR 0031 decision 17) and the user block with Sign
 * out. On narrow screens the Menu button shows the list; any navigation
 * closes it.
 */
export function Sidebar({ user, onSignOut, status, lastRun }: SidebarProps) {
  const location = useLocation();
  const [open, setOpen] = useState(false);
  // Every navigation (a nav link, the Topbar search, an in-page link, back or
  // forward) changes location.key. When the key differs from the last one
  // seen, the menu closes during render (React's "adjust state when a value
  // changes" pattern, with no effect), so going back to an earlier history
  // entry never reopens it.
  const [seenKey, setSeenKey] = useState(location.key);
  if (seenKey !== location.key) {
    setSeenKey(location.key);
    setOpen(false);
  }
  const close = () => setOpen(false);

  // While sign-out runs the button is disabled; a failure is shown without
  // its details and the person stays signed in.
  const [signingOut, setSigningOut] = useState(false);
  const [signOutFailed, setSignOutFailed] = useState(false);
  const signOut = async () => {
    setSigningOut(true);
    setSignOutFailed(false);
    try {
      await onSignOut();
    } catch {
      setSignOutFailed(true);
    } finally {
      setSigningOut(false);
    }
  };

  return (
    <nav className="glass-dark oc-nav" aria-label="Main navigation">
      <div className="oc-brand">
        <span className="oc-brand-mark" aria-hidden="true">
          <span className="oc-brand-sq oc-brand-sq-blue"></span>
          <span className="oc-brand-sq oc-brand-sq-green"></span>
        </span>
        <div className="oc-brand-text">
          <span className="oc-brand-name">Ops Copilot</span>
          <span className="oc-brand-sub">Internal tool</span>
        </div>
        <button
          className="btn btn-sm nav-burger oc-burger"
          type="button"
          aria-expanded={open ? "true" : "false"}
          aria-controls="oc-nav-list"
          onClick={() => setOpen(!open)}
        >
          Menu
        </button>
      </div>

      <div className={open ? "nav-list nav-open" : "nav-list"} id="oc-nav-list">
        {navGroups.map((group) => {
          const headId = `oc-nav-h-${group.head.toLowerCase()}`;
          return (
            <div key={group.head} className="oc-nav-group">
              <p className="nav-sec" id={headId}>
                {group.head}
              </p>
              <ul className="nav-ul" aria-labelledby={headId}>
                {group.items.map((item) => {
                  const badge = navBadge(item.key, status);
                  return (
                    <li key={item.key}>
                      <NavLink
                        to={item.to}
                        end={item.to === "/"}
                        className={({ isActive }) => (isActive ? "nav-a nav-on" : "nav-a")}
                        onClick={close}
                      >
                        <svg
                          width="18"
                          height="18"
                          viewBox="0 0 24 24"
                          fill="none"
                          stroke="currentColor"
                          strokeWidth="2"
                          strokeLinecap="round"
                          strokeLinejoin="round"
                          aria-hidden="true"
                        >
                          <path d={item.icon}></path>
                        </svg>
                        <span>{item.label}</span>
                        {badge !== null && <NavBadge badge={badge} />}
                      </NavLink>
                    </li>
                  );
                })}
              </ul>
            </div>
          );
        })}

        <section className="oc-sys" aria-labelledby="oc-sys-h">
          <p className="nav-sec oc-sys-h" id="oc-sys-h">
            System
          </p>
          {systemRows(status, lastRun).map((row) => (
            <div key={row.label} className="oc-sys-row">
              <span className={`dot ${row.health?.dot ?? "dot-off"}`} aria-hidden="true"></span>
              <span className="oc-sys-label">{row.label}</span>
              <SystemValue row={row} />
            </div>
          ))}
        </section>

        <div className="oc-user">
          <span className="avatar" aria-hidden="true">
            {user.initials}
          </span>
          <span className="oc-user-text">
            <span className="oc-user-name">{user.name}</span>
            <span className="oc-user-role">{user.role}</span>
          </span>
          <button
            className="linkbtn oc-signout"
            type="button"
            disabled={signingOut}
            onClick={() => void signOut()}
          >
            Sign out
          </button>
        </div>
        {signOutFailed && (
          <p className="oc-signout-error" role="alert">
            Sign-out failed. Try again.
          </p>
        )}
      </div>
    </nav>
  );
}
