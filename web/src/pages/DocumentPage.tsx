import { useEffect, useMemo, useRef, type ReactNode, type RefObject } from "react";
import { Link, useParams, useSearchParams } from "react-router";
import { ApiError, errorText } from "../api/client";
import type { DocumentJSON, TextCursor, TextPart, TextResponse } from "../api/types";
import { useDocument, useDocumentText } from "../knowledge/api";
import {
  documentPath,
  formatDay,
  formatSize,
  stateLabel,
  statePill,
  typeLabel,
} from "../knowledge/format";

/** canonical matches a canonical decimal: no sign, no leading zero, no exponent. */
const canonical = /^(0|[1-9][0-9]*)$/;

/** parseCanonical reads s as a canonical decimal safe integer, or null. */
function parseCanonical(s: string): number | null {
  if (!canonical.test(s)) {
    return null;
  }
  const n = Number(s);
  return Number.isSafeInteger(n) ? n : null;
}

/** parseId reads a document number from the route: a canonical decimal of at least 1. */
function parseId(s: string | undefined): number | null {
  const n = s === undefined ? null : parseCanonical(s);
  return n !== null && n >= 1 ? n : null;
}

/**
 * Start is where the page starts reading: the first stored page, a cursor
 * from the address (a search hit's page and start), or a cursor the address
 * cannot hold.
 */
type Start = { kind: "first" } | { kind: "cursor"; cursor: TextCursor } | { kind: "bad" };

/**
 * readStart reads ?page=&offset= as the server does (ADR 0010 §7): no page is
 * the first stored page, and then only an offset of 0 may be given; a page is
 * a canonical decimal of at least 1, and its offset (default 0) a canonical
 * decimal.
 */
function readStart(params: URLSearchParams): Start {
  const page = params.get("page");
  const offset = params.get("offset");
  if (page === null) {
    return offset === null || offset === "0" ? { kind: "first" } : { kind: "bad" };
  }
  const p = parseCanonical(page);
  const o = offset === null ? 0 : parseCanonical(offset);
  if (p === null || p < 1 || o === null) {
    return { kind: "bad" };
  }
  return { kind: "cursor", cursor: { page: p, offset: o } };
}

/** badPosition is what a cursor the page or the server refuses says. */
const badPosition = "That position is not in this document.";

/** isFromStart reports whether cursor is the start of page 1, which needs no "From the start". */
function isFromStart(cursor: TextCursor): boolean {
  return cursor.page === 1 && cursor.offset === 0;
}

/** Block is one page of the shown text: the parts of it read so far, in order. */
type Block = { page: number; title: string; parts: Pick<TextPart, "offset" | "text">[] };

/** toBlocks groups the parts read so far into one block per page, in order. */
function toBlocks(responses: TextResponse[]): Block[] {
  const blocks: Block[] = [];
  for (const res of responses) {
    for (const part of res.parts) {
      const last = blocks[blocks.length - 1];
      const run = { offset: part.offset, text: part.text };
      if (last !== undefined && last.page === part.page) {
        last.parts.push(run);
      } else {
        blocks.push({ page: part.page, title: part.title, parts: [run] });
      }
    }
  }
  return blocks;
}

/** pageHeadingId is the id of block page's heading, which takes focus after "Show more". */
function pageHeadingId(page: number): string {
  return `oc-doc-page-${page}`;
}

/** isNotFound reports whether err is the server's 404. */
function isNotFound(err: unknown): boolean {
  return err instanceof ApiError && err.status === 404;
}

/** isRefused reports whether err is a 4xx: asking again gets the same answer. */
function isRefused(err: unknown): boolean {
  return err instanceof ApiError && err.status >= 400 && err.status < 500;
}

/** NotFoundCard says no document has the number in the address. */
function NotFoundCard() {
  return (
    <section className="glass">
      <div className="state">
        <p className="state-title">Document not found</p>
        <p className="state-body">No document has this number.</p>
        <Link className="link" to="/knowledge">
          Back to Knowledge
        </Link>
      </div>
    </section>
  );
}

/**
 * DocumentPage is the page of one document (UC-03, ADR 0010 §7): its name,
 * number, state and details, and its text page by page. It starts at
 * ?page=&offset= when the address holds a cursor (a search hit links to its
 * chunk) and offers to read from the start; otherwise it starts at the first
 * stored page. Names, titles and text are always rendered as text. A
 * successful Retry moves focus to the document's name.
 */
