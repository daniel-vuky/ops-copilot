import { useQueryClient } from "@tanstack/react-query";
import {
  useId,
  useRef,
  useState,
  type ChangeEvent,
  type DragEvent,
  type KeyboardEvent,
  type MouseEvent,
  type RefObject,
} from "react";
import { Link } from "react-router";
import { ApiError, errorText } from "../api/client";
import type { HandEcosystem, Stack, StackFile } from "../api/types";
import { formatDay } from "../knowledge/format";
import {
  addStackPackage,
  removeStackFile,
  removeStackPackage,
  stackQueryKey,
  uploadStackFile,
  useStack,
} from "./stackApi";

/** accept is the file input's accept attribute: the extensions of the eight names. */
const accept = ".lock,.json,.yaml,.mod,.txt";

/** acceptedNames is the upload label's list of the names the server reads (ADR 0016 §3). */
const acceptedNames =
  "composer.lock, composer.json, package-lock.json, package.json, pnpm-lock.yaml, yarn.lock, go.mod, requirements.txt";

/** ecosystems are the add row's choices, in the design's order (ADR 0016 §12). */
const ecosystems: { value: HandEcosystem; label: string }[] = [
  { value: "npm", label: "npm" },
  { value: "Packagist", label: "Packagist" },
  { value: "Go", label: "Go" },
  { value: "PyPI", label: "PyPI" },
  { value: "Other", label: "Other (not scanned)" },
];

/** Packages is "N package" or "N packages", N in mono. */
function Packages({ n }: { n: number }) {
  return (
    <>
      <span className="mono">{n}</span> {n === 1 ? "package" : "packages"}
    </>
  );
}

/**
 * guessedNote is the warning of a file whose versions are guessed (ADR 0016
 * §16): requirements.txt has no lockfile, so it asks for pinned versions.
 */
function guessedNote(file: StackFile): string {
  return file.name === "requirements.txt"
    ? "ranges, so versions are guessed. Pin versions with == for exact results."
    : "ranges, so versions are guessed. Upload the lockfile for exact results.";
}

/** dropOneText is the refusal of a drop of several files: the section uploads one at a time. */
const dropOneText = "Drop one file at a time.";

/** Area is the part of the section a write belongs to; its error is shown there. */
type Area = "files" | "hand";

/** SeeFindings links the section's header to the project's CVE page (ADR 0020 decision 19). */
function SeeFindings({ projectId }: { projectId: number }) {
  return (
    <Link className="link small" to={`/cve/projects/${projectId}`}>
      See findings
    </Link>
  );
}

/** StackSectionProps feed the section. */
export type StackSectionProps = {
  /** projectId is an existing project other than "Unassigned" (ADR 0016 §13). */
  projectId: number;
};

/**
 * StackSection is the "Declared stack" card of the Projects screen (ADR 0016
 * §16, design/ui/Projects.dc.html): uploaded lockfiles and manifests, and
 * packages entered by hand. Its header links "See findings" to the
 * project's CVE page (ADR 0020 decision 19). It sits beside the
 * project form, never inside it, so nothing here submits the project. Each
 * write answers the whole stack, which replaces the shown one; a refusal is
 * shown as text next to the control that caused it.
 */
