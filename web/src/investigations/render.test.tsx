import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { describe, expect, it } from "vitest";
import type { CitedDocument } from "../api/types";
import { documentMap, ReportText } from "./render";
import type { Token } from "./tokenize";

const cases = JSON.parse(
  readFileSync(
    resolve(import.meta.dirname, "../../../internal/investigations/testdata/citations.json"),
    "utf8",
  ),
) as { name: string; text: string; refs: number[]; tokens: Token[] }[];

/** 14 is live, 15 is deleted, and any other number is unknown. */
const documents: CitedDocument[] = [
  { id: 14, name: "Runbook.md", deleted: false },
  { id: 15, name: "Old runbook.md", deleted: true },
];

/** show renders text as a report part and returns its .oc-text container. */
function show(text: string, docs: CitedDocument[] = documents): HTMLElement {
  const { container } = render(
    <MemoryRouter>
      <ReportText text={text} documents={documentMap(docs)} />
    </MemoryRouter>,
  );
  const box = container.querySelector<HTMLElement>(".oc-text");
  if (!box) {
    throw new Error("no .oc-text element");
  }
  return box;
}

describe("ReportText", () => {
  // The hostile report of ADR 0003 §6.
  it("shows Markdown, HTML, entities and URLs as their own characters", () => {
    const text = [
      "[click](https://evil.example/x)",
      "![x](https://evil.example/p.png)",
      "<img src=x onerror=alert(1)>",
      '<a href="https://evil.example">y</a>',
      "<script>alert(1)</script>",
      "&lt;b&gt;",
      "https://evil.example/path",
      "evil.example/path",
    ].join("\n");
    const box = show(text);
    expect(box.textContent).toBe(text);
    expect(box.querySelector("a, img, script, b")).toBeNull();
  });

  it("links a live citation to its document", () => {
    const box = show("see doc 14.");
    const link = screen.getByRole("link", { name: "doc 14" });
    expect(link).toHaveAttribute("href", "/knowledge/documents/14");
    expect(link).toHaveAttribute("title", "Runbook.md");
    expect(link).toHaveClass("cite", { exact: true });
    expect(box.textContent).toBe("see doc 14.");
  });

  it("marks a deleted citation in its text and keeps the link", () => {
    show("see Doc 15.");
    const link = screen.getByRole("link", { name: "Doc 15 deleted" });
    expect(link).toHaveAttribute("href", "/knowledge/documents/15");
    expect(link).toHaveClass("cite cite-deleted", { exact: true });
  });

  it("shows a citation of an unknown document as plain text", () => {
    const box = show("see doc 16.");
    expect(box.innerHTML).toBe("see doc 16.");
  });

  it("shows a citation in backticks as mono text, not a link", () => {
    const box = show("`doc 14`");
    expect(box.querySelector("code.mono")?.textContent).toBe("doc 14");
    expect(box.querySelector("a")).toBeNull();
  });

  it("keeps a citation after a bidi override", () => {
    const text = "\u202Edoc 14";
    const box = show(text);
    expect(screen.getByRole("link", { name: "doc 14" })).toHaveAttribute(
      "href",
      "/knowledge/documents/14",
    );
    expect(box.textContent).toBe(text);
  });

  // The tokens leave out only the backtick runs of the spans.
  it.each(cases)("keeps every other character of the shared case: $name", (c) => {
    const box = show(
      c.text,
      c.refs.map((id) => ({ id, name: `${id}.md`, deleted: false })),
    );
    expect(box.textContent).toBe(c.tokens.map((t) => t.text).join(""));
    expect(box.querySelectorAll("a")).toHaveLength(c.tokens.filter((t) => t.kind === "cite").length);
  });
});
