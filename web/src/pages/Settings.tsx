import { useUser } from "../auth/UserContext";
import { UnassignedRecipients } from "../settings/UnassignedRecipients";
import { WebhooksPanel } from "../settings/WebhooksPanel";

/**
 * Settings is the Settings screen (UC-12, ADR 0012 §15). Admins get the
 * Webhooks panel and the recipients of the Unassigned project; a member gets
 * neither, and the page asks the server for nothing. The MCP connections, API
 * keys, notification channels and server configuration panels are left for
 * their tickets.
 */
export function Settings() {
  const { user } = useUser();
  if (user.role !== "admin") {
    return (
      <section className="glass" aria-label="Settings">
        <div className="state">
          <p className="state-title">Nothing to change here yet</p>
          <p className="state-body">
            Webhook URLs and the recipients of the Unassigned project are set by admins.
          </p>
        </div>
      </section>
    );
  }
  return (
    <div className="cols-1-1">
      <WebhooksPanel />
      <UnassignedRecipients />
    </div>
  );
}
