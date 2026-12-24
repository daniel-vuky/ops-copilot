// The grammar of a report's text (ADR 0027 decision 7): backtick spans and
// "doc N" citations, everything else verbatim. The text is untrusted, so the
// pass takes time linear in its length whatever it holds.

/**
 * Token is one piece of a report's text: text shown as it is, the content of
 * a backtick span without its two runs, or a citation as written with the
 * document's number.
 */
export type Token =
  | { kind: "text"; text: string }
  | { kind: "code"; text: string }
  | { kind: "cite"; text: string; id: number };

/** Run is a maximal sequence of backticks. */
type Run = { start: number; length: number };

/** SameLength holds the indexes of the runs of one length, in order, and the first one not yet passed. */
type SameLength = { indexes: number[]; next: number };

/** The most digits of a cited number, which a JavaScript number holds exactly. */
const maxRefDigits = 15;

const backtick = 0x60;
const digit0 = 0x30;

/**
 * tokenize splits text into its tokens, in order. No token is empty and no
 * two text tokens are adjacent.
 *
 * A run of backticks opens a span when a later run of the same length exists,
 * and the first such run closes it. Any other run is literal text.
 */
export function tokenize(text: string): Token[] {
  const tokens: Token[] = [];
  const { runs, byLength } = backtickRuns(text);
  let from = 0; // where the text not yet in a token starts
  let i = 0;
  while (i < runs.length) {
    const open = runs[i];
    const close = closingRun(byLength.get(open.length), i);
    if (close === undefined) {
      i++;
      continue;
    }
    pushProse(tokens, text, from, open.start);
    tokens.push({ kind: "code", text: text.slice(open.start + open.length, runs[close].start) });
    from = runs[close].start + open.length;
    i = close + 1;
  }
  pushProse(tokens, text, from, text.length);
  return tokens;
}

/** backtickRuns collects the runs of text in one pass, with their indexes grouped by length. */
function backtickRuns(text: string): { runs: Run[]; byLength: Map<number, SameLength> } {
  const runs: Run[] = [];
  const byLength = new Map<number, SameLength>();
  let i = 0;
  while (i < text.length) {
    if (text.charCodeAt(i) !== backtick) {
      i++;
      continue;
    }
    const start = i;
    while (i < text.length && text.charCodeAt(i) === backtick) {
      i++;
    }
    const length = i - start;
    const same = byLength.get(length);
    if (same) {
      same.indexes.push(runs.length);
    } else {
      byLength.set(length, { indexes: [runs.length], next: 0 });
    }
    runs.push({ start, length });
  }
  return { runs, byLength };
}

/**
 * closingRun returns the index of the first run after run i among the runs
 * of its length, or undefined. It is called with growing i, so next only
 * moves forward and all calls together pass each run once.
 */
function closingRun(same: SameLength | undefined, i: number): number | undefined {
  if (!same) {
    return undefined; // cannot happen: every run is in the list of its length
  }
  while (same.next < same.indexes.length && same.indexes[same.next] <= i) {
    same.next++;
  }
  return same.indexes[same.next];
}

/** pushProse adds the tokens of text[from:to], which lies outside every span: its citations and the text around them. */
function pushProse(tokens: Token[], text: string, from: number, to: number): void {
  let textFrom = from;
  let i = from;
  while (i < to) {
    const end = citationEnd(text, i);
    if (end === 0) {
      i++;
      continue;
    }
    if (textFrom < i) {
      tokens.push({ kind: "text", text: text.slice(textFrom, i) });
    }
    tokens.push({
      kind: "cite",
      text: text.slice(i, end),
      id: Number(text.slice(i + "doc ".length, end)),
    });
    textFrom = end;
    i = end;
  }
  if (textFrom < to) {
    tokens.push({ kind: "text", text: text.slice(textFrom, to) });
  }
}

/**
 * citationEnd returns where the citation that starts at i ends, or 0 when
 * none starts there: "doc" or "Doc", one space, then 1 to 15 digits not
 * starting with 0, with no ASCII letter, digit or "_" right before or after.
 * It reads at most 20 characters. DocRefs in internal/investigations applies
 * the same rule; both are tested on testdata/citations.json.
 */
function citationEnd(text: string, i: number): number {
  if (!text.startsWith("doc ", i) && !text.startsWith("Doc ", i)) {
    return 0;
  }
  const start = i + "doc ".length;
  if (isWordChar(text, i - 1) || text.charCodeAt(start) === digit0) {
    return 0;
  }
  let end = start;
  while (end - start < maxRefDigits && isDigit(text.charCodeAt(end))) {
    end++;
  }
  // A 16th digit is a word character, so a longer number is refused here.
  return end === start || isWordChar(text, end) ? 0 : end;
}

/** isDigit reports whether code is an ASCII digit; NaN, past the end of a text, is not. */
function isDigit(code: number): boolean {
  return code >= digit0 && code <= 0x39;
}

/** isWordChar reports whether text has an ASCII letter, digit or "_" at i; a place outside text has none. */
function isWordChar(text: string, i: number): boolean {
  const code = text.charCodeAt(i);
  return (
    isDigit(code) ||
    (code >= 0x41 && code <= 0x5a) || // A to Z
    (code >= 0x61 && code <= 0x7a) || // a to z
    code === 0x5f // _
  );
}
