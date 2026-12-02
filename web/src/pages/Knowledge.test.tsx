import { QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DocumentJSON, DocumentsResponse, Me, SearchHit, SearchResponse } from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { UserProvider } from "../auth/UserContext";
import { pollInterval, pollMs } from "../knowledge/api";
import { json, mockFetch, never, noContent, testMe } from "../test/fetch";
import { Knowledge } from "./Knowledge";

const MB = 1 << 20;

/** doc builds a document row with sensible defaults. */
function doc(over: Partial<DocumentJSON> = {}): DocumentJSON {
  return {
    id: 14,
    name: "Payment gateway runbook.md",
    type: "markdown",
    size_bytes: 18 * 1024,
    state: "indexed",
    chunk_count: 12,
    uploaded_at: "2026-11-27T03:00:00Z",
    uploaded_by: "khoa@example.test",
    uploaded_by_name: "Khoa Le",
    ...over,
  };
}

/** list builds a GET /api/documents answer. */
function list(documents: DocumentJSON[], over: Partial<DocumentsResponse> = {}): DocumentsResponse {
  return {
    documents,
    usage: { used_bytes: 74 * MB, limit_bytes: 200 * MB, max_file_bytes: 20 * MB },
    display_tz: "UTC",
    ...over,
  };
}

/** A recorded request with its body. */
type Sent = { method: string; url: string; headers: Headers; body: unknown };

/** Handler answers one request by method and path. */
type Handler = (init: RequestInit) => Response | Promise<Response>;

/**
 * serve stubs fetch: GET /api/documents answers from getList (called each
 * time), other requests from routes keyed "METHOD /path". Unknown requests
 * answer 404. It returns every request with its body.
 */
function serve(getList: () => Response | Promise<Response>, routes: Record<string, Handler> = {}) {
  const sent: Sent[] = [];
  mockFetch((url, init) => {
    const method = (init.method ?? "GET").toUpperCase();
    sent.push({ method, url, headers: new Headers(init.headers), body: init.body });
    if (method === "GET" && url === "/api/documents") {
      return getList();
    }
    const route = routes[`${method} ${url}`];
    if (route) {
      return route(init);
    }
    return json(404, { error: { code: "not_found", message: "not found" } });
  });
  return sent;
}

/** writes are the state-changing requests among sent. */
function writes(sent: Sent[]): Sent[] {
  return sent.filter((s) => s.method !== "GET");
}

/** gets counts the list fetches among sent. */
function gets(sent: Sent[]): number {
  return sent.filter((s) => s.method === "GET").length;
}