export function DocumentPage() {
  const { documentId } = useParams();
  const id = parseId(documentId);
  const loaded = useDocument(id ?? 0, id !== null);
  const nameRef = useRef<HTMLHeadingElement>(null);
  const retried = useRef(false);
  const hasData = loaded.data !== undefined;

  useEffect(() => {
    if (hasData && retried.current) {
      retried.current = false;
      nameRef.current?.focus();
    }
  }, [hasData]);

  if (id === null || isNotFound(loaded.error)) {
    return <NotFoundCard />;
  }
  const data = loaded.data;
  if (data === undefined) {
    if (loaded.isError) {
      return (
        <section className="glass">
          <div className="state" role="alert">
            <p className="state-title">Could not load the document</p>
            <p className="state-body">{errorText(loaded.error)}</p>
            <button
              className="btn"
              type="button"
              onClick={() => {
                retried.current = true;
                void loaded.refetch();
              }}
            >
              Retry
            </button>
          </div>
        </section>
      );
    }
    return (
      <section className="glass">
        <p className="small muted oc-doc-msg">Loading the document…</p>
      </section>
    );
  }
  return (
    <div className="oc-kn">
      <DetailsCard doc={data.document} displayTZ={data.display_tz} nameRef={nameRef} />
      <TextCard doc={data.document} displayTZ={data.display_tz} />
    </div>
  );
}

/** CardProps feed the cards of a loaded document. */
type CardProps = { doc: DocumentJSON; displayTZ: string };

/** DetailsCard is the document's name, number, state and details. */
function DetailsCard({
  doc,
  displayTZ,
  nameRef,
}: CardProps & { nameRef: RefObject<HTMLHeadingElement | null> }) {
  const deleted = doc.deleted_at !== undefined;
  return (
    <section className="glass" aria-labelledby="oc-doc-title">
      <div className="card-h">
        <div className="oc-doc-head">
          <h2
            className="card-t oc-doc-name oc-doc-focus"
            id="oc-doc-title"
            ref={nameRef}
            tabIndex={-1}
          >
            {doc.name}
          </h2>
          <span className="small muted mono">doc {doc.id}</span>
        </div>
        {deleted ? (
          <span className="pill p-neutral">Deleted</span>
        ) : (
          <span className={statePill(doc.state)}>{stateLabel(doc.state)}</span>
        )}
      </div>
      <div className="card-b">
        <dl className="kv">
          <dt>Type</dt>
          <dd>{typeLabel(doc.type)}</dd>
          <dt>Size</dt>
          <dd className="mono">{formatSize(doc.size_bytes)}</dd>
          <dt>Chunks</dt>
          {/* Only an indexed document has chunks (ADR 0010 §5). */}
          <dd className="mono">{doc.state === "indexed" && !deleted ? doc.chunk_count : "—"}</dd>
          <dt>Uploaded</dt>
          <dd>
            {formatDay(doc.uploaded_at, displayTZ)} by {doc.uploaded_by_name || doc.uploaded_by}
          </dd>
        </dl>
      </div>
    </section>
  );
}

/**
 * TextCard is the document's text. Only a live indexed or extracted document
 * has text to read; any other state, and a deleted document, says why there
 * is none without asking the server. "From the start" and a successful Retry
 * move focus to the card's heading.
 */
function TextCard({ doc, displayTZ }: CardProps) {
  const [params] = useSearchParams();
  const start = readStart(params);
  const from = start.kind === "cursor" ? start.cursor : undefined;
  const readable =
    doc.deleted_at === undefined && (doc.state === "indexed" || doc.state === "extracted");
  const text = useDocumentText(doc.id, from, readable && start.kind !== "bad");
  const headingRef = useRef<HTMLHeadingElement>(null);
  const retried = useRef(false);
  const hasText = text.data !== undefined;
  const blocks = useMemo(
    () => (text.data === undefined ? [] : toBlocks(text.data.pages)),
    [text.data],
  );

  useEffect(() => {
    if (hasText && retried.current) {
      retried.current = false;
      headingRef.current?.focus();
    }
  }, [hasText]);

  const retry = () => {
    retried.current = true;
    void text.refetch();
  };

  let body: ReactNode;
  if (doc.deleted_at !== undefined) {
    body = message(`This document was deleted on ${formatDay(doc.deleted_at, displayTZ)}.`);
  } else if (doc.state === "extracting") {
    body = message("The text is not ready yet.");
  } else if (doc.state === "no_text") {
    body = message("No text was found in this document.");
  } else if (doc.state === "failed") {
    body = message(
      doc.failure_reason
        ? `The text could not be extracted: ${doc.failure_reason}.`
        : "The text could not be extracted.",
    );
  } else if (start.kind === "bad") {
    body = <Failure text={badPosition} />;
  } else if (text.data === undefined) {
    body = text.isError ? (
      <Failure text={errorText(text.error)} onRetry={isRefused(text.error) ? undefined : retry} />
    ) : (
      <p className="small muted oc-doc-msg">Loading the text…</p>
    );
  } else {
    body = (
      <Pages blocks={blocks} text={text} fromCursor={from !== undefined} headingRef={headingRef} />
    );
  }

  const offerStart =
    readable &&
    (start.kind === "bad" || (start.kind === "cursor" && !isFromStart(start.cursor)));
  return (
    <section className="glass" aria-labelledby="oc-doc-text">
      <div className="card-h">
        <h2 className="card-t oc-doc-focus" id="oc-doc-text" ref={headingRef} tabIndex={-1}>
          Text
        </h2>
        {offerStart && (
          <Link
            className="link small"
            to={documentPath(doc.id)}
            onClick={() => headingRef.current?.focus()}
          >
            From the start
          </Link>
        )}
      </div>
      {body}
    </section>
  );
}

