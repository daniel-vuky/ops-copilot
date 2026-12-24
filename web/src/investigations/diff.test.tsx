import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { type DiffLine, diffLines, diffShownLines, DiffView } from "./diff";

/** kinds is the kind of each line of text, in order. */
function kinds(text: string): DiffLine["kind"][] {
  return diffLines(text).map((line) => line.kind);
}

/** show renders text as a diff fix and returns its block and the block's rows. */
function show(text: string): { block: HTMLElement; rows: () => Element[] } {
  render(<DiffView text={text} />);
  const block = screen.getByRole("group", { name: "Suggested change" });
  return { block, rows: () => Array.from(block.children) };
}

/** numbered is a diff of n added lines, "+1" to "+n". */
function numbered(n: number): string {
  return Array.from({ length: n }, (_, i) => `+${i + 1}`).join("\n");
}

const sample =
  "@@ -1 +1 @@\n--- a/x\n+++ b/x\n-old\n+new\n ctx\ndiff --git a b\nindex 1..2\n\\ No newline\n";

describe("diffLines", () => {
  it("gives every line its kind and keeps its characters", () => {
    expect(diffLines(sample)).toEqual([
      { kind: "hunk", text: "@@ -1 +1 @@" },
      { kind: "file", text: "--- a/x" },
      { kind: "file", text: "+++ b/x" },
      { kind: "del", text: "-old" },
      { kind: "add", text: "+new" },
      { kind: "ctx", text: " ctx" },
      { kind: "meta", text: "diff --git a b" },
      { kind: "meta", text: "index 1..2" },
      { kind: "meta", text: "\\ No newline" },
    ]);
  });

  it("reads --- and +++ as file lines only as a pair", () => {
    // A removed SQL comment is a removed line.
    expect(kinds("--- x\n-y")).toEqual(["del", "del"]);
    expect(kinds("--- x")).toEqual(["del"]);
    expect(kinds("+++ x")).toEqual(["add"]);
    expect(kinds("-x\n+++ y")).toEqual(["del", "add"]);
    expect(kinds("--- a\n+++ b\n+++ c")).toEqual(["file", "file", "add"]);
    // Both markers need their space.
    expect(kinds("---\n+++ b")).toEqual(["del", "add"]);
    expect(kinds("--- a\n+++")).toEqual(["del", "add"]);
  });

  it("drops one empty line after the last line feed", () => {
    expect(diffLines("a\n\n")).toEqual([
      { kind: "ctx", text: "a" },
      { kind: "ctx", text: "" },
    ]);
    expect(diffLines("a")).toEqual([{ kind: "ctx", text: "a" }]);
  });
});

describe("DiffView", () => {
  it("gives each line its class and keeps its first character", () => {
    const { rows } = show(sample);
    expect(rows().map((row) => [row.className, row.textContent])).toEqual([
      ["d-hunk", "@@ -1 +1 @@"],
      ["d-meta", "--- a/x"],
      ["d-meta", "+++ b/x"],
      ["d-del", "-old"],
      ["d-add", "+new"],
      ["d-ctx", " ctx"],
      ["d-meta", "diff --git a b"],
      ["d-meta", "index 1..2"],
      ["d-meta", "\\ No newline"],
    ]);
  });

  it("shows HTML, backticks, URLs and citations as their own characters", () => {
    const lines = ["+<b>x</b>", "-`doc 14`", " see doc 14, https://evil.example/x", "+&lt;i&gt;"];
    const { block, rows } = show(lines.join("\n"));
    expect(rows().map((row) => row.textContent)).toEqual(lines);
    expect(block.querySelector("b, a, code")).toBeNull();
    expect(block.querySelectorAll("*")).toHaveLength(lines.length);
  });

  it("shows the first 2,000 lines until all are asked for", async () => {
    const { rows } = show(numbered(2001));
    expect(diffShownLines).toBe(2000);
    expect(rows()).toHaveLength(2000);
    expect(rows().at(-1)?.textContent).toBe("+2000");

    await userEvent.click(screen.getByRole("button", { name: "Show all 2,001 lines" }));

    expect(rows()).toHaveLength(2001);
    expect(rows().at(-1)?.textContent).toBe("+2001");
    expect(screen.queryByRole("button")).toBeNull();
    expect(rows()[2000]).toHaveFocus(); // the button that had it is gone
  });

  it("cuts another text again after all lines were shown", async () => {
    const { rerender } = render(<DiffView text={numbered(2001)} />);
    await userEvent.click(screen.getByRole("button", { name: "Show all 2,001 lines" }));

    rerender(<DiffView text={numbered(2002)} />);

    expect(screen.getByRole("group", { name: "Suggested change" }).children).toHaveLength(2000);
    expect(screen.getByRole("button", { name: "Show all 2,002 lines" })).toBeInTheDocument();
  });

  it("has no button at 2,000 lines", () => {
    const { rows } = show(`${numbered(2000)}\n`);
    expect(rows()).toHaveLength(2000);
    expect(screen.queryByRole("button")).toBeNull();
  });
});
