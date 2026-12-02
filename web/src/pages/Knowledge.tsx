import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState, type DragEvent } from "react";
import { ApiError, errorText } from "../api/client";
import type { DocumentJSON, DocumentState, DocumentsResponse } from "../api/types";
import { useUser } from "../auth/UserContext";
import {
  checkFile,
  deleteDocument,
  documentsQueryKey,
  fetchDocuments,
  type Refusal,
  replaceDocument,
  searchesQueryKey,
  uploadDocument,
  useDocuments,
} from "../knowledge/api";
import { DocumentsCard } from "../knowledge/DocumentsCard";
import { SearchCard } from "../knowledge/SearchCard";
import { UploadCard } from "../knowledge/UploadCard";
import { UseFromClaude } from "../knowledge/UseFromClaude";

/** Line is one message of the status line. */
type Line = { id: number; text: string; error: boolean };

/** isSignedOut reports whether err is a 401: the session ended. */
function isSignedOut(err: unknown): boolean {
  return err instanceof ApiError && err.status === 401;
}

/**
 * newlyIndexed reports whether a document that was extracting or indexing
 * (extracted) in before is indexed in after: it can now match a search.
 */
function newlyIndexed(before: Map<number, DocumentState>, after: DocumentJSON[]): boolean {
  return after.some((d) => {
    const was = before.get(d.id);
    return d.state === "indexed" && (was === "extracting" || was === "extracted");
  });
}

/** cancelDrag keeps the browser from opening a file dropped next to the drop zone. */
function cancelDrag(e: DragEvent) {
  e.preventDefault();
}

/**
 * Knowledge is the Knowledge screen (UC-02, UC-03, UC-09): the upload card
 * beside the "Use from Claude" card (ADR 0014 decision 11), the "Try a
 * search" card (its query in ?q=) and the documents table. Files
 * upload one after another; every result, and every replace or delete
 * result, goes to one status line. A new action clears the
 * line unless an upload queue is still running. The queue stops when the
 * session ends (401) or the screen is left. When the polled list shows a
 * document become indexed, the shown search runs again.
 */