/** deferred is a response the test sends when it chooses. */
function deferred() {
  let resolve!: (res: Response) => void;
  const promise = new Promise<Response>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

/** errorBody builds an /api error envelope response with a server message. */
function errorBody(status: number, code: string, message: string): Response {
  return json(status, { error: { code, message } });
}

/** file builds a File of size bytes. */
function file(name: string, size = 10): File {
  const f = new File(["x"], name);
  Object.defineProperty(f, "size", { value: size });
  return f;
}

/**
 * renderKnowledge renders the screen at path for the signed-in person user,
 * in a memory router (the search card reads and sets ?q=).
 */
function renderKnowledge(path = "/knowledge", user: Me = testMe) {
  queryClient.setQueryData(meQueryKey, user);
  const router = createMemoryRouter([{ path: "/knowledge", element: <Knowledge /> }], {
    initialEntries: [path],
  });
  return {
    router,
    ...render(
      <QueryClientProvider client={queryClient}>
        <UserProvider value={{ user, signOut: async () => {} }}>
          <RouterProvider router={router} />
        </UserProvider>
      </QueryClientProvider>,
    ),
  };
}

/** The upload input inside the drop label. */
function uploadInput(): HTMLInputElement {
  return screen.getByLabelText(/Drop files here or choose files/) as HTMLInputElement;
}

/** The drop zone label. */
function dropZone(): HTMLElement {
  return uploadInput().closest("label") as HTMLElement;
}

/** The status line shared by uploads, replaces and deletes. */
function status(): HTMLElement {
  return within(screen.getByRole("region", { name: "Add documents" })).getByRole("status");
}

/** The "Use from Claude" panel. */
function claudePanel(): HTMLElement {
  return screen.getByRole("region", { name: "Use from Claude" });
}

/** command is the claude mcp add command for testMe's PUBLIC_URL. */
const command = "claude mcp add --transport http ops-copilot https://ops.example.test/mcp";

/** The row of the table that shows name. */
function row(name: string): HTMLElement {
  return screen.getByText(name, { selector: "td *" }).closest("tr") as HTMLElement;
}

/** The FormData file part of a sent request. */
function sentFile(s: Sent): File {
  expect(s.body).toBeInstanceOf(FormData);
  return (s.body as FormData).get("file") as File;
}

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("Knowledge list", () => {
  it("shows the documents, usage and limits", async () => {
    serve(() =>
      json(
        200,
        list([
          doc(),
          doc({
            id: 7,
            name: "Incident postmortem.pdf",
            type: "pdf",
            size_bytes: Math.round(1.4 * MB),
            state: "extracting",
            uploaded_at: "2026-09-02T03:00:00Z",
            uploaded_by_name: "Linh Pham",
          }),
          doc({ id: 31, name: "Checkout.drawio", type: "drawio", size_bytes: 240 * 1024, state: "no_text" }),
          doc({ id: 52, name: "Checklist.docx", type: "docx", state: "failed", failure_reason: "cannot be parsed" }),
        ]),
      ),
    );
    renderKnowledge();

    await screen.findByText("Payment gateway runbook.md");
    const r = within(screen.getByRole("table")).getAllByRole("row");
    expect(r).toHaveLength(5);
    const first = row("Payment gateway runbook.md");
    expect(within(first).getByRole("link", { name: "Payment gateway runbook.md" })).toHaveAttribute(
      "href",
      "/knowledge/documents/14",
    );
    expect(within(first).getByText("doc 14")).toBeInTheDocument();
    expect(within(first).getByText("Markdown")).toHaveClass("tag");
    expect(within(first).getByText("18 KB")).toBeInTheDocument();
    expect(within(first).getByText("Indexed")).toHaveClass("pill", "p-success");
    expect(within(first).getByText("27 Nov 2026")).toBeInTheDocument();
    expect(within(first).getByText("Khoa Le")).toBeInTheDocument();

    const pdf = row("Incident postmortem.pdf");
    expect(within(pdf).getByText("PDF")).toBeInTheDocument();
    expect(within(pdf).getByText("1.4 MB")).toBeInTheDocument();
    expect(within(pdf).getByText("Extracting")).toHaveClass("pill", "p-info");
    expect(within(pdf).getByText("02 Sep 2026")).toBeInTheDocument();
    expect(within(row("Checkout.drawio")).getByText("draw.io")).toBeInTheDocument();
    expect(within(row("Checkout.drawio")).getByText("No text")).toHaveClass("pill", "p-warning");
    expect(within(row("Checklist.docx")).getByText("DOCX")).toBeInTheDocument();

    expect(screen.getByRole("heading", { name: "Documents · 4" })).toBeInTheDocument();
    expect(screen.getByText(/MB of/).textContent).toBe("74 MB of 200 MB used");
    expect(screen.getByText(/up to/).textContent).toContain("up to 20 MB each");
  });

  it("shows a failed document's reason as visible text", async () => {
    serve(() =>
      json(200, list([doc({ state: "failed", failure_reason: "took longer than 60 s" })])),
    );
    renderKnowledge();

    const failed = await screen.findByText("Failed", { selector: ".pill" });
    expect(failed).toHaveClass("p-danger");
    const reason = within(row("Payment gateway runbook.md")).getByText("took longer than 60 s");
    expect(reason).toBeVisible();
    expect(reason).toHaveClass("small", "muted");
  });

  it("shows the chunk count of indexed documents and the indexing state", async () => {
    serve(() =>
      json(
        200,
        list([
          doc(),
          doc({ id: 7, name: "Incident postmortem.pdf", type: "pdf", state: "extracted", chunk_count: 0 }),
          doc({ id: 31, name: "Checkout.drawio", type: "drawio", state: "no_text", chunk_count: 0 }),
        ]),
      ),
    );
    renderKnowledge();

    await screen.findByText("Payment gateway runbook.md");
    const headers = within(screen.getByRole("table")).getAllByRole("columnheader");
    expect(headers.map((h) => h.textContent)).toEqual([
      "Name",
      "Type",
      "Size",
      "Chunks",
      "State",
      "Uploaded",
      "Actions",
    ]);
    const cells = (name: string) => within(row(name)).getAllByRole("cell");
    expect(cells("Payment gateway runbook.md")[3]).toHaveTextContent(/^12$/);
    expect(cells("Payment gateway runbook.md")[3]).toHaveClass("r", "mono");
    expect(within(row("Payment gateway runbook.md")).getByText("Indexed")).toHaveClass(
      "pill",
      "p-success",
    );
    expect(cells("Incident postmortem.pdf")[3]).toHaveTextContent(/^—$/);
    expect(within(row("Incident postmortem.pdf")).getByText("Indexing")).toHaveClass(
      "pill",
      "p-info",
    );
    expect(cells("Checkout.drawio")[3]).toHaveTextContent(/^—$/);
  });

  it("shows the upload day in the display zone", async () => {
    serve(() =>
      json(
        200,
        list([doc({ uploaded_at: "2026-11-29T18:30:00Z" })], { display_tz: "Asia/Ho_Chi_Minh" }),
      ),
    );
    renderKnowledge();

    expect(await screen.findByText("30 Nov 2026")).toBeInTheDocument();
    expect(screen.queryByText("29 Nov 2026")).toBeNull();
  });

  it("shows skeleton rows while loading", () => {
    serve(() => never());
    const { container } = renderKnowledge();

    expect(container.querySelectorAll(".skel").length).toBeGreaterThan(0);
    expect(screen.getByText("Loading documents…")).toHaveClass("sr");
    expect(screen.queryByText("No documents yet")).toBeNull();
  });

  it("says when the library is empty", async () => {
    serve(() => json(200, list([], { usage: { used_bytes: 0, limit_bytes: 200 * MB, max_file_bytes: 20 * MB } })));
    const { container } = renderKnowledge();

    expect(await screen.findByText("No documents yet")).toBeInTheDocument();
    expect(container.querySelector(".skel")).toBeNull();
    expect(screen.getByText(/MB of/).textContent).toBe("0 MB of 200 MB used");
  });

  it("says when the list cannot be loaded, and retries", async () => {
    let fail = true;
    serve(() =>
      fail ? errorBody(500, "internal", "something broke") : json(200, list([doc()])),
    );
    renderKnowledge();
    const user = userEvent.setup();

    expect(await screen.findByText("Could not load the documents", {}, { timeout: 3000 })).toBeInTheDocument();
    fail = false;
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("Payment gateway runbook.md")).toBeInTheDocument();
  });

  it("renders names as text, never as HTML", async () => {
    serve(() => json(200, list([doc({ name: "<b>x</b>.md" })])));
    const { container } = renderKnowledge();

    expect(await screen.findByText("<b>x</b>.md")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "<b>x</b>.md" })).toHaveAttribute(
      "href",
      "/knowledge/documents/14",
    );
    expect(container.querySelector("b")).toBeNull();
    expect(screen.getByRole("button", { name: "Replace <b>x</b>.md" })).toBeInTheDocument();
  });
});

