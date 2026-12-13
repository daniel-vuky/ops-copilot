import { describe, expect, it } from "vitest";
import type { CveNotScanned, CveScan, CveStack } from "../api/types";
import {
  cvePagePath,
  notScannedNote,
  osvLink,
  parseProjectId,
  readListFilter,
  scanPill,
  sourceLabel,
  stateLabel,
  zeroWireHeader,
  zeroWireLink,
  zeroWireTooltip,
} from "./format";

describe("osvLink", () => {
  it.each([
    ["GHSA-4x6r-9c2m-77qp", "https://osv.dev/vulnerability/GHSA-4x6r-9c2m-77qp"],
    ["CVE-2026-31842", "https://osv.dev/vulnerability/CVE-2026-31842"],
    ["PYSEC-2026.12:x_y", "https://osv.dev/vulnerability/PYSEC-2026.12:x_y"],
    ["a", "https://osv.dev/vulnerability/a"],
    ["A" + "b".repeat(127), "https://osv.dev/vulnerability/A" + "b".repeat(127)],
  ])("links %s", (id, want) => {
    expect(osvLink(id)).toBe(want);
  });

  it.each([
    [""],
    ["-GHSA"],
    [".hidden"],
    ["GHSA/../x"],
    ["GHSA x"],
    ["javascript:alert(1)"],
    ["CVE-2026-1?x=1"],
    ["CVE-2026-1#x"],
    ["Ä-1"],
    ["A" + "b".repeat(128)],
  ])("refuses %j", (id) => {
    expect(osvLink(id)).toBeNull();
  });
});

describe("zeroWireLink", () => {
  it.each([
    ["mesh-router-bypass", "https://radar.cloudflare.com/zero-wire/mesh-router-bypass"],
    ["0day", "https://radar.cloudflare.com/zero-wire/0day"],
    ["a" + "-".repeat(127), "https://radar.cloudflare.com/zero-wire/a" + "-".repeat(127)],
  ])("links %s", (slug, want) => {
    expect(zeroWireLink(slug)).toBe(want);
  });

  it.each([
    [""],
    ["-lead"],
    ["Upper"],
    ["a_b"],
    ["a/b"],
    ["../x"],
    ["a.b"],
    ["a b"],
    ["a" + "b".repeat(128)],
  ])("refuses %j", (slug) => {
    expect(zeroWireLink(slug)).toBeNull();
  });
});

describe("zeroWireTooltip", () => {
  it("names the title and the UTC review date", () => {
    expect(
      zeroWireTooltip({ slug: "s", title: "Router <b>bypass</b>", reviewed_on: "2026-12-01" }),
    ).toBe("Cloudflare Zero Wire briefing: Router <b>bypass</b> · reviewed 01 Dec 2026");
  });

  it("shows a date it cannot read as it came", () => {
    expect(zeroWireTooltip({ slug: "s", title: "T", reviewed_on: "soon" })).toBe(
      "Cloudflare Zero Wire briefing: T · reviewed soon",
    );
  });
});

describe("scanPill", () => {
  const base: CveScan = {
    last_at: "2026-12-10T23:00:00Z",
    failed_at: null,
    next_at: "2026-12-11T23:00:00Z",
    active: false,
  };

  it.each([
    ["active wins over everything", { active: true, failed_at: "x", last_at: null }, "pill p-info", "Scanning"],
    ["failed wins over not scanned", { failed_at: "x", last_at: null }, "pill p-danger", "Scan failed"],
    ["failed after a good scan", { failed_at: "x" }, "pill p-danger", "Scan failed"],
    ["never scanned", { last_at: null }, "pill p-neutral", "Not scanned yet"],
    ["scanned", {}, "pill p-success", "Scanned"],
  ] as const)("%s", (_, over, className, text) => {
    expect(scanPill({ ...base, ...over })).toEqual({ className, text });
  });
});

describe("zeroWireHeader", () => {
  it.each([
    [{ enabled: true, fetched_at: "2026-12-10T23:00:07Z" }, "Zero Wire 11 Dec 2026 06:00"],
    [{ enabled: true, fetched_at: null }, "Zero Wire not fetched yet"],
    [{ enabled: false, fetched_at: null }, "Zero Wire off"],
    [{ enabled: false, fetched_at: "2026-12-10T23:00:07Z" }, "Zero Wire off"],
  ])("%j", (zw, want) => {
    expect(zeroWireHeader(zw, "Asia/Ho_Chi_Minh")).toBe(want);
  });
});

