// @vitest-environment node
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { type Token, tokenize } from "./tokenize";

/** The citation table that the Go half of the rule, DocRefs, is tested on too (ADR 0027 decision 19). */
const cases = JSON.parse(
  readFileSync(
    resolve(import.meta.dirname, "../../../internal/investigations/testdata/citations.json"),
    "utf8",
  ),
) as { name: string; text: string; tokens: Token[] }[];

/**
 * adversarial builds a text of length characters: 300 run lengths used once
 * each, so none of them closes, then closed spans mixed with near-citations.
 */
function adversarial(length: number): string {
  let head = "";
  for (let n = 2; n <= 301; n++) {
    head += "`".repeat(n) + "x";
  }
  const unit = "`a`doc doc 1x `a`doc 0 ";
  return (head + unit.repeat(Math.ceil(length / unit.length))).slice(0, length);
}

/** bestOf5 is the shortest of five timed tokenize(text) runs, in milliseconds. */
function bestOf5(text: string): number {
  let best = Infinity;
  for (let i = 0; i < 5; i++) {
    const start = performance.now();
    tokenize(text);
    best = Math.min(best, performance.now() - start);
  }
  return best;
}

describe("tokenize", () => {
  it.each(cases)("reads the shared case: $name", ({ text, tokens }) => {
    expect(tokenize(text)).toEqual(tokens);
  });

  it("gives no token for an empty text", () => {
    expect(tokenize("")).toEqual([]);
  });

  it("skips the runs that a closed span passed over", () => {
    expect(tokenize("`a `` b` ``c``")).toEqual([
      { kind: "code", text: "a `` b" },
      { kind: "text", text: " " },
      { kind: "code", text: "c" },
    ]);
  });

  it("takes time linear in the text's length", () => {
    const small = adversarial(128_000);
    const large = adversarial(512_000);
    expect(small).toHaveLength(128_000);
    expect(large).toHaveLength(512_000);

    const smallMs = bestOf5(small);
    const largeMs = bestOf5(large);
    expect(largeMs).toBeLessThan(2_000);
    // A linear pass sits near 4 ×, a quadratic one near 16 ×.
    expect(largeMs).toBeLessThan(8 * smallMs + 50);
  });
});