export function StackSection({ projectId }: StackSectionProps) {
  const queryClient = useQueryClient();
  const stack = useStack(projectId, true);
  const titleId = useId();
  const [over, setOver] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [busy, setBusy] = useState<Record<Area, boolean>>({ files: false, hand: false });
  const [errors, setErrors] = useState<Record<Area, string | null>>({ files: null, hand: null });
  const [ecosystem, setEcosystem] = useState<HandEcosystem>("npm");
  const [name, setName] = useState("");
  const [version, setVersion] = useState("");
  // running is set before a write starts and cleared when it ends, so a
  // second click or Enter in the same tick (before busy renders) sends nothing.
  const running = useRef<Record<Area, boolean>>({ files: false, hand: false });
  const filesHeadingRef = useRef<HTMLHeadingElement>(null);
  const handHeadingRef = useRef<HTMLHeadingElement>(null);
  const nameRef = useRef<HTMLInputElement>(null);

  /**
   * write runs call for area: one write at a time per area. A load of the
   * stack still in flight is cancelled first, so its older answer cannot
   * replace the write's. The write's answer replaces the cached stack; a
   * refusal is shown in the area, and a 404 (the file or entry is gone)
   * reloads the stack. It reports success.
   */
  async function write(area: Area, verb: string, call: () => Promise<Stack>): Promise<boolean> {
    if (running.current[area]) {
      return false;
    }
    running.current[area] = true;
    setBusy((prev) => ({ ...prev, [area]: true }));
    setErrors((prev) => ({ ...prev, [area]: null }));
    try {
      await queryClient.cancelQueries({ queryKey: stackQueryKey(projectId), exact: true });
      queryClient.setQueryData(stackQueryKey(projectId), await call());
      return true;
    } catch (err) {
      setErrors((prev) => ({ ...prev, [area]: `Could not ${verb}: ${errorText(err)}` }));
      if (err instanceof ApiError && err.status === 404) {
        void queryClient.invalidateQueries({ queryKey: stackQueryKey(projectId), exact: true });
      }
      return false;
    } finally {
      running.current[area] = false;
      setBusy((prev) => ({ ...prev, [area]: false }));
    }
  }

  /** focusLater focuses ref once the answer has rendered, as a removed button cannot keep focus. */
  function focusLater(ref: RefObject<HTMLElement | null>) {
    requestAnimationFrame(() => ref.current?.focus());
  }

  async function upload(file: File | undefined) {
    if (file === undefined || running.current.files) {
      return;
    }
    setUploading(true);
    try {
      await write("files", `upload ${file.name}`, () => uploadStackFile(projectId, file));
    } finally {
      setUploading(false);
    }
  }

  async function removeFile(file: StackFile) {
    if (await write("files", `remove ${file.name}`, () => removeStackFile(projectId, file.id))) {
      focusLater(filesHeadingRef);
    }
  }

  async function add() {
    const body = { ecosystem, name, version };
    if (await write("hand", "add the package", () => addStackPackage(projectId, body))) {
      setName("");
      setVersion("");
      nameRef.current?.focus();
    }
  }

  async function removePackage(id: number, packageName: string) {
    if (await write("hand", `remove ${packageName}`, () => removeStackPackage(projectId, id))) {
      focusLater(handHeadingRef);
    }
  }

  const onChange = (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.currentTarget.files?.[0];
    // Reset so choosing the same file again fires change again.
    e.currentTarget.value = "";
    void upload(file);
  };
  // The input stays focusable while a write runs (aria-disabled), so it
  // only refuses to open the file picker then.
  const onInputClick = (e: MouseEvent<HTMLInputElement>) => {
    if (busy.files) {
      e.preventDefault();
    }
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
    const dropped = Array.from(e.dataTransfer?.files ?? []);
    if (dropped.length > 1) {
      setErrors((prev) => ({ ...prev, files: dropOneText }));
      return;
    }
    void upload(dropped[0]);
  };
  // Enter in the add row adds the entry; the row is in no form, and this
  // keeps it from ever submitting one.
  const onAddKey = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === "Enter" && !e.nativeEvent.isComposing) {
      e.preventDefault();
      void add();
    }
  };

  if (stack.data === undefined) {
    return (
      <section className="glass" aria-labelledby={titleId} aria-busy={stack.error === null}>
        <div className="card-h">
          <h2 className="card-t" id={titleId}>
            Declared stack
          </h2>
          <SeeFindings projectId={projectId} />
        </div>
        {stack.error === null ? (
          <div className="card-b oc-pj-skel">
            <span className="sr">Loading the declared stack…</span>
            <span className="skel oc-skel-line" />
            <span className="skel oc-skel-line" />
          </div>
        ) : (
          <div className="state" role="alert">
            <p className="state-title">Could not load the declared stack</p>
            <p className="state-body">{errorText(stack.error)}</p>
            <button className="btn" type="button" onClick={() => void stack.refetch()}>
              Retry
            </button>
          </div>
        )}
      </section>
    );
  }

  const { files, packages, display_tz: tz } = stack.data;
  return (
    <section className="glass" aria-labelledby={titleId}>
      <div className="card-h">
        <h2 className="card-t" id={titleId}>
          Declared stack · <Packages n={stack.data.package_count} />
        </h2>
        <SeeFindings projectId={projectId} />
      </div>
      <div className="card-b oc-stk-body">
        <div>
          <h3 className="sec-h oc-stk-focus" ref={filesHeadingRef} tabIndex={-1}>
            From files
          </h3>
          <label
            className={over ? "drop oc-stk-drop oc-drop-over" : "drop oc-stk-drop"}
            onDragOver={onDragOver}
            onDragLeave={onDragLeave}
            onDrop={onDrop}
          >
            <span className="strong">Upload a lockfile or manifest</span>
            <span className="small muted">
              {acceptedNames}. A new upload of the same file replaces the old one.
            </span>
            <input
              type="file"
              className="sr"
              accept={accept}
              aria-disabled={busy.files ? "true" : undefined}
              onClick={onInputClick}
              onChange={onChange}
            />
          </label>
          {errors.files !== null && (
            <p className="small bad-fg oc-stk-msg" role="alert">
              {errors.files}
            </p>
          )}
          <div className="small oc-stk-status" role="status">
            {uploading && <p>Uploading…</p>}
          </div>
          {files.length > 0 && (
            <ul className="list glass-sunk oc-stk-files">
              {files.map((f) => (
                <li className="li" key={f.id}>
                  <span className="tag">{f.name}</span>
                  <span className="grow small">
                    <Packages n={f.package_count} /> · {f.ecosystem}
                    {f.guessed && (
                      <>
                        {" · "}
                        <span className="warn-fg">{guessedNote(f)}</span>
                      </>
                    )}
                  </span>
                  <span className="mono small muted oc-stk-day">{formatDay(f.uploaded_at, tz)}</span>
                  <button
                    className="btn btn-sm btn-ghost"
                    type="button"
                    aria-label={`Remove ${f.name}`}
                    aria-disabled={busy.files ? "true" : undefined}
                    onClick={() => {
                      if (!busy.files) {
                        void removeFile(f);
                      }
                    }}
                  >
                    Remove
                  </button>
                </li>
              ))}
            </ul>
          )}
        </div>
        <div>
          <h3 className="sec-h oc-stk-focus" ref={handHeadingRef} tabIndex={-1}>
            Entered by hand · <span className="mono">{packages.length}</span>
          </h3>
          <div className="scroll-x glass-sunk">
            <table className="tbl">
              <thead>
                <tr>
                  <th scope="col">Ecosystem</th>
                  <th scope="col">Package</th>
                  <th scope="col">Version</th>
                  <th scope="col">Scanned</th>
                  <th scope="col">
                    <span className="sr">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {packages.map((p) => (
                  <tr key={p.id}>
                    <td>{p.ecosystem}</td>
                    <td className="mono small oc-stk-cell">{p.name}</td>
                    <td className="mono small oc-stk-cell">{p.version}</td>
                    {p.scanned ? (
                      <td className="small">Yes</td>
                    ) : (
                      <td>
                        <span className="tag">Not scanned</span>
                      </td>
                    )}
                    <td className="r">
                      <button
                        className="btn btn-sm btn-ghost"
                        type="button"
                        aria-label={`Remove ${p.name} ${p.version}`}
                        aria-disabled={busy.hand ? "true" : undefined}
                        onClick={() => {
                          if (!busy.hand) {
                            void removePackage(p.id, p.name);
                          }
                        }}
                      >
                        Remove
                      </button>
                    </td>
                  </tr>
                ))}
                <tr>
                  <td>
                    <select
                      className="select"
                      aria-label="Ecosystem"
                      value={ecosystem}
                      onChange={(e) => setEcosystem(e.target.value as HandEcosystem)}
                    >
                      {ecosystems.map((o) => (
                        <option key={o.value} value={o.value}>
                          {o.label}
                        </option>
                      ))}
                    </select>
                  </td>
                  <td>
                    <input
                      ref={nameRef}
                      className="input mono"
                      type="text"
                      aria-label="Package name"
                      placeholder="vendor/package"
                      value={name}
                      readOnly={busy.hand}
                      onChange={(e) => setName(e.target.value)}
                      onKeyDown={onAddKey}
                      spellCheck={false}
                      autoComplete="off"
                    />
                  </td>
                  <td>
                    <input
                      className="input mono"
                      type="text"
                      aria-label="Version"
                      placeholder="1.2.3"
                      value={version}
                      readOnly={busy.hand}
                      onChange={(e) => setVersion(e.target.value)}
                      onKeyDown={onAddKey}
                      spellCheck={false}
                      autoComplete="off"
                    />
                  </td>
                  <td className="small muted">—</td>
                  <td className="r">
                    <button
                      className="btn btn-sm"
                      type="button"
                      aria-disabled={busy.hand ? "true" : undefined}
                      onClick={() => {
                        if (!busy.hand) {
                          void add();
                        }
                      }}
                    >
                      Add
                    </button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          {errors.hand !== null && (
            <p className="small bad-fg oc-stk-msg" role="alert">
              {errors.hand}
            </p>
          )}
        </div>
      </div>
    </section>
  );
}
