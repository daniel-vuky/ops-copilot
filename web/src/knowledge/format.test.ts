import { describe, expect, it } from "vitest";
import { formatDay, formatMB, formatSize, stateLabel, typeLabel } from "./format";

describe("formatDay", () => {
  it("shows the day in the display zone", () => {
    expect(formatDay("2026-11-29T18:30:00Z", "Asia/Ho_Chi_Minh")).toBe("30 Nov 2026");
    expect(formatDay("2026-11-29T18:30:00Z", "UTC")).toBe("29 Nov 2026");
  });

  it("uses the fixed three-letter month names", () => {
    expect(formatDay("2026-09-02T03:00:00Z", "UTC")).toBe("02 Sep 2026");
    expect(formatDay("2026-01-15T12:00:00Z", "UTC")).toBe("15 Jan 2026");
    expect(formatDay("2026-12-31T12:00:00Z", "UTC")).toBe("31 Dec 2026");
  });

  it("falls back to UTC for an unknown zone", () => {
    expect(formatDay("2026-11-29T18:30:00Z", "Not/AZone")).toBe("29 Nov 2026");
  });

  it("shows an unreadable time as it came", () => {
    expect(formatDay("yesterday", "UTC")).toBe("yesterday");
  });
});

describe("formatSize", () => {
  const MB = 1 << 20;
  it.each([
    [0, "0 B"],
    [512, "512 B"],
    [1024, "1 KB"],
    [18 * 1024, "18 KB"],
    [240 * 1024 + 300, "240 KB"],
    [MB - 1, "1 MB"],
    [MB, "1 MB"],
    [Math.round(1.4 * MB), "1.4 MB"],
    [Math.round(6.8 * MB), "6.8 MB"],
    [20 * MB, "20 MB"],
  ])("%d bytes is %s", (bytes, want) => {
    expect(formatSize(bytes)).toBe(want);
  });
});

describe("formatMB", () => {
  const MB = 1 << 20;
  it.each([
    [0, "0"],
    [74 * MB, "74"],
    [200 * MB, "200"],
    [Math.round(1.4 * MB), "1.4"],
    [1024, "0.1"],
  ])("%d bytes is %s MB", (bytes, want) => {
    expect(formatMB(bytes)).toBe(want);
  });
});

describe("labels", () => {
  it("names the types and states", () => {
    expect(typeLabel("markdown")).toBe("Markdown");
    expect(typeLabel("pdf")).toBe("PDF");
    expect(typeLabel("docx")).toBe("DOCX");
    expect(typeLabel("drawio")).toBe("draw.io");
    expect(stateLabel("extracting")).toBe("Extracting");
    expect(stateLabel("extracted")).toBe("Extracted");
    expect(stateLabel("no_text")).toBe("No text");
    expect(stateLabel("failed")).toBe("Failed");
  });
});
