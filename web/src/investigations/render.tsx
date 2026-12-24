// The one renderer of the prose Claude wrote in a report (ADR 0027 decisions
// 6 and 7). The text is untrusted: it reaches the page as React text only,
// and the only link made from it goes to a document's own page.
import { useMemo } from "react";
import { Link } from "react-router";
import type { CitedDocument } from "../api/types";
import { documentPath } from "../knowledge/format";
import { type Token, tokenize } from "./tokenize";

/** documentMap indexes the documents a detail answer names by their number, for ReportText. */
export function documentMap(docs: CitedDocument[]): ReadonlyMap<number, CitedDocument> {
  return new Map(docs.map((doc) => [doc.id, doc]));
}

/**
 * ReportText shows a summary, a finding or a text fix: backtick spans in the
 * mono font, a citation of a document in documents as a link to it, marked
 * when it is deleted, and every other character as it is.
 */
export function ReportText({
  text,
  documents,
}: {
  text: string;
  documents: ReadonlyMap<number, CitedDocument>;
}) {
  const tokens = useMemo(() => tokenize(text), [text]);
  // The tokens change only with the text, so their index is a stable key.
  return <div className="oc-text">{tokens.map((token, i) => tokenNode(token, i, documents))}</div>;
}

/** tokenNode is what one token shows as; a citation of an unknown document stays text. */
function tokenNode(token: Token, key: number, documents: ReadonlyMap<number, CitedDocument>) {
  if (token.kind === "code") {
    return (
      <code key={key} className="mono">
        {token.text}
      </code>
    );
  }
  if (token.kind === "text") {
    return token.text;
  }
  const doc = documents.get(token.id);
  if (!doc) {
    return token.text;
  }
  return (
    <Link
      key={key}
      className={doc.deleted ? "cite cite-deleted" : "cite"}
      to={documentPath(token.id)}
      title={doc.name}
    >
      {token.text}
      {doc.deleted && (
        <>
          {" "}
          <span className="small">deleted</span>
        </>
      )}
    </Link>
  );
}
