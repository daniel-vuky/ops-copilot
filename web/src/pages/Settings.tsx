import { useUser } from "../auth/UserContext";
import { ApiKeysPanel } from "../settings/ApiKeysPanel";
import { ConnectionsPanel } from "../settings/ConnectionsPanel";
import { NotificationsPanel } from "../settings/NotificationsPanel";
import { WebhooksPanel } from "../settings/WebhooksPanel";

/**
 * Settings is the Settings screen (design/ui/Settings.dc.html). Everyone gets
 * the MCP connections and API keys panels (UC-09, ADR 0014 decision 11): a
 * member sees their own, an admin everyone's, as the server decides. Admins
 * also get the Webhooks panel (UC-12, ADR 0012 §15); a member's page never
 * asks for it. Everyone gets the Notifications panel (UC-15, ADR 0017
 * decision 19), which holds the recipients of the Unassigned project for
 * admins only. The server configuration panel is left for its ticket.
 */
export function Settings() {
  const { user } = useUser();
  const admin = user.role === "admin";
  return (
    <div className="oc-st">
      <ConnectionsPanel admin={admin} />
      <div className="cols-1-1">
        <ApiKeysPanel admin={admin} />
        {admin && <WebhooksPanel />}
        <NotificationsPanel admin={admin} />
      </div>
    </div>
  );
}