describe("Knowledge use from Claude", () => {
  it("shows Online, the claude mcp add command, the two tools and a link to Settings", () => {
    serve(never);
    renderKnowledge();

    const panel = claudePanel();
    expect(within(panel).getByText("Online")).toHaveClass("pill", "p-success");
    expect(within(panel).getByText(command, { selector: "pre" })).toHaveClass("code-block");
    expect(panel).toHaveTextContent(
      "They can search and read these documents with search_docs and get_doc, and nothing else.",
    );
    expect(within(panel).getByText("search_docs")).toHaveClass("mono");
    expect(within(panel).getByText("get_doc")).toHaveClass("mono");
    expect(
      within(panel).getByRole("link", { name: "Manage your connections and API keys" }),
    ).toHaveAttribute("href", "/settings");
  });

  it("builds the command from PUBLIC_URL and renders it as text", () => {
    serve(never);
    const { container } = renderKnowledge("/knowledge", {
      ...testMe,
      publicUrl: "https://<b>ops</b>.example.test:8443",
    });

    expect(
      within(claudePanel()).getByText(
        "claude mcp add --transport http ops-copilot https://<b>ops</b>.example.test:8443/mcp",
      ),
    ).toBeInTheDocument();
    expect(container.querySelector("b")).toBeNull();
  });

  it("copies the command and says so", async () => {
    const user = userEvent.setup();
    serve(never);
    renderKnowledge();

    const panel = claudePanel();
    expect(within(panel).getByRole("status")).toBeEmptyDOMElement();
    await user.click(within(panel).getByRole("button", { name: "Copy command" }));

    expect(await navigator.clipboard.readText()).toBe(command);
    expect(within(panel).getByRole("status")).toHaveTextContent("Copied.");
  });

  it("empties and refills the status on every click, so a second copy is announced", async () => {
    const user = userEvent.setup();
    serve(never);
    renderKnowledge();

    const panel = claudePanel();
    const copy = within(panel).getByRole("button", { name: "Copy command" });
    await user.click(copy);
    const first = within(panel).getByText("Copied.");

    await user.click(copy);
    const second = within(panel).getByText("Copied.");
    expect(second).not.toBe(first);
    expect(first).not.toBeInTheDocument();
  });

  it("selects the command when it cannot be copied", async () => {
    const user = userEvent.setup();
    serve(never);
    renderKnowledge();
    const writeText = vi
      .spyOn(navigator.clipboard, "writeText")
      .mockRejectedValue(new Error("denied (test)"));

    const panel = claudePanel();
    await user.click(within(panel).getByRole("button", { name: "Copy command" }));

    expect(writeText).toHaveBeenCalledWith(command);
    expect(within(panel).getByRole("status")).toHaveTextContent(
      "Could not copy. The command is selected: copy it with Ctrl+C or Cmd+C.",
    );
    expect(window.getSelection()?.toString()).toBe(command);
  });
});

describe("Knowledge tabs", () => {
  it("count and filter by state", async () => {
    serve(() =>
      json(
        200,
        list([
          doc({ id: 1, name: "a.md" }),
          doc({ id: 2, name: "b.pdf", state: "no_text" }),
          doc({ id: 3, name: "c.pdf", state: "failed", failure_reason: "cannot be parsed" }),
          doc({ id: 4, name: "d.pdf", state: "no_text" }),
        ]),
      ),
    );
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("a.md");

    const all = screen.getByRole("button", { name: "All" });
    const noText = screen.getByRole("button", { name: "No text 2" });
    const failed = screen.getByRole("button", { name: "Failed 1" });
    expect(all).toHaveAttribute("aria-pressed", "true");
    expect(noText).toHaveAttribute("aria-pressed", "false");
    expect(screen.getAllByRole("row")).toHaveLength(5);

    await user.click(noText);
    expect(noText).toHaveAttribute("aria-pressed", "true");
    expect(all).toHaveAttribute("aria-pressed", "false");
    expect(screen.queryByText("a.md")).toBeNull();
    expect(screen.getByText("b.pdf")).toBeInTheDocument();
    expect(screen.getByText("d.pdf")).toBeInTheDocument();
    expect(screen.queryByText("c.pdf")).toBeNull();

    await user.click(failed);
    expect(failed).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByText("c.pdf")).toBeInTheDocument();
    expect(screen.queryByText("b.pdf")).toBeNull();

    await user.click(all);
    expect(screen.getAllByRole("row")).toHaveLength(5);
  });

  it("says when a filter matches nothing", async () => {
    serve(() => json(200, list([doc()])));
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("Payment gateway runbook.md");

    await user.click(screen.getByRole("button", { name: "Failed 0" }));
    expect(screen.getByText("No failed documents")).toBeInTheDocument();
  });
});

