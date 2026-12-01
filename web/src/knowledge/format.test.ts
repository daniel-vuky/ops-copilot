import { describe, expect, it } from "vitest";
import type { SearchHit } from "../api/types";
import {
  formatDay,
  formatMB,
  formatScore,
  formatSize,
  hitLabel,
  hitPath,
  stateLabel,
  statePill,
  typeLabel,
} from "./format";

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
    expect(stateLabel("extracted")).toBe("Indexing");
    expect(stateLabel("indexed")).toBe("Indexed");
    expect(stateLabel("no_text")).toBe("No text");
    expect(stateLabel("failed")).toBe("Failed");
  });

  it("gives each state its pill", () => {
    expect(statePill("extracting")).toBe("pill p-info");
    expect(statePill("extracted")).toBe("pill p-info");
    expect(statePill("indexed")).toBe("pill p-success");
    expect(statePill("no_text")).toBe("pill p-warning");
    expect(statePill("failed")).toBe("pill p-danger");
  });
});

/** hit builds a search hit with sensible defaults. */
function hit(over: Partial<SearchHit> = {}): SearchHit {
  return {
    document_id: 14,
    name: "Payment gateway runbook.md",
    type: "markdown",
    page: 1,
    section: "",
    start: 0,
    end: 10,
    snippet: [{ text: "gateway", mark: true }],
    score: 11.4,
    ...over,
  };
}

describe("hitLabel", () => {
  it.each([
    ["markdown with a section", hit({ section: "2. Timeouts" }), "Payment gateway runbook.md · 2. Timeouts"],
    ["markdown without a section", hit(), "Payment gateway runbook.md · page 1"],
    [
      "PDF page 3",
      hit({ name: "Incident postmortem.pdf", type: "pdf", page: 3 }),
      "Incident postmortem.pdf · page 3",
    ],
    [
      "DOCX with a heading",
      hit({ name: "Checklist.docx", type: "docx", section: "Rollback" }),
      "Checklist.docx · Rollback",
    ],
    [
      "draw.io titled page",
      hit({ name: "Checkout.drawio", type: "drawio", page: 2, section: "Payments" }),
      "Checkout.drawio · page “Payments”",
    ],
    [
      "draw.io untitled page",
      hit({ name: "Checkout.drawio", type: "drawio", page: 2 }),
      "Checkout.drawio · page 2",
    ],
  ])("%s", (_, h, want) => {
    expect(hitLabel(h)).toBe(want);
  });
});

describe("hitPath", () => {
  it("links to the chunk's page and start", () => {
    expect(hitPath(hit({ document_id: 7, page: 3, start: 120 }))).toBe(
      "/knowledge/documents/7?page=3&offset=120",
    );
  });
});

describe("formatScore", () => {
  it.each([
    [11.4372, "11.4"],
    [8, "8.0"],
    [0.1, "0.1"],
    [0.0999, "<0.1"],
    [0.04, "<0.1"],
    [2.6e-6, "<0.1"],
    [0, "<0.1"],
  ])("%d shows as %s", (score, want) => {
    expect(formatScore(score)).toBe(want);
  });
});
