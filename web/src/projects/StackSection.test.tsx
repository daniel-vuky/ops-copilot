import { QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { describe, expect, it } from "vitest";
import type { Stack, StackFile, StackPackage } from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { json, mockFetch, never, testMe } from "../test/fetch";
import { StackSection } from "./StackSection";
import { stackQueryKey } from "./stackApi";

/** file builds a stack file with sensible defaults. */
function file(over: Partial<StackFile> = {}): StackFile {
  return {
    id: 7,
    name: "composer.lock",
    ecosystem: "Packagist",
    package_count: 389,
    guessed: false,
    uploaded_at: "2026-11-25T09:00:00Z",
    ...over,
  };
}

/** pkg builds a hand entry with sensible defaults. */
function pkg(over: Partial<StackPackage> = {}): StackPackage {
  return {
    id: 9,
    ecosystem: "Packagist",
    name: "magento/product-community-edition",
    version: "2.4.6",
    scanned: true,
    ...over,
  };
}

/** designStack is the stack design/ui/Projects.dc.html shows. */
const designStack: Stack = {
  package_count: 412,
  display_tz: "Asia/Ho_Chi_Minh",
  files: [
    file(),
    file({
      id: 8,
      name: "package.json",
      ecosystem: "npm",
      package_count: 20,
      guessed: true,
      // 25 Nov in UTC, 26 Nov in Asia/Ho_Chi_Minh.
      uploaded_at: "2026-11-25T18:30:00Z",
    }),
  ],
  packages: [
    pkg(),
    pkg({ id: 10, ecosystem: "Other", name: "nginx", version: "1.24.0", scanned: false }),
    pkg({ id: 11, ecosystem: "Other", name: "php", version: "8.2.12", scanned: false }),
  ],
};

/** emptyStack is a stack with nothing declared. */
const emptyStack: Stack = { package_count: 0, display_tz: "UTC", files: [], packages: [] };

/** A recorded request: method, URL and the raw body. */
type Sent = { method: string; url: string; body: BodyInit | null | undefined };

/** Handler answers one request from its raw body. */
type Handler = (body: BodyInit | null | undefined) => Response | Promise<Response>;

/** serve stubs fetch: routes keyed "METHOD /path" answer; GET of project 2's stack answers initial. */
function serve(initial: Stack, routes: Record<string, Handler> = {}) {
  const sent: Sent[] = [];
  mockFetch((url, init) => {
    const method = (init.method ?? "GET").toUpperCase();
    sent.push({ method, url, body: init.body });
    const route = routes[`${method} ${url}`];
    if (route) {
      return route(init.body);
    }
    if (method === "GET" && url === "/api/projects/2/stack") {
      return json(200, initial);
    }
    return json(404, { error: { code: "not_found", message: "not found" } });
  });
  return sent;
}

/** writes are the state-changing requests among sent. */
function writes(sent: Sent[]) {
  return sent.filter((s) => s.method !== "GET");
}

/** errorBody builds an /api error envelope. */
function errorBody(status: number, code: string, message: string) {
  return json(status, { error: { code, message } });
}

/** renderSection renders the section of project 2, in a memory router for its links. */
function renderSection() {
  queryClient.setQueryData(meQueryKey, testMe);
  const router = createMemoryRouter([{ path: "/projects", element: <StackSection projectId={2} /> }], {
    initialEntries: ["/projects?project=2"],
  });
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

/** section waits for the loaded section and returns it. */
async function section() {
  return screen.findByRole("region", { name: /^Declared stack · \d+ packages?$/ });
}

/** uploadInput is the section's file input. */
function uploadInput() {
  return screen.getByLabelText(/Upload a lockfile or manifest/) as HTMLInputElement;
}

/** addRow is the hand-entry table's add row. */
function addRow() {
  return screen.getByRole("button", { name: "Add" }).closest("tr") as HTMLElement;
}

describe("StackSection", () => {
  it("shows the count, the files and the hand entries", async () => {
    serve(designStack);
    renderSection();

    const card = await section();
    const heading = within(card).getByRole("heading", { level: 2 });
    expect(heading).toHaveTextContent("Declared stack · 412 packages");
    expect(within(heading).getByText("412")).toHaveClass("mono");
    expect(within(card).getByRole("link", { name: "See findings" })).toBeInTheDocument();

    expect(within(card).getByRole("heading", { name: "From files" })).toBeInTheDocument();
    const input = uploadInput();
    expect(input).toHaveAttribute("type", "file");
    expect(input).toHaveAttribute("accept", ".lock,.json,.yaml,.mod,.txt");
    expect(input.closest("label")).toHaveTextContent(
      "Upload a lockfile or manifest" +
        "composer.lock, composer.json, package-lock.json, package.json, pnpm-lock.yaml, yarn.lock, go.mod, requirements.txt. A new upload of the same file replaces the old one.",
    );

    const items = within(card).getAllByRole("listitem");
    expect(items).toHaveLength(2);
    expect(within(items[0]).getByText("composer.lock")).toHaveClass("tag");
    expect(items[0]).toHaveTextContent("389 packages · Packagist");
    expect(items[0]).toHaveTextContent("25 Nov 2026");
    expect(items[0]).not.toHaveTextContent(/guessed/);
    expect(within(items[0]).getByRole("button", { name: "Remove composer.lock" })).toHaveAttribute(
      "type",
      "button",
    );
    expect(items[1]).toHaveTextContent("20 packages · npm");
    expect(items[1]).toHaveTextContent("26 Nov 2026");

    expect(within(card).getByRole("heading", { name: "Entered by hand · 3" })).toBeInTheDocument();
    const table = within(card).getByRole("table");
    const headers = within(table).getAllByRole("columnheader").map((h) => h.textContent);
    expect(headers).toEqual(["Ecosystem", "Package", "Version", "Scanned", "Actions"]);
    const rows = within(table).getAllByRole("row").slice(1);
    expect(rows).toHaveLength(4);
    expect(rows[0]).toHaveTextContent("Packagistmagento/product-community-edition2.4.6Yes");
    expect(
      within(rows[0]).getByRole("button", { name: "Remove magento/product-community-edition 2.4.6" }),
    ).toBeInTheDocument();
    expect(rows[3]).toBe(addRow());
  });

  it("links See findings to the project's CVE page in the header", async () => {
    serve(designStack);
    renderSection();

    const card = await section();
    const link = within(card).getByRole("link", { name: "See findings" });
    expect(link).toHaveAttribute("href", "/cve/projects/2");
    expect(link.closest(".card-h")).not.toBeNull();
  });

  it("links See findings while the stack loads", () => {
    serve(designStack, { "GET /api/projects/2/stack": () => never() });
    renderSection();

    const card = screen.getByRole("region", { name: "Declared stack" });
    expect(within(card).getByRole("link", { name: "See findings" })).toHaveAttribute("href", "/cve/projects/2");
  });

  it("shows Not scanned as a tag for an Other entry", async () => {
    serve(designStack);
    renderSection();

    const card = await section();
    const row = within(card).getByRole("cell", { name: "nginx" }).closest("tr") as HTMLElement;
    expect(row).toHaveTextContent("Other");
    expect(within(row).getByText("Not scanned")).toHaveClass("tag");
    expect(row).not.toHaveTextContent("Yes");
  });

  it("shows the guessed warning of a manifest, and the one of requirements.txt", async () => {
    serve({
      ...designStack,
      files: [
        file({ id: 8, name: "package.json", ecosystem: "npm", guessed: true }),
        file({ id: 9, name: "requirements.txt", ecosystem: "PyPI", guessed: true }),
      ],
    });
    renderSection();

    const items = within(await section()).getAllByRole("listitem");
    const npm = within(items[0]).getByText(/ranges, so versions are guessed/);
    expect(npm).toHaveTextContent(
      /^ranges, so versions are guessed\. Upload the lockfile for exact results\.$/,
    );
    expect(npm).toHaveClass("warn-fg");
    expect(within(items[1]).getByText(/ranges, so versions are guessed/)).toHaveTextContent(
      /^ranges, so versions are guessed\. Pin versions with == for exact results\.$/,
    );
  });

  it("shows names as text, never as markup", async () => {
    serve({
      ...emptyStack,
      package_count: 1,
      packages: [pkg({ ecosystem: "Other", name: "<b>x</b>", version: "<i>1</i>", scanned: false })],
    });
    renderSection();

    const card = await section();
    expect(within(card).getByText("<b>x</b>")).toBeInTheDocument();
    expect(card.querySelector("b, i")).toBeNull();
  });

  it("uploads the chosen file as FormData part file, then shows the stack it answers", async () => {
    const after: Stack = {
      ...emptyStack,
      package_count: 11,
      files: [file({ id: 3, name: "package-lock.json", ecosystem: "npm", package_count: 11 })],
    };
    const sent = serve(emptyStack, { "POST /api/projects/2/stack/files": () => json(200, after) });
    renderSection();
    await section();

    const user = userEvent.setup();
    await user.upload(uploadInput(), new File(["{}"], "package-lock.json"));

    expect(
      await screen.findByRole("region", { name: "Declared stack · 11 packages" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("listitem")).toHaveTextContent("package-lock.json11 packages · npm");
    const [w] = writes(sent);
    expect(w).toMatchObject({ method: "POST", url: "/api/projects/2/stack/files" });
    expect(w.body).toBeInstanceOf(FormData);
    expect(((w.body as FormData).get("file") as File).name).toBe("package-lock.json");
    expect(writes(sent)).toHaveLength(1);
  });

  it.each([
    [415, "unsupported_type", "only composer.lock, … can be uploaded"],
    [503, "busy", "busy, try again"],
  ])("shows a %i refusal of an upload next to the upload label", async (status, code, message) => {
    serve(designStack, {
      "POST /api/projects/2/stack/files": () => errorBody(status, code, message),
    });
    renderSection();
    await section();

    await userEvent.setup().upload(uploadInput(), new File(["x"], "go.mod"));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(message);
    expect(uploadInput().closest("label")?.nextElementSibling).toBe(alert);
    // The old stack is still shown.
    expect(screen.getAllByRole("listitem")).toHaveLength(2);
  });

  it("removes a file with DELETE on its route", async () => {
    const after: Stack = { ...designStack, package_count: 23, files: [designStack.files[1]] };
    const sent = serve(designStack, {
      "DELETE /api/projects/2/stack/files/7": () => json(200, after),
    });
    renderSection();
    const card = await section();

    await userEvent.setup().click(within(card).getByRole("button", { name: "Remove composer.lock" }));

    await waitFor(() => expect(within(card).getAllByRole("listitem")).toHaveLength(1));
    expect(within(card).getByRole("heading", { level: 2 })).toHaveTextContent("23 packages");
    expect(writes(sent).map((s) => `${s.method} ${s.url}`)).toEqual([
      "DELETE /api/projects/2/stack/files/7",
    ]);
  });

  it("removes a hand entry with DELETE on its route", async () => {
    const after: Stack = { ...designStack, package_count: 411, packages: designStack.packages.slice(0, 2) };
    const sent = serve(designStack, {
      "DELETE /api/projects/2/stack/packages/11": () => json(200, after),
    });
    renderSection();
    const card = await section();

    await userEvent.setup().click(within(card).getByRole("button", { name: "Remove php 8.2.12" }));

    expect(await within(card).findByRole("heading", { name: "Entered by hand · 2" })).toBeInTheDocument();
    expect(within(card).queryByRole("cell", { name: "php" })).toBeNull();
    expect(writes(sent).map((s) => `${s.method} ${s.url}`)).toEqual([
      "DELETE /api/projects/2/stack/packages/11",
    ]);
  });

  it("adds a hand entry as JSON and clears the inputs once it is stored", async () => {
    const added = pkg({ id: 12, ecosystem: "Other", name: "redis", version: "7.2", scanned: false });
    const after: Stack = { ...emptyStack, package_count: 1, packages: [added] };
    const sent = serve(emptyStack, {
      "POST /api/projects/2/stack/packages": () => json(201, after),
    });
    renderSection();
    await section();

    const user = userEvent.setup();
    const row = addRow();
    const ecosystem = within(row).getByRole("combobox", { name: "Ecosystem" });
    expect(within(ecosystem).getAllByRole("option").map((o) => o.textContent)).toEqual([
      "npm",
      "Packagist",
      "Go",
      "PyPI",
      "Other (not scanned)",
    ]);
    await user.selectOptions(ecosystem, "Other (not scanned)");
    await user.type(within(row).getByRole("textbox", { name: "Package name" }), "redis");
    await user.type(within(row).getByRole("textbox", { name: "Version" }), "7.2");
    await user.click(within(row).getByRole("button", { name: "Add" }));

    expect(await screen.findByRole("cell", { name: "redis" })).toBeInTheDocument();
    expect(writes(sent)).toHaveLength(1);
    expect(writes(sent)[0]).toMatchObject({ method: "POST", url: "/api/projects/2/stack/packages" });
    expect(JSON.parse(writes(sent)[0].body as string)).toEqual({
      ecosystem: "Other",
      name: "redis",
      version: "7.2",
    });
    const next = addRow();
    expect(within(next).getByRole("textbox", { name: "Package name" })).toHaveValue("");
    expect(within(next).getByRole("textbox", { name: "Version" })).toHaveValue("");
  });

  it("adds a hand entry when Enter is pressed in the add row", async () => {
    const after: Stack = {
      ...emptyStack,
      package_count: 1,
      packages: [pkg({ id: 12, ecosystem: "npm", name: "react", version: "18.2.0" })],
    };
    const sent = serve(emptyStack, {
      "POST /api/projects/2/stack/packages": () => json(201, after),
    });
    renderSection();
    await section();

    const user = userEvent.setup();
    await user.type(within(addRow()).getByRole("textbox", { name: "Package name" }), "react");
    await user.type(within(addRow()).getByRole("textbox", { name: "Version" }), "18.2.0{Enter}");

    expect(await screen.findByRole("cell", { name: "react" })).toBeInTheDocument();
    expect(writes(sent)).toHaveLength(1);
    expect(JSON.parse(writes(sent)[0].body as string)).toEqual({
      ecosystem: "npm",
      name: "react",
      version: "18.2.0",
    });
  });

  it("keeps what was typed and shows a refusal next to the add row", async () => {
    serve(emptyStack, {
      "POST /api/projects/2/stack/packages": () =>
        errorBody(409, "duplicate", "this package is already in the stack"),
    });
    renderSection();
    await section();

    const user = userEvent.setup();
    await user.type(within(addRow()).getByRole("textbox", { name: "Package name" }), "react");
    await user.type(within(addRow()).getByRole("textbox", { name: "Version" }), "18.2.0");
    await user.click(screen.getByRole("button", { name: "Add" }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("this package is already in the stack");
    expect(screen.getByRole("table").closest("div")?.nextElementSibling).toBe(alert);
    expect(within(addRow()).getByRole("textbox", { name: "Package name" })).toHaveValue("react");
  });

  it("shows a 503 busy of an add as the server's message", async () => {
    serve(emptyStack, {
      "POST /api/projects/2/stack/packages": () => errorBody(503, "busy", "busy, try again"),
    });
    renderSection();
    await section();

    const user = userEvent.setup();
    await user.type(within(addRow()).getByRole("textbox", { name: "Package name" }), "x");
    await user.type(within(addRow()).getByRole("textbox", { name: "Version" }), "1{Enter}");

    expect(await screen.findByRole("alert")).toHaveTextContent("busy, try again");
  });

  it("shows a load error with Retry", async () => {
    let fail = true;
    serve(emptyStack, {
      "GET /api/projects/2/stack": () =>
        fail ? errorBody(400, "bad_request", "the stack could not be read") : json(200, designStack),
    });
    renderSection();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load the declared stack");
    expect(alert).toHaveTextContent("the stack could not be read");
    fail = false;
    await userEvent.setup().click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await section()).toHaveAccessibleName("Declared stack · 412 packages");
  });

  it("says 1 package, not 1 packages", async () => {
    serve({ ...emptyStack, package_count: 1, packages: [pkg()] });
    renderSection();

    expect(await section()).toHaveAccessibleName("Declared stack · 1 package");
  });

  it("uploads one dropped file", async () => {
    const after: Stack = {
      ...emptyStack,
      package_count: 7,
      files: [file({ id: 4, name: "go.mod", ecosystem: "Go", package_count: 7 })],
    };
    const sent = serve(emptyStack, { "POST /api/projects/2/stack/files": () => json(200, after) });
    renderSection();
    await section();

    const zone = uploadInput().closest("label") as HTMLElement;
    fireEvent.drop(zone, { dataTransfer: { files: [new File(["module x"], "go.mod")], types: ["Files"] } });

    expect(await screen.findByRole("listitem")).toHaveTextContent("go.mod7 packages · Go");
    expect(writes(sent)).toHaveLength(1);
    expect(((writes(sent)[0].body as FormData).get("file") as File).name).toBe("go.mod");
  });

  it("refuses a drop of several files and sends nothing", async () => {
    const sent = serve(emptyStack);
    renderSection();
    await section();

    const zone = uploadInput().closest("label") as HTMLElement;
    fireEvent.drop(zone, {
      dataTransfer: { files: [new File(["{}"], "package.json"), new File(["x"], "go.mod")] },
    });

    expect(await screen.findByRole("alert")).toHaveTextContent(/^Drop one file at a time\.$/);
    expect(zone.nextElementSibling).toBe(screen.getByRole("alert"));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(writes(sent)).toHaveLength(0);
  });

  it("highlights the zone while a file is dragged over it, children included", async () => {
    serve(emptyStack);
    renderSection();
    await section();
    const zone = uploadInput().closest("label") as HTMLElement;
    const child = within(zone).getByText("Upload a lockfile or manifest");

    expect(fireEvent.dragOver(zone, { dataTransfer: { files: [] } })).toBe(false);
    expect(zone).toHaveClass("oc-drop-over");
    fireEvent(zone, new MouseEvent("dragleave", { bubbles: true, relatedTarget: child }));
    expect(zone).toHaveClass("oc-drop-over");
    fireEvent(zone, new MouseEvent("dragleave", { bubbles: true, relatedTarget: document.body }));
    expect(zone).not.toHaveClass("oc-drop-over");

    fireEvent.dragOver(zone, { dataTransfer: { files: [] } });
    fireEvent.drop(zone, { dataTransfer: { files: [] } });
    expect(zone).not.toHaveClass("oc-drop-over");
  });

  it("reloads the stack when a write answers 404", async () => {
    let gets = 0;
    const after: Stack = { ...designStack, package_count: 23, files: [designStack.files[1]] };
    const sent = serve(designStack, {
      "GET /api/projects/2/stack": () => {
        gets += 1;
        return json(200, gets === 1 ? designStack : after);
      },
      "DELETE /api/projects/2/stack/files/7": () => errorBody(404, "not_found", "not found"),
    });
    renderSection();
    const card = await section();

    await userEvent.setup().click(within(card).getByRole("button", { name: "Remove composer.lock" }));

    expect(await within(card).findByRole("alert")).toHaveTextContent("not found");
    await waitFor(() => expect(within(card).getAllByRole("listitem")).toHaveLength(1));
    expect(sent.filter((s) => s.method === "GET")).toHaveLength(2);
  });

  it("sends one add for two clicks in the same tick", async () => {
    const sent = serve(emptyStack, { "POST /api/projects/2/stack/packages": () => never() });
    renderSection();
    await section();

    const user = userEvent.setup();
    await user.type(within(addRow()).getByRole("textbox", { name: "Package name" }), "react");
    await user.type(within(addRow()).getByRole("textbox", { name: "Version" }), "18.2.0");
    const add = screen.getByRole("button", { name: "Add" });
    act(() => {
      add.click();
      add.click();
    });

    await waitFor(() => expect(writes(sent)).toHaveLength(1));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(writes(sent)).toHaveLength(1);
  });

  it("keeps the add row read-only and its buttons focusable while an add is in flight", async () => {
    const sent = serve(designStack, { "POST /api/projects/2/stack/packages": () => never() });
    renderSection();
    const card = await section();

    const user = userEvent.setup();
    const nameInput = within(addRow()).getByRole("textbox", { name: "Package name" });
    await user.type(nameInput, "react");
    await user.type(within(addRow()).getByRole("textbox", { name: "Version" }), "18.2.0");
    const add = screen.getByRole("button", { name: "Add" });
    await user.click(add);

    await waitFor(() => expect(add).toHaveAttribute("aria-disabled", "true"));
    expect(add).not.toBeDisabled();
    expect(add).toHaveFocus();
    expect(nameInput).toHaveAttribute("readonly");
    const remove = within(card).getByRole("button", { name: "Remove php 8.2.12" });
    expect(remove).toHaveAttribute("aria-disabled", "true");
    await user.click(remove);
    expect(writes(sent)).toHaveLength(1);
  });

  it("keeps focus on Remove when the removal is refused", async () => {
    serve(designStack, {
      "DELETE /api/projects/2/stack/packages/11": () => errorBody(503, "busy", "busy, try again"),
    });
    renderSection();
    const card = await section();

    const remove = within(card).getByRole("button", { name: "Remove php 8.2.12" });
    await userEvent.setup().click(remove);

    expect(await within(card).findByRole("alert")).toHaveTextContent("busy, try again");
    expect(remove).not.toHaveAttribute("aria-disabled");
    expect(remove).toHaveFocus();
  });

  it("moves focus to the block's heading after a removal", async () => {
    const afterFile: Stack = { ...designStack, package_count: 23, files: [designStack.files[1]] };
    const afterPkg: Stack = { ...afterFile, packages: designStack.packages.slice(0, 2) };
    serve(designStack, {
      "DELETE /api/projects/2/stack/files/7": () => json(200, afterFile),
      "DELETE /api/projects/2/stack/packages/11": () => json(200, afterPkg),
    });
    renderSection();
    const card = await section();
    const user = userEvent.setup();

    await user.click(within(card).getByRole("button", { name: "Remove composer.lock" }));
    await waitFor(() =>
      expect(within(card).getByRole("heading", { name: "From files" })).toHaveFocus(),
    );

    await user.click(within(card).getByRole("button", { name: "Remove php 8.2.12" }));
    await waitFor(() =>
      expect(within(card).getByRole("heading", { name: /^Entered by hand/ })).toHaveFocus(),
    );
  });

  it("does not add on an Enter that ends an IME composition", async () => {
    const sent = serve(emptyStack);
    renderSection();
    await section();

    const version = within(addRow()).getByRole("textbox", { name: "Version" });
    fireEvent.keyDown(version, { key: "Enter", isComposing: true });

    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(writes(sent)).toHaveLength(0);
  });

  it("shows the write's answer, not an older load still in flight", async () => {
    let gets = 0;
    let answerOld: (r: Response) => void = () => {};
    const after: Stack = {
      ...emptyStack,
      package_count: 1,
      packages: [pkg({ id: 12, ecosystem: "npm", name: "react", version: "18.2.0" })],
    };
    serve(emptyStack, {
      "GET /api/projects/2/stack": () => {
        gets += 1;
        if (gets === 1) {
          return json(200, emptyStack);
        }
        return new Promise<Response>((resolve) => {
          answerOld = resolve;
        });
      },
      "POST /api/projects/2/stack/packages": () => json(201, after),
    });
    renderSection();
    await section();
    act(() => {
      void queryClient.invalidateQueries({ queryKey: stackQueryKey(2) });
    });
    await waitFor(() => expect(gets).toBe(2));

    const user = userEvent.setup();
    await user.type(within(addRow()).getByRole("textbox", { name: "Package name" }), "react");
    await user.type(within(addRow()).getByRole("textbox", { name: "Version" }), "18.2.0{Enter}");
    expect(await screen.findByRole("cell", { name: "react" })).toBeInTheDocument();

    await act(async () => {
      answerOld(json(200, emptyStack));
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(screen.getByRole("cell", { name: "react" })).toBeInTheDocument();
  });
});