describe("Knowledge upload", () => {
  it("posts each chosen file as FormData with the CSRF token, one after another", async () => {
    const first = deferred();
    const second = deferred();
    const answers = [first, second];
    const sent = serve(() => json(200, list([])), {
      "POST /api/documents": () => answers.shift()!.promise,
    });
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("No documents yet");

    await user.upload(uploadInput(), [file("a.md"), file("b.pdf")]);

    await waitFor(() => expect(writes(sent)).toHaveLength(1));
    const one = writes(sent)[0];
    expect(one.url).toBe("/api/documents");
    expect(one.headers.get("X-CSRF-Token")).toBe(testMe.csrfToken);
    expect(one.headers.has("Content-Type")).toBe(false);
    expect(sentFile(one).name).toBe("a.md");
    expect(uploadInput().value).toBe("");
    expect(status()).toHaveTextContent("Uploading a.md (1 of 2)");
    expect(status()).toHaveAttribute("aria-atomic", "false");

    // The second file waits for the first answer.
    await act(async () => {
      await Promise.resolve();
    });
    expect(writes(sent)).toHaveLength(1);

    first.resolve(json(201, doc({ id: 20, name: "a.md", state: "extracting" })));
    await waitFor(() => expect(writes(sent)).toHaveLength(2));
    expect(sentFile(writes(sent)[1]).name).toBe("b.pdf");
    expect(writes(sent)[1].headers.get("X-CSRF-Token")).toBe(testMe.csrfToken);

    second.resolve(json(201, doc({ id: 21, name: "b.pdf", type: "pdf", state: "extracting" })));
    await waitFor(() => expect(status()).toHaveTextContent("b.pdf uploaded as doc 21"));
    expect(status()).toHaveTextContent("a.md uploaded as doc 20");
    // The list is fetched again after the uploads.
    await waitFor(() => expect(gets(sent)).toBeGreaterThan(1));
  });

  it("uploads dropped files", async () => {
    const sent = serve(() => json(200, list([])), {
      "POST /api/documents": () => json(201, doc({ id: 9, name: "dropped.docx", type: "docx" })),
    });
    renderKnowledge();
    await screen.findByText("No documents yet");

    const zone = dropZone();
    fireEvent.dragOver(zone, { dataTransfer: { files: [], types: ["Files"] } });
    expect(zone).toHaveClass("oc-drop-over");
    fireEvent.drop(zone, { dataTransfer: { files: [file("dropped.docx")], types: ["Files"] } });

    await waitFor(() => expect(writes(sent)).toHaveLength(1));
    expect(sentFile(writes(sent)[0]).name).toBe("dropped.docx");
    expect(zone).not.toHaveClass("oc-drop-over");
    await waitFor(() => expect(status()).toHaveTextContent("dropped.docx uploaded as doc 9"));
  });

  it("keeps going after a 409, 413 or 415 and shows each server message", async () => {
    const answers = [
      errorBody(409, "duplicate", "already in the library as doc 3"),
      errorBody(413, "too_large", "the file is over the 20 MB limit"),
      errorBody(415, "unsupported_type", "this type of file is not supported"),
      json(201, doc({ id: 40, name: "d.md" })),
    ];
    const sent = serve(() => json(200, list([])), {
      "POST /api/documents": () => answers.shift()!,
    });
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("No documents yet");

    await user.upload(uploadInput(), [file("a.md"), file("b.pdf"), file("c.docx"), file("d.md")]);

    await waitFor(() => expect(status()).toHaveTextContent("d.md uploaded as doc 40"));
    expect(writes(sent)).toHaveLength(4);
    expect(status()).toHaveTextContent("a.md: already in the library as doc 3");
    expect(status()).toHaveTextContent("b.pdf: the file is over the 20 MB limit");
    expect(status()).toHaveTextContent("c.docx: this type of file is not supported");
  });

  it("refuses a file of another type without sending it", async () => {
    const sent = serve(() => json(200, list([])), {
      "POST /api/documents": () => json(201, doc({ id: 5, name: "ok.md" })),
    });
    renderKnowledge();
    await screen.findByText("No documents yet");

    fireEvent.drop(dropZone(), { dataTransfer: { files: [file("notes.txt"), file("ok.md")] } });

    await waitFor(() => expect(status()).toHaveTextContent("ok.md uploaded as doc 5"));
    expect(status()).toHaveTextContent(
      "notes.txt: only Markdown, PDF, DOCX and draw.io files can be added",
    );
    expect(writes(sent)).toHaveLength(1);
    expect(sentFile(writes(sent)[0]).name).toBe("ok.md");
  });

  it("refuses a file over the file limit without sending it", async () => {
    const sent = serve(() => json(200, list([])));
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("No documents yet");

    await user.upload(uploadInput(), file("big.pdf", 20 * MB + 1));

    await waitFor(() =>
      expect(status()).toHaveTextContent("big.pdf: larger than the 20 MB limit for one file"),
    );
    expect(writes(sent)).toHaveLength(0);
  });

  it("refuses a file that would take the library over its limit", async () => {
    const sent = serve(() =>
      json(200, list([doc()], { usage: { used_bytes: 199 * MB, limit_bytes: 200 * MB, max_file_bytes: 20 * MB } })),
    );
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("Payment gateway runbook.md");

    await user.upload(uploadInput(), file("big.pdf", Math.round(1.5 * MB)));

    await waitFor(() =>
      expect(status()).toHaveTextContent("big.pdf: would take the library over its 200 MB limit"),
    );
    expect(writes(sent)).toHaveLength(0);
  });
});

