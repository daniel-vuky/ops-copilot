import { describe, expect, it } from "vitest";
import type { DocumentJSON, DocumentUsage } from "../api/types";
import { checkFile } from "./api";

const MB = 1 << 20;

/** file builds a File named name that reports size bytes. */
function file(name: string, size = 10): File {
  const f = new File(["x"], name);
  Object.defineProperty(f, "size", { value: size });
  return f;
}

/** usage builds a usage with a 20 MB file limit and a 200 MB library limit. */
function usage(used: number): DocumentUsage {
  return { used_bytes: used, limit_bytes: 200 * MB, max_file_bytes: 20 * MB };
}

/** row is a live document of size bytes. */
function row(size: number): DocumentJSON {
  return {
    id: 3,
    name: "old.md",
    type: "markdown",
    size_bytes: size,
    state: "extracted",
    uploaded_at: "2026-11-27T03:00:00Z",
    uploaded_by: "a@example.test",
    uploaded_by_name: "A",
  };
}

describe("checkFile", () => {
  const cases: [
    name: string,
    f: File,
    u: DocumentUsage | undefined,
    replacing: DocumentJSON | undefined,
    want: "type" | "size" | "quota" | null,
  ][] = [
    ["upper-case extension", file("README.MD"), usage(0), undefined, null],
    ["mixed-case .markdown", file("a.Markdown"), usage(0), undefined, null],
    ["pdf", file("a.pdf"), usage(0), undefined, null],
    ["docx", file("a.docx"), usage(0), undefined, null],
    ["drawio", file("a.drawio"), usage(0), undefined, null],
    ["no extension", file("noext"), usage(0), undefined, "type"],
    ["last extension wins", file("x.md.txt"), usage(0), undefined, "type"],
    ["trailing dot", file("x.md."), usage(0), undefined, "type"],
    ["type is checked before usage is known", file("a.txt"), undefined, undefined, "type"],
    ["no usage yet: only the type", file("a.md", 500 * MB), undefined, undefined, null],
    ["exactly the file limit", file("a.md", 20 * MB), usage(0), undefined, null],
    ["one byte over the file limit", file("a.md", 20 * MB + 1), usage(0), undefined, "size"],
    ["exactly the room left", file("a.md", 3 * MB), usage(197 * MB), undefined, null],
    ["one byte over the room left", file("a.md", 3 * MB + 1), usage(197 * MB), undefined, "quota"],
    ["a full library refuses an empty file", file("a.md", 0), usage(200 * MB), undefined, "quota"],
    ["an over-full library refuses an empty file", file("a.md", 0), usage(201 * MB), undefined, "quota"],
    ["replace: exactly limit − used + row size", file("a.md", 6 * MB), usage(199 * MB), row(5 * MB), null],
    ["replace: one byte over", file("a.md", 6 * MB + 1), usage(199 * MB), row(5 * MB), "quota"],
    ["replace: the file limit still applies", file("a.md", 20 * MB + 1), usage(0), row(20 * MB), "size"],
  ];

  it.each(cases)("%s", (_, f, u, replacing, want) => {
    const got = checkFile(f, u, replacing);
    expect(got?.kind ?? null).toBe(want);
    if (got !== null) {
      expect(got.message).not.toBe("");
    }
  });
});
