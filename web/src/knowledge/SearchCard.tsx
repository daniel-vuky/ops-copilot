import { Fragment, useState, type FormEvent, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router";
import { errorText } from "../api/client";
import type { SearchHit } from "../api/types";
import { useSearch } from "./api";
import { formatScore, hitLabel, hitPath } from "./format";

/** hitCount says how many hits a search found, for screen readers. */
function hitCount(n: number): string {
  if (n === 0) {
    return "No hits";
  }
  return n === 1 ? "1 hit" : `${n} hits`;
}

/**
 * SearchCard is the "Try a search" card of the Knowledge screen
 * (design/ui/Knowledge.dc.html): a keyword search of the indexed documents
 * (ADR 0010 §4). The query lives in ?q=, so the Topbar's search and the
 * browser's history drive it too. Names, sections and snippets are always
 * rendered as text; only a snippet's marked runs become <mark> elements.
 */
export function SearchCard() {
  const [params, setParams] = useSearchParams();
  const q = (params.get("q") ?? "").trim();
  const search = useSearch(q);

  // The box shows ?q= and follows it when it changes from outside the card.
  const [draft, setDraft] = useState(q);
  const [shown, setShown] = useState(q);
  if (shown !== q) {
    setShown(q);
    setDraft(q);
  }

  const onSubmit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const value = draft.trim();
    if (value === q) {
      // The same search: run it again without a new history entry.
      setDraft(q);
      if (q !== "") {
        void search.refetch();
      }
      return;
    }
    setParams((prev) => {
      const next = new URLSearchParams(prev);
      if (value === "") {
        next.delete("q");
      } else {
        next.set("q", value);
      }
      return next;
    });
  };

  const hits = search.data?.hits;
  let body: ReactNode = null;
  if (q === "") {
    // No query: the card is only its search box.
  } else if (hits !== undefined) {
    // A failed refresh keeps the last result, hits or none, under a note.
    body = (
      <>
        {search.isError && (
          <p className="small bad-fg oc-kn-refresh">
            Could not refresh the results; they may be out of date.{" "}
            <button
              className="btn btn-sm btn-ghost"
              type="button"
              onClick={() => void search.refetch()}
            >
              Retry
            </button>
          </p>
        )}
        {hits.length === 0 ? (
          <div className="state">
            <p className="state-title">No documents match</p>
            <p className="state-body">
              Try other words. Only indexed documents are searched, and every word must match.
            </p>
          </div>
        ) : (
          <ol className="list oc-hits" aria-busy={search.isFetching ? true : undefined}>
            {hits.map((hit) => (
              <HitRow key={`${hit.document_id}:${hit.page}:${hit.start}`} hit={hit} />
            ))}
          </ol>
        )}
      </>
    );
  } else if (search.isError) {
    body = (
      <div className="state" role="alert">
        <p className="state-title">Could not search</p>
        <p className="state-body">{errorText(search.error)}</p>
        <button className="btn" type="button" onClick={() => void search.refetch()}>
          Retry
        </button>
      </div>
    );
  } else {
    body = <p className="small muted oc-kn-search-msg">Searching…</p>;
  }

  return (
    <section className="glass" aria-labelledby="oc-kn-try">
      <div className="card-h">
        <h2 className="card-t" id="oc-kn-try">
          Try a search
        </h2>
        <form
          className="search oc-kn-search"
          role="search"
          aria-label="Try a document search"
          onSubmit={onSubmit}
        >
          <svg
            width="16"
            height="16"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            strokeWidth="2"
            strokeLinecap="round"
            strokeLinejoin="round"
            aria-hidden="true"
          >
            <path d="M11 3a8 8 0 1 0 0 16 8 8 0 0 0 0-16zM21 21l-4.3-4.3"></path>
          </svg>
          <input
            type="search"
            name="q"
            aria-label="Try a document search"
            placeholder="Search documents…"
            value={draft}
            onChange={(e) => setDraft(e.currentTarget.value)}
          />
        </form>
      </div>
      <p className="sr" aria-live="polite">
        {q !== "" && hits !== undefined ? hitCount(hits.length) : ""}
      </p>
      {body}
    </section>
  );
}

/**
 * HitRow is one hit: its document number, a link to its document at the
 * chunk's page and start, the snippet with its matches marked, and the score
 * (formatScore: one decimal, or "<0.1").
 */
function HitRow({ hit }: { hit: SearchHit }) {
  return (
    <li className="li oc-hit">
      <span className="cite oc-hit-cite">doc {hit.document_id}</span>
      <div className="grow">
        <Link className="link oc-hit-link" to={hitPath(hit)}>
          {hitLabel(hit)}
        </Link>
        <div className="small muted oc-hit-snippet">
          {hit.snippet.map((seg, i) =>
            seg.mark ? (
              <mark className="hl" key={i}>
                {seg.text}
              </mark>
            ) : (
              <Fragment key={i}>{seg.text}</Fragment>
            ),
          )}
        </div>
      </div>
      <span className="mono small muted oc-hit-score">score {formatScore(hit.score)}</span>
    </li>
  );
}
