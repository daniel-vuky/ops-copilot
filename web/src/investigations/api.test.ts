import type { InfiniteData } from "@tanstack/react-query";
import { describe, expect, it } from "vitest";
import { ApiError } from "../api/client";
import type {
  DeliveryState,
  InvestigationDetailResponse,
  InvestigationRunState,
  InvestigationsResponse,
  InvestigationSummary,
} from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { json, mockFetch, testMe } from "../test/fetch";
import {
  detailPath,
  detailPollMs,
  detailQueryKey,
  detailRootKey,
  investigationsQueryKey,
  listItems,
  listPath,
  listPollMs,
  listQueryKey,
  nextOffset,
  pollMs,
  rerunInvestigation,
  resendReport,
  stepPath,
  stepQueryKey,
  stopRun,
} from "./api";

/** page builds a list answer with n investigations of total, their ids from first on. */
function page(n: number, total: number, first = 1, open = 0): InvestigationsResponse {
  return {
    display_tz: "UTC",
    counts: { all: total, open, failed: 0 },
    total,
    investigations: Array.from({ length: n }, (_, i) => ({ id: first + i }) as InvestigationSummary),
  };
}

/** listData is the cached list with one page and open investigations open. */
function listData(open: number): InfiniteData<InvestigationsResponse> {
  return { pages: [page(1, 1, 1, open)], pageParams: [0] };
}

/** detailData is a cached detail whose latest run is in state. */
function detailData(state: InvestigationRunState | null): InvestigationDetailResponse {
  return { investigation: { id: 42, state } } as InvestigationDetailResponse;
}

/** deliveryData is a cached detail whose latest run is in state and whose shown run's channels are in states. */
function deliveryData(
  state: InvestigationRunState,
  states: DeliveryState[],
): InvestigationDetailResponse {
  return {
    investigation: { id: 42, state },
    run: { number: 1, delivery: { channels: states.map((s) => ({ state: s })) } },
  } as InvestigationDetailResponse;
}

describe("query keys", () => {
  it("sit under one root", () => {
    expect(investigationsQueryKey).toEqual(["investigations"]);
    expect(listQueryKey("open")).toEqual(["investigations", "list", "open"]);
    expect(detailQueryKey(42, null)).toEqual(["investigations", "detail", 42, null]);
    expect(stepQueryKey(901)).toEqual(["investigations", "step", 901]);
  });

  it("puts every run of an investigation under its detail root", () => {
    const root = detailRootKey(42);
    expect(root).toEqual(["investigations", "detail", 42]);
    expect(detailQueryKey(42, 2).slice(0, root.length)).toEqual(root);
  });
});

describe("listPath", () => {
  it.each([
    ["all", 0, "/api/investigations"],
    ["open", 0, "/api/investigations?filter=open"],
    ["all", 100, "/api/investigations?offset=100"],
    ["open", 100, "/api/investigations?filter=open&offset=100"],
  ] as const)("%s at %d", (filter, offset, want) => {
    expect(listPath(filter, offset)).toBe(want);
  });
});

describe("detailPath", () => {
  it("names the run only when one is chosen", () => {
    expect(detailPath(42, null)).toBe("/api/investigations/42");
    expect(detailPath(42, 2)).toBe("/api/investigations/42?run=2");
  });
});

describe("stepPath", () => {
  it("names the investigation, the run and the step", () => {
    expect(stepPath(42, 2, 3)).toBe("/api/investigations/42/runs/2/steps/3");
  });
});

describe("nextOffset", () => {
  it("is the count shown while fewer than total are shown", () => {
    expect(nextOffset([page(100, 205)])).toBe(100);
    expect(nextOffset([page(100, 205), page(100, 205, 101)])).toBe(200);
    expect(nextOffset([page(100, 205), page(100, 205, 101), page(5, 205, 201)])).toBeUndefined();
  });

  it("stops when a page comes back empty", () => {
    expect(nextOffset([])).toBeUndefined();
    expect(nextOffset([page(0, 0)])).toBeUndefined();
    expect(nextOffset([page(100, 205), page(0, 205)])).toBeUndefined();
  });
});