/** message is a quiet one-line state of the text card. */
function message(text: string): ReactNode {
  return (
    <div className="state">
      <p className="state-title">{text}</p>
    </div>
  );
}

/** Failure is a failed read of the text card, with a retry when one can help. */
function Failure({ text, onRetry }: { text: string; onRetry?: () => void }) {
  return (
    <div className="state" role="alert">
      <p className="state-title">Could not load the text</p>
      <p className="state-body">{text}</p>
      {onRetry && (
        <button className="btn" type="button" onClick={onRetry}>
          Retry
        </button>
      )}
    </div>
  );
}

/** PagesProps feed the shown pages and the "Show more" control. */
type PagesProps = {
  blocks: Block[];
  text: ReturnType<typeof useDocumentText>;
  /** fromCursor says the read started at a cursor from the address. */
  fromCursor: boolean;
  /** headingRef is the card's heading, the last resort for focus after "Show more". */
  headingRef: RefObject<HTMLHeadingElement | null>;
};

/**
 * Pages shows each page in its own block (id "page-N") under its title or
 * "Page N", each part read so far appended as its own text node, and "Show
 * more" while the server has more text, then "End of the text." in its
 * place. A failed "Show more" keeps the text and the button. When the last
 * part arrives and the button goes, focus moves to the first page heading it
 * added, or to the end marker when it only continued the shown page.
 */
function Pages({ blocks, text, fromCursor, headingRef }: PagesProps) {
  // The number of blocks shown when "Show more" was clicked, while it runs.
  const pending = useRef<number | null>(null);
  const endRef = useRef<HTMLParagraphElement>(null);
  const { hasNextPage, isFetchingNextPage } = text;

  useEffect(() => {
    if (pending.current === null || isFetchingNextPage) {
      return;
    }
    const before = pending.current;
    pending.current = null;
    if (hasNextPage) {
      // The button is still there and keeps focus.
      return;
    }
    const added = blocks[before];
    const target = added === undefined ? null : document.getElementById(pageHeadingId(added.page));
    (target ?? endRef.current ?? headingRef.current)?.focus();
  }, [blocks, hasNextPage, isFetchingNextPage, headingRef]);

  if (blocks.length === 0 && !hasNextPage) {
    return message(fromCursor ? "No more text after this position." : "This document has no text.");
  }
  const more = () => {
    if (isFetchingNextPage) {
      return;
    }
    // A second click before the re-render joins the fetch already running.
    pending.current = blocks.length;
    void text.fetchNextPage({ cancelRefetch: false });
  };
  return (
    <>
      {blocks.map((b) => (
        <div key={b.page} className="card-b oc-doc-page" id={`page-${b.page}`}>
          <h3 className="oc-doc-page-t oc-doc-focus" id={pageHeadingId(b.page)} tabIndex={-1}>
            {b.title !== "" ? b.title : `Page ${b.page}`}
          </h3>
          {b.parts[0].offset > 0 && (
            <p className="small muted oc-doc-cont">… continues from earlier in this page</p>
          )}
          <pre className="oc-doc-text">
            {b.parts.map((part) => (
              <span key={part.offset}>{part.text}</span>
            ))}
          </pre>
        </div>
      ))}
      {!hasNextPage && blocks.length > 0 && (
        <div className="card-f">
          <p className="small muted oc-doc-focus" tabIndex={-1} ref={endRef}>
            End of the text.
          </p>
        </div>
      )}
      {hasNextPage && (
        <div className="card-f">
          <button
            className="btn"
            type="button"
            aria-disabled={isFetchingNextPage ? "true" : undefined}
            onClick={more}
          >
            Show more
          </button>
          <span className="small" role="status">
            {isFetchingNextPage ? (
              <span className="muted">Loading…</span>
            ) : (
              text.isFetchNextPageError && (
                <span className="bad-fg">Could not load more: {errorText(text.error)}</span>
              )
            )}
          </span>
        </div>
      )}
    </>
  );
}
