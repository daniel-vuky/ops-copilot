import { describe, expect, it } from "vitest";
import { formatDateTime } from "./format";

describe("formatDateTime", () => {
  it.each([
    ["2026-11-27T02:31:00Z", "Asia/Ho_Chi_Minh", "27 Nov 2026 09:31"],
    ["2026-11-27T20:05:00Z", "Asia/Ho_Chi_Minh", "28 Nov 2026 03:05"],
    ["2026-12-01T00:00:00Z", "UTC", "01 Dec 2026 00:00"],
    ["2026-12-01T23:59:00Z", "Not/AZone", "01 Dec 2026 23:59"],
    ["not a time", "UTC", "not a time"],
  ])("shows %s in %s as %s", (iso, zone, want) => {
    expect(formatDateTime(iso, zone)).toBe(want);
  });
});