describe("listItems", () => {
  it("keeps an id that two pages hold once, in its first place", () => {
    const pages = [page(3, 5, 1), page(3, 5, 3)];
    expect(listItems(pages).map((s) => s.id)).toEqual([1, 2, 3, 4, 5]);
    expect(listItems(pages)[2]).toBe(pages[0].investigations[2]);
  });
});

describe("listPollMs", () => {
  it("polls every 5 s only while an investigation is open", () => {
    expect(pollMs).toBe(5000);
    expect(listPollMs(undefined, null)).toBe(false);
    expect(listPollMs(listData(1), null)).toBe(5000);
    expect(listPollMs(listData(0), null)).toBe(false);
  });

  it("stops after a 4xx, not after a 5xx or a lost connection", () => {
    expect(listPollMs(listData(1), new ApiError(404, "not_found", "x"))).toBe(false);
    expect(listPollMs(listData(1), new ApiError(500, "internal", "x"))).toBe(5000);
    expect(listPollMs(listData(1), new ApiError(0, "network", "x"))).toBe(5000);
  });
});

describe("detailPollMs", () => {
  it.each([
    ["queued", 5000],
    ["investigating", 5000],
    ["reported", false],
    ["failed", false],
    ["stopped", false],
    ["skipped", false],
    [null, false],
  ] as const)("for a latest run %s is %s", (state, want) => {
    expect(detailPollMs(detailData(state), null)).toBe(want);
  });

  it("stops after a 4xx, not after a 5xx", () => {
    expect(detailPollMs(undefined, null)).toBe(false);
    expect(detailPollMs(detailData("investigating"), new ApiError(404, "not_found", "x"))).toBe(false);
    expect(detailPollMs(detailData("investigating"), new ApiError(500, "internal", "x"))).toBe(5000);
  });

  it.each([
    ["waiting", 5000],
    ["retrying", 5000],
    ["sent", false],
    ["failed", false],
    ["skipped", false],
    ["not_configured", false],
    ["no_recipients", false],
    ["not_sent", false],
  ] as const)("for a final latest run and a channel %s is %s", (state, want) => {
    expect(detailPollMs(deliveryData("reported", [state, "sent"]), null)).toBe(want);
    expect(detailPollMs(deliveryData("reported", ["not_configured", state]), null)).toBe(want);
  });

  it("polls an open latest run whatever the shown run's delivery", () => {
    expect(detailPollMs(deliveryData("investigating", ["sent", "sent"]), null)).toBe(5000);
  });

  it("does not poll when no run is shown", () => {
    const data = { investigation: { id: 42, state: "reported" }, run: null };
    expect(detailPollMs(data as InvestigationDetailResponse, null)).toBe(false);
  });

  it("stops for a pending send after a 4xx, not after a 5xx", () => {
    const data = deliveryData("reported", ["retrying", "sent"]);
    expect(detailPollMs(data, new ApiError(404, "not_found", "x"))).toBe(false);
    expect(detailPollMs(data, new ApiError(500, "internal", "x"))).toBe(5000);
  });
});

describe("calls", () => {
  it("posts stop, rerun and resend with the CSRF token", async () => {
    queryClient.setQueryData(meQueryKey, testMe);
    const accepted = { run: { id: 7, number: 2, state: "stopped" } };
    const calls = mockFetch(() => json(202, accepted));

    await expect(stopRun(42, 2)).resolves.toEqual(accepted);
    await expect(rerunInvestigation(42)).resolves.toEqual(accepted);
    await expect(resendReport(42, 2)).resolves.toEqual(accepted);

    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "POST /api/investigations/42/runs/2/stop",
      "POST /api/investigations/42/runs",
      "POST /api/investigations/42/runs/2/resend",
    ]);
    for (const c of calls) {
      expect(c.headers.get("X-CSRF-Token")).toBe("csrf-test-token");
    }
  });
});
