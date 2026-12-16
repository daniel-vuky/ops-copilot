import { useMemo, useState, type DragEvent } from "react";
import { useSearchParams } from "react-router";
import { ApiError, errorText } from "../api/client";
import type { Project } from "../api/types";
import { useCveProjects } from "../cve/api";
import { useUser } from "../auth/UserContext";
import { parseSelection, useProject, useProjects } from "../projects/api";
import { ProjectEditor } from "../projects/ProjectEditor";
import { ProjectList } from "../projects/ProjectList";
import { StackSection } from "../projects/StackSection";

/**
 * Notice is a message for the editor of one project. The editor shows it
 * when it mounts and the page then drops it, so it is shown once. The page
 * also drops it when the selection moves to anything but that project, so
 * coming back to the project later does not show it again.
 */
type Notice = { id: number; text: string };

/**
 * cancelDrag keeps the browser from opening a file dropped next to the
 * stack's drop zone, which would leave the screen and lose unsaved edits.
 * Only file drags are cancelled, so dragging text into a field still works.
 */
function cancelDrag(e: DragEvent) {
  // types may be a DOMStringList in older browsers, so read it as an array.
  if (!Array.from(e.dataTransfer.types).includes("Files")) {
    return;
  }
  e.preventDefault();
}

/** StateCard is a card holding one centred message. */
function StateCard({ title, body }: { title: string; body?: string }) {
  return (
    <section className="glass" aria-label={title}>
      <div className="state">
        <p className="state-title">{title}</p>
        {body !== undefined && <p className="state-body">{body}</p>}
      </div>
    </section>
  );
}

/**
 * Projects is the Projects screen (UC-10, ADR 0012 §14): the project list
 * and the editor of the project chosen in ?project= ("new" for the
 * new-project form). Below the editor of an existing project other than
 * "Unassigned" sits its "Declared stack" section (UC-14, ADR 0016 §16), a
 * sibling of the form so nothing in it submits the project. Each row shows
 * its count of new CVE findings (ADR 0020 decision 19); when the counts
 * cannot be loaded the list is shown without them and a quiet line says so.
 */
export function Projects() {
  const { user } = useUser();
  const isAdmin = user.role === "admin";
  const [params, setParams] = useSearchParams();
  const selection = parseSelection(params.get("project"));
  const selectedId = selection.kind === "id" ? selection.id : null;
  const list = useProjects();
  const cveCounts = useCveProjects();
  const cveData = cveCounts.data;
  const newCves = useMemo(
    () => (cveData === undefined ? undefined : new Map(cveData.projects.map((c) => [c.project_id, c.new]))),
    [cveData],
  );
  const detail = useProject(selectedId ?? 0, selectedId !== null);
  const [notice, setNotice] = useState<Notice | null>(null);
  // shownSelection is the ?project= value of the last render, so a change of
  // selection is seen during render, before any editor mounts.
  const current = params.get("project") ?? "";
  const [shownSelection, setShownSelection] = useState(current);
  if (current !== shownSelection) {
    setShownSelection(current);
    if (notice !== null && selectedId !== notice.id) {
      setNotice(null);
    }
  }

  function onCreated(project: Project) {
    setNotice({ id: project.id, text: "Project created." });
    setParams({ project: String(project.id) });
  }

  let editor;
  if (selection.kind === "none") {
    editor = (
      <StateCard
        title="No project chosen"
        body="Choose a project to edit it, or create one with New project."
      />
    );
  } else if (selection.kind === "invalid") {
    editor = <StateCard title="Project not found" />;
  } else if (selection.kind === "new") {
    editor = <ProjectEditor key="new" project={null} isAdmin={isAdmin} onCreated={onCreated} />;
  } else if (detail.error instanceof ApiError && detail.error.status === 404) {
    editor = <StateCard title="Project not found" />;
  } else if (detail.isSuccess && detail.isFetchedAfterMount) {
    // The form starts from its project once and then follows only its own
    // saves, so it waits for an answer fetched now rather than a cached one;
    // a failed refetch shows the error, not the cached project.
    editor = (
      <>
        <ProjectEditor
          key={selection.id}
          project={detail.data}
          isAdmin={isAdmin}
          notice={notice?.id === selection.id ? notice.text : null}
          onNoticeShown={() => setNotice(null)}
          onCreated={onCreated}
        />
        {!detail.data.builtin && <StackSection key={`stack-${selection.id}`} projectId={selection.id} />}
      </>
    );
  } else if (detail.error !== null) {
    editor = (
      <section className="glass" aria-label="Could not load the project">
        <div className="state" role="alert">
          <p className="state-title">Could not load the project</p>
          <p className="state-body">{errorText(detail.error)}</p>
          <button className="btn" type="button" onClick={() => void detail.refetch()}>
            Retry
          </button>
        </div>
      </section>
    );
  } else {
    editor = (
      <section className="glass" aria-busy="true" aria-label="Loading the project">
        <div className="card-b oc-pj-skel">
          <span className="sr">Loading the project…</span>
          <span className="skel oc-skel-line" />
          <span className="skel oc-skel-line" />
        </div>
      </section>
    );
  }

  return (
    <div className="cols-1-2">
      <ProjectList
        projects={list.data?.projects}
        loadError={list.error === null ? null : errorText(list.error)}
        onRetry={() => void list.refetch()}
        selectedId={selectedId}
        onNew={() => setParams({ project: "new" })}
        newCves={newCves}
        newCvesFailed={cveCounts.isError && cveData === undefined}
      />
      <div className="stack" onDragOver={cancelDrag} onDrop={cancelDrag}>
        {editor}
      </div>
    </div>
  );
}
