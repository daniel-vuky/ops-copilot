// The Settings screen's webhook calls (ADR 0012 §8) and their query. The
// one-time URL of a create or rotate never enters the query or mutation
// cache: it lives only in the panel's state while the dialog shows it
// (ADR 0012 §15).
import { useQuery } from "@tanstack/react-query";
import { apiFetch, retryUnlessRefused } from "../api/client";
import type { WebhookSource, WebhookURLResponse, WebhooksResponse } from "../api/types";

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
