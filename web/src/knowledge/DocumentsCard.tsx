import { useRef, useState, type ChangeEvent, type Ref } from "react";
import { Link } from "react-router";
import type { DocumentJSON, DocumentState } from "../api/types";
import { accept } from "./api";
import { documentPath, formatDay, formatSize, stateLabel, statePill, typeLabel } from "./format";

/** Filter is the documents tab: every document, or one final state. */
type Filter = "all" | Extract<DocumentState, "no_text" | "failed">;

/** emptyFilter is what a tab that matches nothing says. */
const emptyFilter: Record<Exclude<Filter, "all">, string> = {
  no_text: "No documents without text",
  failed: "No failed documents",
};

/** The number of skeleton rows shown while the list loads. */
const skeletonRows = 3;

/** The number of table columns. */
const columns = 7;

/** DocumentsCardProps feed the documents card. */
export type DocumentsCardProps = {
  /** documents is the list, or undefined while it loads or after it failed. */
  documents: DocumentJSON[] | undefined;
  /** displayTZ is the zone days are shown in. */
  displayTZ: string;
  /** loadError is why the list could not be loaded, when it could not. */
  loadError: string | null;
  /** refreshFailed says the last refetch failed while an older list is shown. */
  refreshFailed: boolean;
  /** headingRef receives the card's heading, which takes focus after a delete. */
  headingRef?: Ref<HTMLHeadingElement>;
  onRetry: () => void;
  /** busy holds the ids of documents with a replace or delete in flight. */
  busy: ReadonlySet<number>;
  onReplace: (doc: DocumentJSON, file: File) => void;
  onDelete: (doc: DocumentJSON) => void;
};

/**
 * DocumentsCard is the documents table with its All / No text / Failed tabs
 * (filtered in the client). Each name links to its document page and is
 * always rendered as text.
 */
export function DocumentsCard(props: DocumentsCardProps) {
  const { documents, displayTZ, loadError, refreshFailed, headingRef, onRetry, busy } = props;
  const { onReplace, onDelete } = props;
  const [filter, setFilter] = useState<Filter>("all");

  const count = (state: DocumentState) => documents?.filter((d) => d.state === state).length ?? 0;
  const shown = documents?.filter((d) => filter === "all" || d.state === filter);

  const tab = (value: Filter, label: string, n?: number) => (
    <button
      className="tab"
      type="button"
      aria-pressed={filter === value}
      onClick={() => setFilter(value)}
    >
      {label}
      {n !== undefined && (
        <>
          {" "}
          <span className="mono">{n}</span>
        </>
      )}
    </button>
  );

  let body;
  if (documents === undefined && loadError !== null) {
    body = (
      <div className="state" role="alert">
        <p className="state-title">Could not load the documents</p>
        <p className="state-body">{loadError}</p>
        <button className="btn" type="button" onClick={onRetry}>
          Retry
        </button>
      </div>
    );
  } else if (documents !== undefined && documents.length === 0) {
    body = (
      <div className="state">
        <p className="state-title">No documents yet</p>
        <p className="state-body">Add Markdown, PDF, DOCX or draw.io files above.</p>
      </div>
    );
  } else if (shown !== undefined && shown.length === 0 && filter !== "all") {
    body = (
      <div className="state">
        <p className="state-title">{emptyFilter[filter]}</p>
      </div>
    );
  } else {
    body = (
      <div className="scroll-x">
        <table className="tbl">
          <thead>
            <tr>
              <th scope="col">Name</th>
              <th scope="col">Type</th>
              <th scope="col" className="r">
                Size
              </th>
              <th scope="col" className="r">
                Chunks
              </th>
              <th scope="col">State</th>
              <th scope="col">Uploaded</th>
              <th scope="col">
                <span className="sr">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody aria-busy={shown === undefined ? true : undefined}>
            {shown === undefined
              ? Array.from({ length: skeletonRows }, (_, i) => (
                  <tr key={i}>
                    <td colSpan={columns}>
                      {i === 0 && <span className="sr">Loading documents…</span>}
                      <span className="skel oc-skel-line" />
                    </td>
                  </tr>
                ))
              : shown.map((d) => (
                  <DocumentRow
                    key={d.id}
                    doc={d}
                    displayTZ={displayTZ}
                    busy={busy.has(d.id)}
                    onReplace={onReplace}
                    onDelete={onDelete}
                  />
                ))}
          </tbody>
        </table>
      </div>
    );
  }

  return (
    <section className="glass" aria-labelledby="oc-kn-docs">
      <div className="card-h">
        <h2 className="card-t oc-kn-docs-title" id="oc-kn-docs" ref={headingRef} tabIndex={-1}>
          Documents
          {documents !== undefined && (
            <>
              {" · "}
              <span className="mono">{documents.length}</span>
            </>
          )}
        </h2>
        <div className="tabs" role="group" aria-label="Filter documents">
          {tab("all", "All")}
          {tab("no_text", "No text", count("no_text"))}
          {tab("failed", "Failed", count("failed"))}
        </div>
      </div>
      {refreshFailed && (
        <p className="small bad-fg oc-kn-refresh">
          Could not refresh the list; it may be out of date.
        </p>
      )}
      {body}
    </section>
  );
}

