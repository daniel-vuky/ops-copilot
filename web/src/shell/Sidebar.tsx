import { useState } from "react";
import { NavLink, useLocation } from "react-router";
import { navGroups } from "./nav";

/** The System panel rows. No health API exists yet, so none shows a state. */
const systemRows = ["Investigator", "Scheduler", "Company MCP", "Secret filter"];

/** SidebarProps holds the signed-in person shown at the foot of the Sidebar. */
export type SidebarProps = {
  user: { name: string; initials: string; role: string };
  /** onSignOut ends the session; it rejects when sign-out failed. */
  onSignOut: () => Promise<void>;
};

/**
 * Sidebar is the main navigation (design/ui/Sidebar.dc.html): the brand, the
 * Operate and Configure links, the System panel and the user block with Sign
 * out. On narrow screens the Menu button shows the list; any navigation
 * closes it.
 */
export function Sidebar({ user, onSignOut }: SidebarProps) {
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
                {group.items.map((item) => (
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
                    </NavLink>
                  </li>
                ))}
              </ul>
            </div>
          );
        })}

        <section className="oc-sys" aria-labelledby="oc-sys-h">
          <p className="nav-sec oc-sys-h" id="oc-sys-h">
            System
          </p>
          {systemRows.map((label) => (
            <div key={label} className="oc-sys-row">
              <span className="dot dot-off" aria-hidden="true"></span>
              <span className="oc-sys-label">{label}</span>
              <span className="oc-sys-value">
                <span aria-hidden="true">—</span>
                <span className="sr">not connected yet</span>
              </span>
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
