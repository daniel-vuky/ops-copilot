import { useState, type ChangeEvent, type DragEvent, type ReactNode } from "react";
import type { DocumentUsage } from "../api/types";
import { accept } from "./api";
import { formatMB } from "./format";

/** UploadCardProps feed the upload card. */
export type UploadCardProps = {
  /** usage is the library's size and limits, once the list has loaded. */
  usage: DocumentUsage | undefined;
  /** onFiles receives every file chosen or dropped, in order. */
  onFiles: (files: File[]) => void;
  /** children is the status line shown under the note. */
  children?: ReactNode;
};

/**
 * UploadCard is the "Add documents" card (design/ui/Knowledge.dc.html): the
 * usage, and a drop zone around a visually hidden file input. It spans the
 * full width, since "Use from Claude" is not built yet.
 */
export function UploadCard({ usage, onFiles, children }: UploadCardProps) {
  const [over, setOver] = useState(false);

  const onChange = (e: ChangeEvent<HTMLInputElement>) => {
    const files = Array.from(e.currentTarget.files ?? []);
    // Reset so choosing the same file again fires change again.
    e.currentTarget.value = "";
    onFiles(files);
  };
  const onDragOver = (e: DragEvent<HTMLLabelElement>) => {
    e.preventDefault();
    setOver(true);
  };
  const onDragLeave = (e: DragEvent<HTMLLabelElement>) => {
    // Moving onto a child of the zone also fires dragleave on the zone.
    const to = e.relatedTarget;
    if (to instanceof Node && e.currentTarget.contains(to)) {
      return;
    }
    setOver(false);
  };
  const onDrop = (e: DragEvent<HTMLLabelElement>) => {
    e.preventDefault();
    setOver(false);
    onFiles(Array.from(e.dataTransfer?.files ?? []));
  };

  return (
    <section className="glass" aria-labelledby="oc-kn-upload">
      <div className="card-h">
        <h2 className="card-t" id="oc-kn-upload">
          Add documents
        </h2>
        {usage && (
          <span className="small muted">
            <span className="mono">{formatMB(usage.used_bytes)}</span> MB of{" "}
            <span className="mono">{formatMB(usage.limit_bytes)}</span> MB used
          </span>
        )}
      </div>
      <div className="card-b oc-kn-upload">
        <label
          className={over ? "drop oc-drop-over" : "drop"}
          onDragOver={onDragOver}
          onDragLeave={onDragLeave}
          onDrop={onDrop}
        >
          <svg
            width="28"
            height="28"
            viewBox="0 0 24 24"
            fill="none"
            stroke="#295CA9"
            strokeWidth="2"
            strokeLinecap="round"
            strokeLinejoin="round"
            aria-hidden="true"
          >
            <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4M17 8l-5-5-5 5M12 3v12" />
          </svg>
          <span className="strong">Drop files here or choose files</span>
          <span className="small muted">
            Markdown, PDF, DOCX, draw.io
            {usage && (
              <>
                {" "}
                · up to <span className="mono">{formatMB(usage.max_file_bytes)}</span> MB each
              </>
            )}
          </span>
          <input type="file" multiple accept={accept} className="sr" onChange={onChange} />
        </label>
        <p className="small muted oc-kn-note">
          Text is extracted on the server and indexed for keyword search. A scanned PDF has no text
          to extract and is marked “No text”. The library is shared by everyone on the team.
        </p>
        {children}
      </div>
    </section>
  );
}
