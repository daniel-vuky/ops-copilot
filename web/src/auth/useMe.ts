import { useQuery } from "@tanstack/react-query";
import { apiFetch } from "../api/client";
import type { Me } from "../api/types";
import { meQueryKey } from "../app/queryClient";

/**
 * useMe loads the signed-in person from GET /api/me. It never retries: a 401
 * is an answer, not a fault, and the gate offers Retry for anything else.
 */
export function useMe() {
  return useQuery({
    queryKey: meQueryKey,
    queryFn: () => apiFetch<Me>("/api/me"),
    retry: false,
  });
}
