// The Settings screen's calls and their queries: webhooks (ADR 0012 §8),
// MCP connections (ADR 0014 decision 9) and API keys (ADR 0014 decision 8).
// The one-time URL of a webhook create or rotate, and the one-time key of
// a key create, never enter the query or mutation cache: each lives only in
// its panel's state while the dialog shows it (ADR 0012 §15, ADR 0014
// decision 11).
import { useQuery } from "@tanstack/react-query";
import { apiFetch, retryUnlessRefused } from "../api/client";
import type {
  ApiKeysResponse,
  ConnectionsResponse,
  CreateKeyBody,
  CreatedApiKey,
  WebhookSource,
  WebhookURLResponse,
  WebhooksResponse,
} from "../api/types";

/** webhooksQueryKey is the cache key of GET /api/webhooks. */
export const webhooksQueryKey = ["webhooks"] as const;

/** fetchWebhooks loads each source's state, masked path and last accepted time (admins only). */
export function fetchWebhooks(signal?: AbortSignal): Promise<WebhooksResponse> {
  return apiFetch<WebhooksResponse>("/api/webhooks", { signal });
}

/**
 * rotateWebhook creates (last4 "") or rotates source's token and returns the
 * new URL, once. last4 is the one the admin saw, so a second click after
 * someone else's rotation answers 409 duplicate instead of killing the URL
 * just shown (ADR 0012 §8).
 */
export function rotateWebhook(source: WebhookSource, last4: string): Promise<WebhookURLResponse> {
  return apiFetch<WebhookURLResponse>(`/api/webhooks/${source}`, {
    method: "POST",
    body: JSON.stringify({ last4 }),
  });
}

/** useWebhooks loads the webhooks; enabled is false for a member, who must not ask. */
export function useWebhooks(enabled: boolean) {
  return useQuery({
    queryKey: webhooksQueryKey,
    queryFn: ({ signal }) => fetchWebhooks(signal),
    enabled,
    retry: retryUnlessRefused,
  });
}

/**
 * shownLast4 is the last4 to send for a source: the last 4 characters of the
 * masked path the admin sees, or "" when no token is set.
 */
export function shownLast4(pathHint: string | null): string {
  return pathHint === null ? "" : pathHint.slice(-4);
}

/** sourceLabel names a source as the design does. */
export function sourceLabel(source: WebhookSource): string {
  switch (source) {
    case "newrelic":
      return "New Relic";
    case "azure":
      return "Azure Monitor";
    default:
      return String(source);
  }
}

/** sourcePlace is where an admin pastes a source's URL. */
export function sourcePlace(source: WebhookSource): string {
  switch (source) {
    case "newrelic":
      return "the New Relic webhook destination";
    case "azure":
      return "the Azure Monitor action group";
    default:
      return "the source";
  }
}

/** connectionsQueryKey is the cache key of GET /api/connections. */
export const connectionsQueryKey = ["connections"] as const;

/** keysQueryKey is the cache key of GET /api/keys. */
export const keysQueryKey = ["api-keys"] as const;

/**
 * listConnections loads the live MCP connections the caller may see: their
 * own, or everyone's for an admin (ADR 0014 decision 9).
 */
export function listConnections(signal?: AbortSignal): Promise<ConnectionsResponse> {
  return apiFetch<ConnectionsResponse>("/api/connections", { signal });
}

/**
 * revokeConnection ends connection id's access at once (ADR 0011 §3). It is
 * idempotent; another person's connection is 404 for a member.
 */
export function revokeConnection(id: number): Promise<void> {
  return apiFetch<void>(`/api/connections/${id}/revoke`, { method: "POST" });
}

/** listKeys loads the live API keys the caller may see: their own, or everyone's for an admin. */
export function listKeys(signal?: AbortSignal): Promise<ApiKeysResponse> {
  return apiFetch<ApiKeysResponse>("/api/keys", { signal });
}

/**
 * createKey creates a key for the caller and returns it, once (ADR 0014
 * decision 8). It is called with a plain await and its answer kept in
 * component state, never through useMutation or the query cache.
 */
export function createKey(name: string, days: number): Promise<CreatedApiKey> {
  const body: CreateKeyBody = { name, expires_in_days: days };
  return apiFetch<CreatedApiKey>("/api/keys", { method: "POST", body: JSON.stringify(body) });
}

/** revokeKey ends key id's access at once. It is idempotent; another person's key is 404 for a member. */
export function revokeKey(id: number): Promise<void> {
  return apiFetch<void>(`/api/keys/${id}/revoke`, { method: "POST" });
}

/** useConnections loads the MCP connections; any signed-in person may ask. */
export function useConnections() {
  return useQuery({
    queryKey: connectionsQueryKey,
    queryFn: ({ signal }) => listConnections(signal),
    retry: retryUnlessRefused,
  });
}

/** useKeys loads the API keys; any signed-in person may ask. */
export function useKeys() {
  return useQuery({
    queryKey: keysQueryKey,
    queryFn: ({ signal }) => listKeys(signal),
    retry: retryUnlessRefused,
  });
}