/** DocumentRowProps feed one table row. */
type DocumentRowProps = {
  doc: DocumentJSON;
  displayTZ: string;
  busy: boolean;
  onReplace: (doc: DocumentJSON, file: File) => void;
  onDelete: (doc: DocumentJSON) => void;
};

/**
 * DocumentRow is one document. Replace is a button that opens the row's
 * hidden file input; the input is reset after every choice. While a replace
 * or delete runs, both buttons stay focusable but do nothing (aria-disabled).
 */
function DocumentRow({ doc, displayTZ, busy, onReplace, onDelete }: DocumentRowProps) {
  const input = useRef<HTMLInputElement>(null);

  const onChange = (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.currentTarget.files?.[0];
    e.currentTarget.value = "";
    if (file) {
      onReplace(doc, file);
    }
  };

  return (
    <tr>
      <td>
        <Link className="link oc-doc-name" to={documentPath(doc.id)}>
          {doc.name}
        </Link>
        <div className="small muted mono">doc {doc.id}</div>
      </td>
      <td>
        <span className="tag">{typeLabel(doc.type)}</span>
      </td>
      <td className="r mono small">{formatSize(doc.size_bytes)}</td>
      {/* Only an indexed document has chunks (ADR 0010 §5). */}
      <td className="r mono small">{doc.state === "indexed" ? doc.chunk_count : "—"}</td>
      <td>
        <span className={statePill(doc.state)}>{stateLabel(doc.state)}</span>
        {doc.state === "failed" && doc.failure_reason && (
          <div className="small muted oc-doc-reason">{doc.failure_reason}</div>
        )}
      </td>
      <td className="small">
        <span className="mono">{formatDay(doc.uploaded_at, displayTZ)}</span>
        <div className="muted">{doc.uploaded_by_name || doc.uploaded_by}</div>
      </td>
      <td className="r oc-doc-actions">
        <button
          className="btn btn-sm btn-ghost"
          type="button"
          aria-label={`Replace ${doc.name}`}
          aria-disabled={busy ? "true" : undefined}
          onClick={() => {
            if (!busy) {
              input.current?.click();
            }
          }}
        >
          Replace
        </button>
        <input ref={input} type="file" accept={accept} hidden tabIndex={-1} onChange={onChange} />
        <button
          className="btn btn-sm btn-ghost"
          type="button"
          aria-label={`Delete ${doc.name}`}
          aria-disabled={busy ? "true" : undefined}
          onClick={() => {
            if (!busy) {
              onDelete(doc);
            }
          }}
        >
          Delete
        </button>
      </td>
    </tr>
  );
}