describe("Knowledge upload queue", () => {
  it("checks a quota refusal again against a fresh list before refusing", async () => {
    let fetches = 0;
    const sent = serve(
      () => {
        fetches += 1;
        // The first answer is stale: the library had room by the time of the upload.
        const used = fetches === 1 ? 199 * MB : 10 * MB;
        return json(200, list([doc()], { usage: { used_bytes: used, limit_bytes: 200 * MB, max_file_bytes: 20 * MB } }));
      },
      { "POST /api/documents": () => json(201, doc({ id: 8, name: "big.pdf" })) },
    );
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("Payment gateway runbook.md");

    await user.upload(uploadInput(), file("big.pdf", Math.round(1.5 * MB)));

    await waitFor(() => expect(status()).toHaveTextContent("big.pdf uploaded as doc 8"));
    expect(writes(sent)).toHaveLength(1);
    expect(status()).not.toHaveTextContent("would take the library over");
  });

  it("checks a replace's quota refusal again against a fresh list", async () => {
    let fetches = 0;
    const sent = serve(
      () => {
        fetches += 1;
        const used = fetches === 1 ? 199 * MB : 150 * MB;
        return json(200, list([doc({ id: 14, name: "runbook.md", size_bytes: MB })], { usage: { used_bytes: used, limit_bytes: 200 * MB, max_file_bytes: 20 * MB } }));
      },
      { "PUT /api/documents/14/file": () => json(200, doc({ id: 14, name: "new.md" })) },
    );
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("runbook.md");

    await user.upload(
      row("runbook.md").querySelector('input[type="file"]') as HTMLInputElement,
      file("new.md", 5 * MB),
    );

    await waitFor(() => expect(status()).toHaveTextContent("Replaced doc 14 with new.md"));
    expect(writes(sent)).toHaveLength(1);
  });

  it("stops the queue when the session ends", async () => {
    const sent = serve(() => json(200, list([])), {
      "POST /api/documents": () => errorBody(401, "unauthenticated", "sign in again"),
    });
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("No documents yet");

    await user.upload(uploadInput(), [file("a.md"), file("b.md"), file("c.md")]);

    await waitFor(() => expect(status()).toHaveTextContent("a.md: sign in again"));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(writes(sent)).toHaveLength(1);
    expect(status()).not.toHaveTextContent("b.md");
  });

  it("stops the queue when the screen is left", async () => {
    const first = deferred();
    const sent = serve(() => json(200, list([])), {
      "POST /api/documents": () => first.promise,
    });
    const { unmount } = renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("No documents yet");

    await user.upload(uploadInput(), [file("a.md"), file("b.md")]);
    await waitFor(() => expect(writes(sent)).toHaveLength(1));

    unmount();
    first.resolve(json(201, doc({ id: 1, name: "a.md" })));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(writes(sent)).toHaveLength(1);
  });
});

describe("Knowledge drag and drop", () => {
  it("cancels dragover and drop anywhere on the screen, uploading only from the zone", async () => {
    const sent = serve(() => json(200, list([doc()])));
    renderKnowledge();
    await screen.findByText("Payment gateway runbook.md");

    expect(fireEvent.dragOver(dropZone(), { dataTransfer: { files: [] } })).toBe(false);
    const table = screen.getByRole("table");
    expect(fireEvent.dragOver(table, { dataTransfer: { files: [] } })).toBe(false);
    expect(fireEvent.drop(table, { dataTransfer: { files: [file("near.md")] } })).toBe(false);

    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(writes(sent)).toHaveLength(0);
  });

  it("keeps the highlight while the pointer moves onto the zone's children", async () => {
    serve(() => json(200, list([])));
    renderKnowledge();
    await screen.findByText("No documents yet");
    const zone = dropZone();
    const child = within(zone).getByText("Drop files here or choose files");

    fireEvent.dragOver(zone, { dataTransfer: { files: [] } });
    expect(zone).toHaveClass("oc-drop-over");

    fireEvent(zone, new MouseEvent("dragleave", { bubbles: true, relatedTarget: child }));
    expect(zone).toHaveClass("oc-drop-over");

    fireEvent(zone, new MouseEvent("dragleave", { bubbles: true, relatedTarget: document.body }));
    expect(zone).not.toHaveClass("oc-drop-over");
  });
});

describe("Knowledge refresh", () => {
  it("says when a refetch fails while the old list is shown", async () => {
    let fail = false;
    serve(() => (fail ? errorBody(500, "internal", "down") : json(200, list([doc()]))));
    renderKnowledge();
    await screen.findByText("Payment gateway runbook.md");
    expect(screen.queryByText(/Could not refresh/)).toBeNull();

    fail = true;
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["documents"] });
    });

    expect(
      await screen.findByText(/Could not refresh the list/, {}, { timeout: 3000 }),
    ).toBeInTheDocument();
    expect(screen.getByText("Payment gateway runbook.md")).toBeInTheDocument();
  });
});

