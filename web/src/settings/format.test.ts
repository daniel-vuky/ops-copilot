import { describe, expect, it } from "vitest";
import { formatDateTime, formatTokens } from "./format";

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

describe("formatTokens", () => {
  it.each([
    [200000, "200k"],
    [1000, "1k"],
    [2000000, "2000k"],
    // Not a multiple of 1,000: the number with a thin space (U+2009) between thousands.
    [150500, "150\u2009500"],
    [1234567, "1\u2009234\u2009567"],
    [999, "999"],
  ])("shows %d tokens as %s", (tokens, want) => {
    expect(formatTokens(tokens)).toBe(want);
  });
});