export function Knowledge() {
  const { user } = useUser();
  const queryClient = useQueryClient();
  const documents = useDocuments();
  const [lines, setLines] = useState<Line[]>([]);
  const [current, setCurrent] = useState<string | null>(null);
  const [busy, setBusy] = useState<ReadonlySet<number>>(new Set());

  const nextLine = useRef(0);
  const queue = useRef<File[]>([]);
  const running = useRef(false);
  const queued = useRef({ done: 0, total: 0 });
  const alive = useRef(true);
  const docsHeading = useRef<HTMLHeadingElement>(null);
  const states = useRef<Map<number, DocumentState>>(new Map());

  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  const listed = documents.data?.documents;
  useEffect(() => {
    if (listed === undefined) {
      return;
    }
    const before = states.current;
    states.current = new Map(listed.map((d) => [d.id, d.state]));
    if (newlyIndexed(before, listed)) {
      void queryClient.invalidateQueries({ queryKey: searchesQueryKey });
    }
  }, [listed, queryClient]);

  const say = useCallback((text: string, error: boolean) => {
    nextLine.current += 1;
    const id = nextLine.current;
    setLines((prev) => [...prev, { id, text, error }]);
  }, []);

  /** startAction clears the status line unless an upload queue is running. */
  const startAction = useCallback(() => {
    if (!running.current) {
      setLines([]);
    }
  }, []);

  /**
   * check runs the client checks against the cached usage. A quota refusal
   * may come from a stale list, so the list is fetched fresh once and the
   * file checked again before it is refused.
   */
  const check = useCallback(
    async (file: File, replacing?: DocumentJSON): Promise<Refusal | null> => {
      const cached = queryClient.getQueryData<DocumentsResponse>(documentsQueryKey);
      const refusal = checkFile(file, cached?.usage, replacing);
      if (refusal?.kind !== "quota") {
        return refusal;
      }
      try {
        const fresh = await queryClient.fetchQuery({
          queryKey: documentsQueryKey,
          queryFn: fetchDocuments,
          staleTime: 0,
          retry: false,
        });
        const row = replacing && (fresh.documents.find((d) => d.id === replacing.id) ?? replacing);
        return checkFile(file, fresh.usage, row);
      } catch {
        return refusal;
      }
    },
    [queryClient],
  );

  const refresh = useCallback(
    () => void queryClient.invalidateQueries({ queryKey: documentsQueryKey }),
    [queryClient],
  );

  const setRowBusy = useCallback((id: number, on: boolean) => {
    setBusy((prev) => {
      const next = new Set(prev);
      if (on) {
        next.add(id);
      } else {
        next.delete(id);
      }
      return next;
    });
  }, []);

  /**
   * drain uploads the queued files one at a time until the queue is empty,
   * the screen is left, or the session ends.
   */
  const drain = useCallback(async () => {
    running.current = true;
    try {
      while (alive.current && queue.current.length > 0) {
        const file = queue.current.shift() as File;
        queued.current.done += 1;
        const refusal = await check(file);
        if (refusal !== null) {
          say(`${file.name}: ${refusal.message}`, true);
          continue;
        }
        if (!alive.current) {
          break;
        }
        setCurrent(`Uploading ${file.name} (${queued.current.done} of ${queued.current.total})…`);
        try {
          const doc = await uploadDocument(file);
          say(`${file.name} uploaded as doc ${doc.id}.`, false);
        } catch (err) {
          say(`${file.name}: ${errorText(err)}`, true);
          if (isSignedOut(err)) {
            break;
          }
        }
        refresh();
      }
    } finally {
      queue.current = [];
      running.current = false;
      queued.current = { done: 0, total: 0 };
      setCurrent(null);
    }
  }, [check, refresh, say]);

  const onFiles = useCallback(
    (files: File[]) => {
      if (files.length === 0) {
        return;
      }
      startAction();
      queue.current.push(...files);
      queued.current.total += files.length;
      if (!running.current) {
        void drain();
      }
    },
    [drain, startAction],
  );

  const onReplace = useCallback(
    async (doc: DocumentJSON, file: File) => {
      startAction();
      setRowBusy(doc.id, true);
      try {
        const refusal = await check(file, doc);
        if (refusal !== null) {
          say(`Could not replace ${doc.name} with ${file.name}: ${refusal.message}`, true);
          return;
        }
        const next = await replaceDocument(doc.id, file);
        say(`Replaced doc ${next.id} with ${next.name}.`, false);
      } catch (err) {
        say(`Could not replace ${doc.name} with ${file.name}: ${errorText(err)}`, true);
      } finally {
        setRowBusy(doc.id, false);
        refresh();
      }
    },
    [check, refresh, say, setRowBusy, startAction],
  );

  const onDelete = useCallback(
    async (doc: DocumentJSON) => {
      if (!window.confirm(`Delete ${doc.name}? It is removed from the library for everyone.`)) {
        return;
      }
      startAction();
      setRowBusy(doc.id, true);
      try {
        await deleteDocument(doc.id);
        say(`Deleted ${doc.name}.`, false);
        // The row and its buttons are gone; keep focus in the card.
        docsHeading.current?.focus();
      } catch (err) {
        say(`Could not delete ${doc.name}: ${errorText(err)}`, true);
      } finally {
        setRowBusy(doc.id, false);
        refresh();
      }
    },
    [refresh, say, setRowBusy, startAction],
  );

  const data = documents.data;
  return (
    <div className="oc-kn" onDragOver={cancelDrag} onDrop={cancelDrag}>
      <div className="cols-1-1">
        <UploadCard usage={data?.usage} onFiles={onFiles}>
          <div className="small oc-kn-status" role="status" aria-atomic="false">
            {current !== null && <p className="muted">{current}</p>}
            {lines.map((line) => (
              <p key={line.id} className={line.error ? "bad-fg" : undefined}>
                {line.text}
              </p>
            ))}
          </div>
        </UploadCard>
        <UseFromClaude publicUrl={user.publicUrl} />
      </div>
      <SearchCard />
      <DocumentsCard
        documents={data?.documents}
        displayTZ={data?.display_tz ?? "UTC"}
        loadError={documents.error === null ? null : errorText(documents.error)}
        refreshFailed={documents.isError && data !== undefined}
        onRetry={() => void documents.refetch()}
        busy={busy}
        headingRef={docsHeading}
        onReplace={(doc, file) => void onReplace(doc, file)}
        onDelete={(doc) => void onDelete(doc)}
      />
    </div>
  );
}