describe("Knowledge replace and delete", () => {
  /** The list most tests here use: one 5 MB document in a nearly full library. */
  function nearlyFull() {
    return json(
      200,
      list([doc({ id: 14, name: "runbook.md", size_bytes: 5 * MB })], {
        usage: { used_bytes: 199 * MB, limit_bytes: 200 * MB, max_file_bytes: 20 * MB },
      }),
    );
  }

  /** The hidden file input of a row. */
  function replaceInput(name: string): HTMLInputElement {
    return row(name).querySelector('input[type="file"]') as HTMLInputElement;
  }

  it("replaces a file through the row's button and resets the input", async () => {
    const sent = serve(nearlyFull, {
      "PUT /api/documents/14/file": () => json(200, doc({ id: 14, name: "runbook v2.md" })),
    });
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("runbook.md");

    const input = replaceInput("runbook.md");
    expect(input).not.toBeVisible();
    const click = vi.spyOn(input, "click");
    await user.click(screen.getByRole("button", { name: "Replace runbook.md" }));
    expect(click).toHaveBeenCalledTimes(1);

    // limit − used + the row's size leaves 6 MB, so 5.5 MB passes.
    await user.upload(input, file("runbook v2.md", Math.round(5.5 * MB)));

    await waitFor(() => expect(writes(sent)).toHaveLength(1));
    const put = writes(sent)[0];
    expect(put.method).toBe("PUT");
    expect(put.url).toBe("/api/documents/14/file");
    expect(put.headers.get("X-CSRF-Token")).toBe(testMe.csrfToken);
    expect(sentFile(put).name).toBe("runbook v2.md");
    expect(input.value).toBe("");
    await waitFor(() => expect(status()).toHaveTextContent("Replaced doc 14 with runbook v2.md"));
  });

  it("refuses a replacement over limit − used + the row's size", async () => {
    const sent = serve(nearlyFull);
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("runbook.md");

    await user.upload(replaceInput("runbook.md"), file("huge.md", Math.round(6.5 * MB)));

    await waitFor(() =>
      expect(status()).toHaveTextContent(
        "Could not replace runbook.md with huge.md: would take the library over its 200 MB limit",
      ),
    );
    expect(writes(sent)).toHaveLength(0);
    expect(replaceInput("runbook.md").value).toBe("");
  });

  it("shows a Replace error from the server in the status line", async () => {
    const sent = serve(nearlyFull, {
      "PUT /api/documents/14/file": () =>
        errorBody(409, "duplicate", "already in the library as doc 3"),
    });
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("runbook.md");

    await user.upload(replaceInput("runbook.md"), file("other.md"));

    await waitFor(() =>
      expect(status()).toHaveTextContent(
        "Could not replace runbook.md with other.md: already in the library as doc 3",
      ),
    );
    // The list is fetched again after a failed replace too.
    await waitFor(() => expect(gets(sent)).toBeGreaterThan(1));
  });

  it("deletes a document after the person confirms", async () => {
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(true);
    const sent = serve(nearlyFull, { "DELETE /api/documents/14": () => noContent() });
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("runbook.md");

    await user.click(screen.getByRole("button", { name: "Delete runbook.md" }));

    expect(confirm).toHaveBeenCalledWith(expect.stringContaining("runbook.md"));
    await waitFor(() => expect(writes(sent)).toHaveLength(1));
    expect(writes(sent)[0]).toMatchObject({ method: "DELETE", url: "/api/documents/14" });
    expect(writes(sent)[0].headers.get("X-CSRF-Token")).toBe(testMe.csrfToken);
    await waitFor(() => expect(status()).toHaveTextContent("Deleted runbook.md"));
    expect(screen.getByRole("heading", { name: /^Documents/ })).toHaveFocus();
    await waitFor(() => expect(gets(sent)).toBeGreaterThan(1));
  });

  it("does nothing when the person cancels the delete", async () => {
    vi.spyOn(window, "confirm").mockReturnValue(false);
    const sent = serve(nearlyFull);
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("runbook.md");

    await user.click(screen.getByRole("button", { name: "Delete runbook.md" }));

    expect(writes(sent)).toHaveLength(0);
  });

  it("shows a Delete error in the status line", async () => {
    vi.spyOn(window, "confirm").mockReturnValue(true);
    const sent = serve(nearlyFull, {
      "DELETE /api/documents/14": () => errorBody(404, "not_found", "no such document"),
    });
    renderKnowledge();
    const user = userEvent.setup();
    await screen.findByText("runbook.md");

    await user.click(screen.getByRole("button", { name: "Delete runbook.md" }));

    await waitFor(() =>
      expect(status()).toHaveTextContent("Could not delete runbook.md: no such document"),
    );
    await waitFor(() => expect(gets(sent)).toBeGreaterThan(1));
  });
});

describe("Knowledge polling", () => {
  it("polls every 2 s only while a document is extracting or indexing", () => {
    expect(pollMs).toBe(2000);
    expect(pollInterval(undefined)).toBe(false);
    expect(pollInterval(list([doc()]))).toBe(false);
    expect(pollInterval(list([doc(), doc({ id: 2, state: "extracting" })]))).toBe(2000);
    expect(pollInterval(list([doc(), doc({ id: 2, state: "extracted" })]))).toBe(2000);
  });

  describe("in the screen", () => {
    beforeEach(() => {
      vi.useFakeTimers({ shouldAdvanceTime: true });
    });

    it("fetches again while extracting and stops once nothing is", async () => {
      const answers = [
        list([doc({ state: "extracting" })]),
        list([doc({ state: "extracting" })]),
        list([doc({ state: "indexed" })]),
      ];
      const sent = serve(() => json(200, answers.length > 1 ? answers.shift() : answers[0]));
      renderKnowledge();

      expect(await screen.findByText("Extracting")).toBeInTheDocument();
      expect(gets(sent)).toBe(1);

      await act(() => vi.advanceTimersByTimeAsync(pollMs));
      expect(gets(sent)).toBe(2);
      await act(() => vi.advanceTimersByTimeAsync(pollMs));
      expect(gets(sent)).toBe(3);
      expect(await screen.findByText("Indexed")).toBeInTheDocument();

      await act(() => vi.advanceTimersByTimeAsync(pollMs * 3));
      expect(gets(sent)).toBe(3);
    });

    it("fetches again while indexing and stops once indexed", async () => {
      const answers = [list([doc({ state: "extracted", chunk_count: 0 })]), list([doc()])];
      const sent = serve(() => json(200, answers.length > 1 ? answers.shift() : answers[0]));
      renderKnowledge();

      expect(await screen.findByText("Indexing")).toBeInTheDocument();
      await act(() => vi.advanceTimersByTimeAsync(pollMs));
      expect(gets(sent)).toBe(2);
      expect(await screen.findByText("Indexed")).toBeInTheDocument();

      await act(() => vi.advanceTimersByTimeAsync(pollMs * 3));
      expect(gets(sent)).toBe(2);
    });

    it("runs the shown search again when a document becomes indexed", async () => {
      const answers = [list([doc({ state: "extracted", chunk_count: 0 })]), list([doc()])];
      let indexed = false;
      const sent = serve(() => json(200, answers.length > 1 ? answers.shift() : answers[0]), {
        "GET /api/documents/search?q=gateway": () => json(200, { hits: indexed ? [hit()] : [] }),
      });
      renderKnowledge("/knowledge?q=gateway");

      expect(await within(searchCard()).findByText("No documents match")).toBeInTheDocument();
      expect(searches(sent)).toEqual(["/api/documents/search?q=gateway"]);

      indexed = true;
      await act(() => vi.advanceTimersByTimeAsync(pollMs));
      expect(await screen.findByText("Indexed")).toBeInTheDocument();

      expect(
        await within(searchCard()).findByRole("link", { name: /2\. Timeouts/ }),
      ).toBeInTheDocument();
      expect(searches(sent)).toEqual([
        "/api/documents/search?q=gateway",
        "/api/documents/search?q=gateway",
      ]);
    });

    it("does not poll when nothing is extracting", async () => {
      const sent = serve(() => json(200, list([doc()])));
      renderKnowledge();
      await screen.findByText("Indexed");

      await act(() => vi.advanceTimersByTimeAsync(pollMs * 3));
      expect(gets(sent)).toBe(1);
    });
  });
});

