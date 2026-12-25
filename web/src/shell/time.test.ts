import { describe, expect, it } from "vitest";
import { lastRunText, shortTime, timeZoneNote } from "./time";

const hcm = "Asia/Ho_Chi_Minh";

describe("lastRunText", () => {
  it.each<[string, string | null, string, string, string | null]>([
    ["today", "2026-12-25T02:38:00Z", "2026-12-25T03:00:00Z", hcm, "09:38"],
    ["yesterday", "2026-12-24T02:38:00Z", "2026-12-25T03:00:00Z", hcm, "24 Dec"],
    ["the same day a year ago", "2025-12-25T02:38:00Z", "2026-12-25T03:00:00Z", hcm, "25 Dec"],
    ["no run yet", null, "2026-12-25T03:00:00Z", hcm, null],
    ["a time that cannot be read", "not a time", "2026-12-25T03:00:00Z", hcm, null],
    // 17:00 UTC is midnight in Ho Chi Minh City.
    ["just before midnight there", "2026-12-24T16:59:00Z", "2026-12-24T17:01:00Z", hcm, "24 Dec"],
    ["just after midnight there", "2026-12-24T17:00:00Z", "2026-12-24T17:01:00Z", hcm, "00:00"],
    ["another day in UTC, today there", "2026-12-24T18:00:00Z", "2026-12-25T03:00:00Z", hcm, "01:00"],
    ["an unknown zone, today in UTC", "2026-12-25T00:10:00Z", "2026-12-25T23:00:00Z", "Not/AZone", "00:10"],
    ["an unknown zone, yesterday in UTC", "2026-12-24T23:50:00Z", "2026-12-25T00:10:00Z", "Not/AZone", "24 Dec"],
  ])("%s", (_name, iso, now, zone, want) => {
    expect(lastRunText(iso, new Date(now), zone)).toBe(want);
  });
});

describe("shortTime", () => {
  it.each([
    ["today", "2026-12-25T02:38:00Z", "2026-12-25T03:00:00Z", hcm, "09:38"],
    ["yesterday", "2026-12-24T02:38:00Z", "2026-12-25T03:00:00Z", hcm, "24 Dec 2026 09:38"],
    ["yesterday in UTC, today there", "2026-12-24T18:00:00Z", "2026-12-25T03:00:00Z", hcm, "01:00"],
    ["today in UTC, yesterday there", "2026-12-24T16:30:00Z", "2026-12-24T17:30:00Z", hcm, "24 Dec 2026 23:30"],
    ["an unknown zone, today in UTC", "2026-12-25T00:10:00Z", "2026-12-25T23:00:00Z", "Not/AZone", "00:10"],
    ["an unknown zone, yesterday in UTC", "2026-12-24T23:50:00Z", "2026-12-25T00:10:00Z", "Not/AZone", "24 Dec 2026 23:50"],
  ])("%s", (_name, iso, now, zone, want) => {
    expect(shortTime(iso, now, zone)).toBe(want);
  });
});

describe("timeZoneNote", () => {
  const winter = new Date("2026-12-25T03:00:00Z");
  const summer = new Date("2026-07-25T03:00:00Z");

  it.each([
    [hcm, winter, "Asia/Ho_Chi_Minh · UTC+7"],
    ["UTC", winter, "UTC"],
    ["Not/AZone", winter, "UTC"],
    ["Asia/Kolkata", winter, "Asia/Kolkata · UTC+5:30"],
    ["America/New_York", winter, "America/New_York · UTC-5"],
    ["America/New_York", summer, "America/New_York · UTC-4"],
    ["Europe/London", winter, "Europe/London · UTC+0"],
  ])("names %s at %s", (zone, now, want) => {
    expect(timeZoneNote(zone, now)).toBe(want);
  });

  it("uses the current offset when no time is given", () => {
    expect(timeZoneNote(hcm)).toBe("Asia/Ho_Chi_Minh · UTC+7");
  });
});
