import { describe, expect, it } from "vitest";
import type { CveFinding, CveFindingsResponse } from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { json, mockFetch, testMe } from "../test/fetch";
import {
  cveQueryKey,
  findingsPath,
  findingsPollInterval,
  getFinding,
  ignoreFinding,
  nextOffset,
  reopenFinding,
  scanNow,
  scanPollMs,
} from "./api";

/** page builds a findings answer with n findings of total. */
function page(n: number, total: number, active = false): CveFindingsResponse {
  return {
    display_tz: "UTC",
    scan: { last_at: null, failed_at: null, next_at: null, active },
    counts: { open: total, new: 0, ignored: 0 },
    zero_wire: { enabled: false, fetched_at: null, match_count: 0 },
    findings: Array.from({ length: n }, (_, i) => ({ id: i + 1 }) as CveFinding),
    total,
  };
}

describe("cveQueryKey", () => {
  it("is the root every CVE query sits under", () => {
    expect(cveQueryKey).toEqual(["cve"]);
  });
});

describe("findingsPath", () => {
  it.each([
    [{ state: "open", project: null, zeroWire: false }, 0, "/api/cve/findings"],
    [{ state: "new", project: null, zeroWire: false }, 0, "/api/cve/findings?state=new"],
    [{ state: "open", project: 3, zeroWire: false }, 0, "/api/cve/findings?project=3"],
    [{ state: "open", project: null, zeroWire: true }, 0, "/api/cve/findings?zero_wire=1"],
    [{ state: "open", project: null, zeroWire: false }, 200, "/api/cve/findings?offset=200"],
    [
      { state: "ignored", project: 12, zeroWire: true },
      400,
      "/api/cve/findings?state=ignored&project=12&zero_wire=1&offset=400",
    ],
  ] as const)("%j at %d", (filter, offset, want) => {
    expect(findingsPath(filter, offset)).toBe(want);
  });
});

describe("nextOffset", () => {
  it("is the count shown while fewer than total are shown", () => {
    expect(nextOffset([page(200, 450)])).toBe(200);
    expect(nextOffset([page(200, 450), page(200, 450)])).toBe(400);
    expect(nextOffset([page(200, 450), page(200, 450), page(50, 450)])).toBeUndefined();
    expect(nextOffset([page(0, 0)])).toBeUndefined();
  });

  it("stops when a page comes back empty", () => {
    expect(nextOffset([page(200, 450), page(0, 450)])).toBeUndefined();
  });
});

describe("findingsPollInterval", () => {
  it("polls every 5 s only while a scan is active", () => {
    expect(scanPollMs).toBe(5000);
    expect(findingsPollInterval(undefined)).toBe(false);
    expect(findingsPollInterval({ pages: [page(0, 0)] })).toBe(false);
    expect(findingsPollInterval({ pages: [page(0, 0, true)] })).toBe(5000);
  });
});

describe("calls", () => {
  it("reads a finding and posts ignore, reopen and scan with the CSRF token", async () => {
    queryClient.setQueryData(meQueryKey, testMe);
    const bodies: unknown[] = [];
    const calls = mockFetch((url, init) => {
      bodies.push(init.body);
      return url === "/api/cve/scan" ? json(202, {}) : json(200, { display_tz: "UTC" });
    });

    await getFinding(7);
    await ignoreFinding(7, "  not reachable  ");
    await reopenFinding(7);
    await scanNow();

    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "GET /api/cve/findings/7",
      "POST /api/cve/findings/7/ignore",
      "POST /api/cve/findings/7/reopen",
      "POST /api/cve/scan",
    ]);
    expect(bodies).toEqual([undefined, JSON.stringify({ reason: "  not reachable  " }), undefined, undefined]);
    for (const c of calls.slice(1)) {
      expect(c.headers.get("X-CSRF-Token")).toBe("csrf-test-token");
    }
  });
});