/** hit builds a search hit with sensible defaults. */
function hit(over: Partial<SearchHit> = {}): SearchHit {
  return {
    document_id: 14,
    name: "Payment gateway runbook.md",
    type: "markdown",
    page: 1,
    section: "2. Timeouts",
    start: 0,
    end: 120,
    snippet: [
      { text: "keep the ", mark: false },
      { text: "gateway", mark: true },
      { text: " client timeout at 8 s", mark: false },
    ],
    score: 11.4372,
    ...over,
  };
}

/** searchRoute answers GET /api/documents/search?q=<q> with hits. */
function searchRoute(q: string, hits: SearchHit[]): Record<string, Handler> {
  const body: SearchResponse = { hits };
  return { [`GET /api/documents/search?q=${encodeURIComponent(q)}`]: () => json(200, body) };
}

/** searchCard is the "Try a search" card. */
function searchCard(): HTMLElement {
  return screen.getByRole("heading", { name: "Try a search" }).closest("section") as HTMLElement;
}

/** searches lists the search requests among sent. */
function searches(sent: Sent[]): string[] {
  return sent.filter((s) => s.url.startsWith("/api/documents/search")).map((s) => s.url);
}

describe("Knowledge search", () => {
  it("searches for ?q= and shows the hits", async () => {
    const sent = serve(() => json(200, list([doc()])), searchRoute("gateway", [
      hit(),
      hit({
        document_id: 31,
        name: "Checkout.drawio",
        type: "drawio",
        page: 2,
        section: "Payments",
        start: 40,
        snippet: [{ text: "checkout-api to payment-gateway", mark: false }],
        score: 8.9,
      }),
    ]));
    renderKnowledge("/knowledge?q=gateway");

    const form = within(searchCard()).getByRole("search", { name: "Try a document search" });
    expect(within(form).getByRole("searchbox", { name: "Try a document search" })).toHaveValue("gateway");

    const link = await within(searchCard()).findByRole("link", {
      name: "Payment gateway runbook.md · 2. Timeouts",
    });
    expect(link).toHaveAttribute("href", "/knowledge/documents/14?page=1&offset=0");
    const items = within(searchCard()).getAllByRole("listitem");
    expect(items).toHaveLength(2);
    expect(within(items[0]).getByText("doc 14")).toHaveClass("cite");
    const mark = within(items[0]).getByText("gateway", { selector: "mark" });
    expect(mark).toHaveClass("hl");
    expect(mark.parentElement?.textContent).toBe("keep the gateway client timeout at 8 s");
    expect(within(items[0]).getByText("score 11.4")).toBeInTheDocument();

    expect(within(items[1]).getByText("doc 31")).toBeInTheDocument();
    expect(
      within(items[1]).getByRole("link", { name: "Checkout.drawio · page “Payments”" }),
    ).toHaveAttribute("href", "/knowledge/documents/31?page=2&offset=40");
    expect(within(items[1]).getByText("score 8.9")).toBeInTheDocument();
    expect(within(items[1]).queryByText(/./, { selector: "mark" })).toBeNull();

    expect(searches(sent)).toEqual(["/api/documents/search?q=gateway"]);
  });

  it("renders names and snippets as text", async () => {
    serve(() => json(200, list([doc()])), searchRoute("x", [
      hit({
        name: "<img src=x>.md",
        section: "",
        snippet: [
          { text: "<b>x</b>", mark: false },
          { text: "<i>y</i>", mark: true },
        ],
      }),
    ]));
    renderKnowledge("/knowledge?q=x");

    expect(await within(searchCard()).findByText("<b>x</b>", { exact: false })).toBeInTheDocument();
    expect(within(searchCard()).getByText("<i>y</i>", { selector: "mark" })).toBeInTheDocument();
    expect(within(searchCard()).getByRole("link", { name: "<img src=x>.md · page 1" })).toBeInTheDocument();
    expect(searchCard().querySelector("b, i, img")).toBeNull();
  });

  it("says when no document matches", async () => {
    serve(() => json(200, list([doc()])), searchRoute("zebra", []));
    renderKnowledge("/knowledge?q=zebra");

    expect(await within(searchCard()).findByText("No documents match")).toBeInTheDocument();
    expect(within(searchCard()).queryByRole("listitem")).toBeNull();
  });

  it("sends no search without a query", async () => {
    const sent = serve(() => json(200, list([doc()])));
    renderKnowledge("/knowledge?q=%20%20");

    await screen.findByText("Payment gateway runbook.md");
    expect(searches(sent)).toEqual([]);
    expect(within(searchCard()).queryByText("No documents match")).toBeNull();
  });

  it("puts a submitted search in ?q= and runs it", async () => {
    const sent = serve(() => json(200, list([doc()])), {
      ...searchRoute("gateway", [hit()]),
      ...searchRoute("payment timeout", [hit({ section: "3. Retries" })]),
    });
    const { router } = renderKnowledge("/knowledge?q=gateway");
    const user = userEvent.setup();
    await within(searchCard()).findByRole("link", { name: /2\. Timeouts/ });

    const box = within(searchCard()).getByRole("searchbox", { name: "Try a document search" });
    await user.clear(box);
    await user.type(box, "payment timeout{Enter}");

    expect(new URLSearchParams(router.state.location.search).get("q")).toBe("payment timeout");
    expect(await within(searchCard()).findByRole("link", { name: /3\. Retries/ })).toBeInTheDocument();
    expect(searches(sent)).toEqual([
      "/api/documents/search?q=gateway",
      "/api/documents/search?q=payment%20timeout",
    ]);
  });

  it("takes a new ?q= from outside the card, such as the Topbar", async () => {
    serve(() => json(200, list([doc()])), {
      ...searchRoute("gateway", [hit()]),
      ...searchRoute("retries", [hit({ section: "3. Retries" })]),
    });
    const { router } = renderKnowledge("/knowledge?q=gateway");
    await within(searchCard()).findByRole("link", { name: /2\. Timeouts/ });

    await act(() => router.navigate("/knowledge?q=retries"));

    expect(await within(searchCard()).findByRole("link", { name: /3\. Retries/ })).toBeInTheDocument();
    expect(within(searchCard()).getByRole("searchbox", { name: "Try a document search" })).toHaveValue(
      "retries",
    );
  });

  it("clears ?q= when a blank search is submitted", async () => {
    const sent = serve(() => json(200, list([doc()])), searchRoute("gateway", [hit()]));
    const { router } = renderKnowledge("/knowledge?q=gateway");
    const user = userEvent.setup();
    await within(searchCard()).findByRole("link", { name: /2\. Timeouts/ });

    const box = within(searchCard()).getByRole("searchbox", { name: "Try a document search" });
    await user.clear(box);
    await user.type(box, "   {Enter}");

    expect(router.state.location.search).toBe("");
    await waitFor(() => expect(within(searchCard()).queryByRole("listitem")).toBeNull());
    expect(searches(sent)).toHaveLength(1);
  });

  it("searches again on a second Enter without a new history entry", async () => {
    const sent = serve(() => json(200, list([doc()])), searchRoute("gateway", [hit()]));
    const { router } = renderKnowledge("/knowledge?q=gateway");
    const user = userEvent.setup();
    await within(searchCard()).findByRole("link", { name: /2\. Timeouts/ });
    const before = router.state.location;

    const box = within(searchCard()).getByRole("searchbox", { name: "Try a document search" });
    await user.type(box, "  {Enter}");

    await waitFor(() =>
      expect(searches(sent)).toEqual([
        "/api/documents/search?q=gateway",
        "/api/documents/search?q=gateway",
      ]),
    );
    expect(router.state.location.key).toBe(before.key);
    expect(router.state.historyAction).toBe("POP");
    expect(box).toHaveValue("gateway");
  });

  it("keeps the hits and says when a refresh fails, and retries", async () => {
    let fail = false;
    const sent = serve(() => json(200, list([doc()])), {
      "GET /api/documents/search?q=gateway": () =>
        fail ? errorBody(500, "internal", "the index broke") : json(200, { hits: [hit()] }),
    });
    renderKnowledge("/knowledge?q=gateway");
    const user = userEvent.setup();
    await within(searchCard()).findByRole("link", { name: /2\. Timeouts/ });

    fail = true;
    await user.type(within(searchCard()).getByRole("searchbox"), "{Enter}");

    const line = await within(searchCard()).findByText(
      "Could not refresh the results; they may be out of date.",
      {},
      { timeout: 3000 },
    );
    expect(within(searchCard()).getByRole("link", { name: /2\. Timeouts/ })).toBeInTheDocument();
    expect(within(searchCard()).queryByRole("alert")).toBeNull();
    fail = false;
    const retries = searches(sent).length;
    await user.click(within(searchCard()).getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(line).not.toBeInTheDocument());
    expect(searches(sent).length).toBe(retries + 1);
  });

  it("says when a refresh fails over an empty result", async () => {
    let fail = false;
    serve(() => json(200, list([doc()])), {
      "GET /api/documents/search?q=zebra": () =>
        fail ? errorBody(500, "internal", "the index broke") : json(200, { hits: [] }),
    });
    renderKnowledge("/knowledge?q=zebra");
    const user = userEvent.setup();
    await within(searchCard()).findByText("No documents match");

    fail = true;
    await user.type(within(searchCard()).getByRole("searchbox"), "{Enter}");

    expect(
      await within(searchCard()).findByText(
        "Could not refresh the results; they may be out of date.",
        {},
        { timeout: 3000 },
      ),
    ).toBeInTheDocument();
    expect(within(searchCard()).getByText("No documents match")).toBeInTheDocument();
    expect(within(searchCard()).getByRole("button", { name: "Retry" })).toBeInTheDocument();
    expect(within(searchCard()).queryByRole("alert")).toBeNull();
  });

  it("runs the shown search again after a delete", async () => {
    vi.spyOn(window, "confirm").mockReturnValue(true);
    const sent = serve(() => json(200, list([doc()])), {
      ...searchRoute("gateway", [hit()]),
      "DELETE /api/documents/14": () => noContent(),
    });
    renderKnowledge("/knowledge?q=gateway");
    const user = userEvent.setup();
    await within(searchCard()).findByRole("link", { name: /2\. Timeouts/ });
    await screen.findByText("Payment gateway runbook.md", { selector: "td *" });

    await user.click(screen.getByRole("button", { name: "Delete Payment gateway runbook.md" }));

    await waitFor(() => expect(searches(sent)).toHaveLength(2));
  });

  it("says when the search fails, and retries", async () => {
    let fail = true;
    serve(() => json(200, list([doc()])), {
      "GET /api/documents/search?q=gateway": () =>
        fail ? errorBody(500, "internal", "the index broke") : json(200, { hits: [hit()] }),
    });
    renderKnowledge("/knowledge?q=gateway");
    const user = userEvent.setup();

    const alert = await within(searchCard()).findByRole("alert", {}, { timeout: 3000 });
    expect(alert).toHaveTextContent("Could not search");
    expect(alert).toHaveTextContent("the index broke");
    fail = false;
    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await within(searchCard()).findByRole("link", { name: /2\. Timeouts/ })).toBeInTheDocument();
  });
});
