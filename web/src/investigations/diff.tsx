// A suggested fix that is a diff (ADR 0027 decision 9). The text is
// untrusted and shown as it is: each line is one React text node, with no
// transform and no link.
import { useEffect, useMemo, useRef, useState } from "react";

export type DiffLine = { kind: "hunk" | "file" | "meta" | "add" | "del" | "ctx"; text: string };

/** diffShownLines is how many lines DiffView shows before it is asked for all of them. */
export const diffShownLines = 2000;

const lineClass: Record<DiffLine["kind"], string> = {
  hunk: "d-hunk",
  file: "d-meta",
  meta: "d-meta",
  add: "d-add",
  del: "d-del",
  ctx: "d-ctx",
};

/**
 * diffLines splits text at its line feeds and names the kind of each line,
 * which keeps every character. One empty line after the last line feed is
 * dropped.
 */
export function diffLines(text: string): DiffLine[] {
  const lines = text.split("\n");
  if (lines.length > 1 && lines[lines.length - 1] === "") {
    lines.pop();
  }
  return lines.map((line, i) => ({ kind: lineKind(line, lines[i - 1], lines[i + 1]), text: line }));
}

/**
 * lineKind is the kind of line between its neighbours. "--- " and "+++ " name
 * files only as a pair, so a removed SQL comment ("--- x") stays a removed line.
 */
function lineKind(
  line: string,
  previous: string | undefined,
  next: string | undefined,
): DiffLine["kind"] {
  if (line.startsWith("@@")) {
    return "hunk";
  }
  if (line.startsWith("--- ") && next?.startsWith("+++ ")) {
    return "file";
  }
  if (line.startsWith("+++ ") && previous?.startsWith("--- ")) {
    return "file";
  }
  if (line.startsWith("diff ") || line.startsWith("index ") || line.startsWith("\\")) {
    return "meta";
  }
  if (line.startsWith("+")) {
    return "add";
  }
  if (line.startsWith("-")) {
    return "del";
  }
  return "ctx";
}

/**
 * DiffView shows text line by line, the first diffShownLines of them until
 * all are asked for. Focus then moves from the button, which goes away, to
 * the first line it showed; another text starts cut again.
 */
export function DiffView({ text }: { text: string }) {
  const [allFor, setAllFor] = useState<string | null>(null);
  const all = allFor === text;
  const firstNew = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (all) {
      firstNew.current?.focus();
    }
  }, [all]);
  const lines = useMemo(() => diffLines(text), [text]);
  const shown = all ? lines : lines.slice(0, diffShownLines);
  return (
    <>
      <div className="diff" role="group" aria-label="Suggested change">
        {shown.map((line, i) => (
          // The lines change only with the text, so their index is a stable key.
          <div
            key={i}
            className={lineClass[line.kind]}
            {...(i === diffShownLines && { ref: firstNew, tabIndex: -1 })}
          >
            {line.text}
          </div>
        ))}
      </div>
      {shown.length < lines.length && (
        <button className="btn btn-sm" type="button" onClick={() => setAllFor(text)}>
          Show all {lines.length.toLocaleString("en-US")} lines
        </button>
      )}
    </>
  );
}