describe("stateLabel", () => {
  it.each([
    [{ state: "open", new: true }, "pill p-warning", "New"],
    [{ state: "open", new: false }, "pill p-info", "Open"],
    [{ state: "ignored", new: false }, "pill p-neutral", "Ignored"],
    [{ state: "ignored", new: true }, "pill p-neutral", "Ignored"],
    [{ state: "resolved", new: false }, "pill p-success", "Resolved"],
  ] as const)("%j", (f, className, text) => {
    expect(stateLabel(f)).toEqual({ className, text });
  });
});

describe("sourceLabel", () => {
  it("names hand entries", () => {
    expect(sourceLabel("by_hand")).toBe("entered by hand");
    expect(sourceLabel("package-lock.json")).toBe("package-lock.json");
  });
});

describe("parseProjectId", () => {
  it.each([
    ["3", 3],
    ["42", 42],
    ["9007199254740991", 9007199254740991],
  ])("reads %s", (s, want) => {
    expect(parseProjectId(s)).toBe(want);
  });

  it.each([[undefined], [""], ["0"], ["03"], ["-1"], ["+1"], ["1e3"], ["abc"], ["1.0"], ["9007199254740993"]])(
    "refuses %j",
    (s) => {
      expect(parseProjectId(s)).toBeNull();
    },
  );
});

describe("readListFilter", () => {
  it.each([
    ["", "open", false],
    ["?state=new", "new", false],
    ["?state=ignored&zero_wire=1", "ignored", true],
    ["?state=open", "open", false],
    ["?state=resolved", "open", false],
    ["?zero_wire=true", "open", false],
    ["?zero_wire=1", "open", true],
  ] as const)("%s", (search, state, zeroWire) => {
    expect(readListFilter(new URLSearchParams(search))).toEqual({ state, zeroWire });
  });
});

describe("cvePagePath", () => {
  it.each([
    [null, "open", false, "/cve"],
    [3, "open", false, "/cve/projects/3"],
    [null, "new", false, "/cve?state=new"],
    [3, "ignored", true, "/cve/projects/3?state=ignored&zero_wire=1"],
    [null, "open", true, "/cve?zero_wire=1"],
  ] as const)("%j %s %j", (project, state, zeroWire, want) => {
    expect(cvePagePath(project, { state, zeroWire })).toBe(want);
  });
});

/** entry builds a not-scanned entry. */
function entry(over: Partial<CveNotScanned> = {}): CveNotScanned {
  return {
    project_id: 2,
    project: "atlas-storefront",
    ecosystem: "Other",
    name: "nginx",
    reason: "other",
    ...over,
  };
}

/** stack builds a stack summary from its entries. */
function stack(entries: CveNotScanned[], total = entries.length): CveStack {
  return { projects: 2, packages: 10, not_scanned_total: total, not_scanned: entries };
}

describe("notScannedNote", () => {
  it("is null when every entry is scanned", () => {
    expect(notScannedNote(stack([]))).toBeNull();
  });

  it("names one entry", () => {
    expect(notScannedNote(stack([entry()]))).toEqual({
      title: "1 entry is not scanned.",
      lines: [
        "Outside the ecosystems OSV covers (npm, Packagist, Go, PyPI): nginx on atlas-storefront.",
        "They stay listed in Projects for reference.",
      ],
    });
  });

  it("groups entries by reason and by project", () => {
    const note = notScannedNote(
      stack([
        entry(),
        entry({ name: "php" }),
        entry({ name: "left-pad", ecosystem: "npm", reason: "unknown_version" }),
        entry({ project_id: 3, project: "nova-payments", name: "redis" }),
        entry({ project_id: 3, project: "nova-payments", name: "varnish" }),
        entry({ project_id: 3, project: "nova-payments", name: "zabbix" }),
      ]),
    );
    expect(note).toEqual({
      title: "6 entries are not scanned.",
      lines: [
        "Outside the ecosystems OSV covers (npm, Packagist, Go, PyPI): nginx and php on atlas-storefront; redis, varnish and zabbix on nova-payments.",
        "No version to check: left-pad on atlas-storefront.",
        "They stay listed in Projects for reference.",
      ],
    });
  });

  it("says how many more are not listed", () => {
    const entries = Array.from({ length: 50 }, (_, i) => entry({ name: `pkg-${i}` }));
    const note = notScannedNote(stack(entries, 53));
    expect(note?.title).toBe("53 entries are not scanned.");
    expect(note?.lines).toContain("And 3 more are not listed here.");
    expect(note?.lines[0]).toContain("pkg-0, pkg-1,");
    expect(note?.lines[0]).toContain("pkg-48 and pkg-49 on atlas-storefront.");
  });

  it("says one more in the singular", () => {
    const note = notScannedNote(stack([entry()], 2));
    expect(note?.lines).toContain("And 1 more is not listed here.");
  });
});
