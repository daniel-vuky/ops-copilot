import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useRef, useState } from "react";
import { ApiError } from "../api/client";
import type { DocumentJSON, DocumentsResponse } from "../api/types";
import {
  checkFile,
  deleteDocument,
  documentsQueryKey,
  replaceDocument,
  uploadDocument,
  useDocuments,
} from "../knowledge/api";
import { DocumentsCard } from "../knowledge/DocumentsCard";
import { UploadCard } from "../knowledge/UploadCard";

/** Line is one message of the status line. */
type Line = { id: number; text: string; error: boolean };

/** errorText is the message to show for a failed call. */
function errorText(err: unknown): string {
  return err instanceof ApiError ? err.message : "something went wrong";
}

/**
 * Knowledge is the Knowledge screen (UC-02): the upload card and the
 * documents table. Files upload one after another; every result, and every
 * replace or delete result, goes to one status line. A new action clears the
 * line unless an upload queue is still running.
 */
export function Knowledge() {
  const queryClient = useQueryClient();
  const documents = useDocuments();
  const [lines, setLines] = useState<Line[]>([]);
  const [current, setCurrent] = useState<string | null>(null);
  const [busy, setBusy] = useState<ReadonlySet<number>>(new Set());

  const nextLine = useRef(0);
  const queue = useRef<File[]>([]);
  const running = useRef(false);
  const queued = useRef({ done: 0, total: 0 });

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

  /** usage is the latest library usage in the cache, read when a file is checked. */
  const usage = useCallback(
    () => queryClient.getQueryData<DocumentsResponse>(documentsQueryKey)?.usage,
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

  /** drain uploads the queued files one at a time until the queue is empty. */
  const drain = useCallback(async () => {
    running.current = true;
    try {
      for (let file = queue.current.shift(); file; file = queue.current.shift()) {
        queued.current.done += 1;
        const refusal = checkFile(file, usage());
        if (refusal !== null) {
          say(`${file.name}: ${refusal}`, true);
          continue;
        }
        setCurrent(`Uploading ${file.name} (${queued.current.done} of ${queued.current.total})…`);
        try {
          const doc = await uploadDocument(file);
          say(`${file.name} uploaded as doc ${doc.id}.`, false);
          refresh();
        } catch (err) {
          say(`${file.name}: ${errorText(err)}`, true);
        }
      }
    } finally {
      running.current = false;
      queued.current = { done: 0, total: 0 };
      setCurrent(null);
    }
  }, [refresh, say, usage]);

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
      const refusal = checkFile(file, usage(), doc);
      if (refusal !== null) {
        say(`Could not replace ${doc.name} with ${file.name}: ${refusal}`, true);
        return;
      }
      setRowBusy(doc.id, true);
      try {
        const next = await replaceDocument(doc.id, file);
        say(`Replaced doc ${next.id} with ${next.name}.`, false);
        refresh();
      } catch (err) {
        say(`Could not replace ${doc.name} with ${file.name}: ${errorText(err)}`, true);
      } finally {
        setRowBusy(doc.id, false);
      }
    },
    [refresh, say, setRowBusy, startAction, usage],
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
        refresh();
      } catch (err) {
        say(`Could not delete ${doc.name}: ${errorText(err)}`, true);
      } finally {
        setRowBusy(doc.id, false);
      }
    },
    [refresh, say, setRowBusy, startAction],
  );

  const data = documents.data;
  return (
    <>
      <UploadCard usage={data?.usage} onFiles={onFiles}>
        <div className="small oc-kn-status" role="status">
          {current !== null && <p className="muted">{current}</p>}
          {lines.map((line) => (
            <p key={line.id} className={line.error ? "bad-fg" : undefined}>
              {line.text}
            </p>
          ))}
        </div>
      </UploadCard>
      <DocumentsCard
        documents={data?.documents}
        displayTZ={data?.display_tz ?? "UTC"}
        loadError={documents.error === null ? null : errorText(documents.error)}
        onRetry={() => void documents.refetch()}
        busy={busy}
        onReplace={(doc, file) => void onReplace(doc, file)}
        onDelete={(doc) => void onDelete(doc)}
      />
    </>
  );
}
