import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { DocumentJSON, DocumentResponse, TextResponse } from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { pollMs } from "../knowledge/api";
import { json, mockFetch, never, testMe } from "../test/fetch";
import { DocumentPage } from "./DocumentPage";

/** doc builds a document with sensible defaults. */
function doc(over: Partial<DocumentJSON> = {}): DocumentJSON {
  return {
    id: 7,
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

/** docBody builds a GET /api/documents/{id} answer. */
function docBody(d: DocumentJSON): DocumentResponse {
  return { document: d, display_tz: "UTC" };
}

/** Handler answers one GET by its full URL. */
type Routes = Record<string, () => Response | Promise<Response>>;

/** serve stubs fetch with routes keyed by URL; unknown URLs answer 404. It returns the requested URLs. */
function serve(routes: Routes): string[] {
  const urls: string[] = [];
  mockFetch((url) => {
    urls.push(url);
    const route = routes[url];
    if (route) {
      return route();
    }
    return json(404, { error: { code: "not_found", message: "No document has this number." } });
  });
  return urls;
}

/** text builds a GET /api/documents/{id}/text answer. */
function text(parts: TextResponse["parts"], next: TextResponse["next"] = null): TextResponse {
  return { parts, next };
}

/** renderAt renders the document page at path in a memory router. */
function renderAt(path: string) {
  queryClient.setQueryData(meQueryKey, testMe);
  const router = createMemoryRouter(
    [
      { path: "/knowledge/documents/:documentId", element: <DocumentPage /> },
      { path: "/knowledge", element: <p>Knowledge screen</p> },
    ],
    { initialEntries: [path] },
  );
  return {
    router,
    ...render(
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    ),
  };
}

/** textCard is the card that shows the document's text. */
function textCard(): HTMLElement {
  return screen.getByRole("heading", { name: "Text" }).closest("section") as HTMLElement;
}

/** findTextCard waits for the document to load and returns its text card. */
async function findTextCard(): Promise<HTMLElement> {
  return (await screen.findByRole("heading", { name: "Text" })).closest("section") as HTMLElement;
}

/** texts lists the text requests among urls. */
function texts(urls: string[]): string[] {
  return urls.filter((u) => u.includes("/text"));
}

describe("DocumentPage", () => {
  it("shows the document and its pages as text", async () => {
    const urls = serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text": () =>
        json(
          200,
          text([
            { page: 1, title: "", offset: 0, text: "Line one\n<script>alert(1)</script>" },
          ]),
        ),
    });
    const { container } = renderAt("/knowledge/documents/7");

    expect(
      await screen.findByRole("heading", { level: 2, name: "Payment gateway runbook.md" }),
    ).toBeInTheDocument();
    expect(screen.getByText("doc 7")).toHaveClass("mono");
    expect(screen.getByText("Indexed")).toHaveClass("pill", "p-success");
    expect(screen.getByText("Markdown")).toBeInTheDocument();
    expect(screen.getByText("18 KB")).toBeInTheDocument();
    expect(screen.getByText("12")).toBeInTheDocument();
    expect(screen.getByText("27 Nov 2026 by Khoa Le")).toBeInTheDocument();

    const page = await waitFor(() => {
      const el = container.querySelector("#page-1");
      expect(el).not.toBeNull();
      return el as HTMLElement;
    });
    expect(within(page).getByRole("heading", { level: 3, name: "Page 1" })).toBeInTheDocument();
    expect(page.tagName).toBe("DIV");
    expect(page).not.toHaveAttribute("aria-labelledby");
    expect(screen.queryByText("… continues from earlier in this page")).toBeNull();
    expect(within(page).getByText(/<script>alert\(1\)<\/script>/)).toBeInTheDocument();
    expect(container.querySelector("script")).toBeNull();
    expect(within(textCard()).queryByRole("link", { name: "From the start" })).toBeNull();
    expect(within(textCard()).queryByRole("button", { name: "Show more" })).toBeNull();
    expect(texts(urls)).toEqual(["/api/documents/7/text"]);
  });

  it("names a page by its title when it has one", async () => {
    serve({
      "/api/documents/7": () => json(200, docBody(doc({ name: "Checkout.drawio", type: "drawio" }))),
      "/api/documents/7/text": () =>
        json(200, text([{ page: 1, title: "Payments", offset: 0, text: "checkout-api" }])),
    });
    const { container } = renderAt("/knowledge/documents/7");

    expect(
      await screen.findByRole("heading", { level: 3, name: "Payments" }),
    ).toBeInTheDocument();
    expect(container.querySelector("#page-1")).not.toBeNull();
  });

  it("renders a PDF from its first stored page", async () => {
    serve({
      "/api/documents/7": () => json(200, docBody(doc({ name: "scan.pdf", type: "pdf" }))),
      "/api/documents/7/text": () =>
        json(200, text([{ page: 2, title: "", offset: 0, text: "second page" }])),
    });
    const { container } = renderAt("/knowledge/documents/7");

    expect(await screen.findByRole("heading", { level: 3, name: "Page 2" })).toBeInTheDocument();
    expect(container.querySelector("#page-2")).toHaveTextContent("second page");
    expect(container.querySelector("#page-1")).toBeNull();
    expect(within(textCard()).queryByRole("link", { name: "From the start" })).toBeNull();
  });

  it("starts at the cursor in the address and offers to read from the start", async () => {
    const urls = serve({
      "/api/documents/7": () => json(200, docBody(doc({ name: "scan.pdf", type: "pdf" }))),
      "/api/documents/7/text?page=3&offset=120": () =>
        json(200, text([{ page: 3, title: "", offset: 120, text: "from the hit" }])),
      "/api/documents/7/text": () =>
        json(200, text([{ page: 1, title: "", offset: 0, text: "the beginning" }])),
    });
    const { container } = renderAt("/knowledge/documents/7?page=3&offset=120");
    const user = userEvent.setup();

    expect(await screen.findByText("from the hit")).toBeInTheDocument();
    expect(container.querySelector("#page-3")).not.toBeNull();
    expect(screen.getByText("… continues from earlier in this page")).toBeInTheDocument();
    const link = within(textCard()).getByRole("link", { name: "From the start" });
    expect(link).toHaveAttribute("href", "/knowledge/documents/7");

    await user.click(link);

    expect(screen.getByRole("heading", { level: 2, name: "Text" })).toHaveFocus();
    expect(await screen.findByText("the beginning")).toBeInTheDocument();
    expect(container.querySelector("#page-1")).not.toBeNull();
    expect(screen.queryByText("from the hit")).toBeNull();
    expect(within(textCard()).queryByRole("link", { name: "From the start" })).toBeNull();
    expect(texts(urls)).toEqual(["/api/documents/7/text?page=3&offset=120", "/api/documents/7/text"]);
  });

  it("reads a page with no offset from its start", async () => {
    const urls = serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text?page=2&offset=0": () =>
        json(200, text([{ page: 2, title: "", offset: 0, text: "page two" }])),
    });
    renderAt("/knowledge/documents/7?page=2");

    expect(await screen.findByText("page two")).toBeInTheDocument();
    expect(texts(urls)).toEqual(["/api/documents/7/text?page=2&offset=0"]);
  });

  it.each([
    ["?page=abc"],
    ["?page=0"],
    ["?page=01&offset=0"],
    ["?page=2&offset=-1"],
    ["?offset=5"],
  ])("refuses the cursor %s without asking the server", async (query) => {
    const urls = serve({ "/api/documents/7": () => json(200, docBody(doc())) });
    renderAt(`/knowledge/documents/7${query}`);

    expect(await screen.findByText("That position is not in this document.")).toBeInTheDocument();
    expect(within(textCard()).getByRole("link", { name: "From the start" })).toHaveAttribute(
      "href",
      "/knowledge/documents/7",
    );
    expect(texts(urls)).toEqual([]);
  });

  it("shows the server's refusal of a cursor with a way back to the start", async () => {
    serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text?page=99&offset=0": () =>
        json(400, {
          error: { code: "bad_request", message: "That position is not in this document." },
        }),
    });
    renderAt("/knowledge/documents/7?page=99&offset=0");

    const alert = await within(await findTextCard()).findByRole("alert");
    expect(alert).toHaveTextContent("That position is not in this document.");
    expect(within(alert).queryByRole("button", { name: "Retry" })).toBeNull();
    expect(within(textCard()).getByRole("link", { name: "From the start" })).toBeInTheDocument();
  });

  it("appends the next part when Show more is clicked", async () => {
    const urls = serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text": () =>
        json(200, text([{ page: 1, title: "", offset: 0, text: "first half" }], { page: 1, offset: 10 })),
      "/api/documents/7/text?page=1&offset=10": () =>
        json(
          200,
          text(
            [
              { page: 1, title: "", offset: 10, text: " second half" },
              { page: 2, title: "", offset: 0, text: "next page" },
            ],
            null,
          ),
        ),
    });
    const { container } = renderAt("/knowledge/documents/7");
    const user = userEvent.setup();

    const more = await within(await findTextCard()).findByRole("button", { name: "Show more" });
    expect(container.querySelector("#page-1")).toHaveTextContent("first half");

    await user.click(more);

    await waitFor(() => expect(container.querySelector("#page-2")).toHaveTextContent("next page"));
    expect(container.querySelector("#page-1 pre")?.textContent).toBe("first half second half");
    expect(container.querySelectorAll("#page-1 pre > span")).toHaveLength(2);
    expect(screen.getByRole("heading", { level: 3, name: "Page 2" })).toHaveFocus();
    expect(container.querySelectorAll("[id^='page-']")).toHaveLength(2);
    expect(within(textCard()).getByText("End of the text.")).toBeInTheDocument();
    expect(within(textCard()).queryByRole("button", { name: "Show more" })).toBeNull();
    expect(texts(urls)).toEqual(["/api/documents/7/text", "/api/documents/7/text?page=1&offset=10"]);
  });

  it("keeps the text and says when Show more fails", async () => {
    serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text": () =>
        json(200, text([{ page: 1, title: "", offset: 0, text: "first half" }], { page: 1, offset: 10 })),
      "/api/documents/7/text?page=1&offset=10": () =>
        json(500, { error: { code: "internal", message: "the disk broke" } }),
    });
    renderAt("/knowledge/documents/7");
    const user = userEvent.setup();

    await user.click(await within(await findTextCard()).findByRole("button", { name: "Show more" }));

    expect(
      await within(textCard()).findByText("Could not load more: the disk broke", {}, { timeout: 3000 }),
    ).toBeInTheDocument();
    expect(screen.getByText("first half")).toBeInTheDocument();
    expect(within(textCard()).getByRole("button", { name: "Show more" })).toBeInTheDocument();
  });

  it("reads from the first page for ?offset=0 without a page", async () => {
    const urls = serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text": () =>
        json(200, text([{ page: 1, title: "", offset: 0, text: "the beginning" }])),
    });
    renderAt("/knowledge/documents/7?offset=0");

    expect(await screen.findByText("the beginning")).toBeInTheDocument();
    expect(within(textCard()).queryByRole("link", { name: "From the start" })).toBeNull();
    expect(texts(urls)).toEqual(["/api/documents/7/text"]);
  });

  it("offers no From the start for the start of page 1", async () => {
    const urls = serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text?page=1&offset=0": () =>
        json(200, text([{ page: 1, title: "", offset: 0, text: "the beginning" }])),
    });
    renderAt("/knowledge/documents/7?page=1&offset=0");

    expect(await screen.findByText("the beginning")).toBeInTheDocument();
    expect(within(textCard()).queryByRole("link", { name: "From the start" })).toBeNull();
    expect(texts(urls)).toEqual(["/api/documents/7/text?page=1&offset=0"]);
  });

  it("says when a cursor has no text after it", async () => {
    serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text?page=4&offset=0": () => json(200, text([])),
    });
    renderAt("/knowledge/documents/7?page=4&offset=0");

    expect(await screen.findByText("No more text after this position.")).toBeInTheDocument();
  });

  it("reads the text of an extracted document", async () => {
    const urls = serve({
      "/api/documents/7": () => json(200, docBody(doc({ state: "extracted", chunk_count: 0 }))),
      "/api/documents/7/text": () =>
        json(200, text([{ page: 1, title: "", offset: 0, text: "being indexed" }])),
    });
    renderAt("/knowledge/documents/7");

    expect(await screen.findByText("being indexed")).toBeInTheDocument();
    expect(screen.getByText("Indexing")).toHaveClass("pill");
    expect(texts(urls)).toEqual(["/api/documents/7/text"]);
  });

  it("asks for no text and offers no link for a deleted document with a cursor", async () => {
    const urls = serve({
      "/api/documents/7": () =>
        json(200, docBody(doc({ chunk_count: 0, deleted_at: "2026-11-28T10:00:00Z" }))),
    });
    renderAt("/knowledge/documents/7?page=3&offset=120");

    expect(await screen.findByText("This document was deleted on 28 Nov 2026.")).toBeInTheDocument();
    expect(within(textCard()).queryByRole("link", { name: "From the start" })).toBeNull();
    expect(texts(urls)).toEqual([]);
  });

  it("focuses the end of the text when the last part only continues a page", async () => {
    serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text": () =>
        json(200, text([{ page: 1, title: "", offset: 0, text: "first half" }], { page: 1, offset: 10 })),
      "/api/documents/7/text?page=1&offset=10": () =>
        json(200, text([{ page: 1, title: "", offset: 10, text: " second half" }])),
    });
    renderAt("/knowledge/documents/7");
    const user = userEvent.setup();

    await user.click(await within(await findTextCard()).findByRole("button", { name: "Show more" }));

    expect(await screen.findByText("second half", { exact: false, selector: "span" })).toBeInTheDocument();
    await waitFor(() => expect(within(textCard()).getByText("End of the text.")).toHaveFocus());
    expect(within(textCard()).queryByRole("button", { name: "Show more" })).toBeNull();
  });

  it("sends one request for a double click on Show more", async () => {
    const urls = serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text": () =>
        json(200, text([{ page: 1, title: "", offset: 0, text: "first half" }], { page: 1, offset: 10 })),
      "/api/documents/7/text?page=1&offset=10": () => never(),
    });
    renderAt("/knowledge/documents/7");
    const user = userEvent.setup();
    const more = await within(await findTextCard()).findByRole("button", { name: "Show more" });

    await user.dblClick(more);
    await user.click(more);

    expect(more).toHaveAttribute("aria-disabled", "true");
    expect(within(textCard()).getByRole("status")).toHaveTextContent("Loading…");
    expect(texts(urls)).toEqual(["/api/documents/7/text", "/api/documents/7/text?page=1&offset=10"]);
  });

  it("shows no error after leaving during a pending Show more", async () => {
    const urls = serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text": () =>
        json(200, text([{ page: 1, title: "", offset: 0, text: "first half" }], { page: 1, offset: 10 })),
      "/api/documents/7/text?page=1&offset=10": () => never(),
    });
    const { router } = renderAt("/knowledge/documents/7");
    const user = userEvent.setup();
    await user.click(await within(await findTextCard()).findByRole("button", { name: "Show more" }));

    await act(() => router.navigate("/knowledge"));
    expect(screen.getByText("Knowledge screen")).toBeInTheDocument();
    // The cache drops the unmounted text on its next timer tick (gcTime 0).
    await act(() => new Promise((resolve) => setTimeout(resolve, 10)));
    await act(() => router.navigate(-1));

    // The text was dropped on leaving: only the first part is read again.
    expect(await screen.findByText("first half")).toBeInTheDocument();
    expect(screen.queryByText(/Could not load more/)).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(texts(urls)).toEqual([
      "/api/documents/7/text",
      "/api/documents/7/text?page=1&offset=10",
      "/api/documents/7/text",
    ]);
  });

  it("shows no error after From the start during a pending Show more", async () => {
    serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text?page=3&offset=120": () =>
        json(200, text([{ page: 3, title: "", offset: 120, text: "from the hit" }], { page: 4, offset: 0 })),
      "/api/documents/7/text?page=4&offset=0": () => never(),
      "/api/documents/7/text": () =>
        json(200, text([{ page: 1, title: "", offset: 0, text: "the beginning" }])),
    });
    renderAt("/knowledge/documents/7?page=3&offset=120");
    const user = userEvent.setup();
    await user.click(await within(await findTextCard()).findByRole("button", { name: "Show more" }));

    await user.click(within(textCard()).getByRole("link", { name: "From the start" }));

    expect(await screen.findByText("the beginning")).toBeInTheDocument();
    expect(screen.queryByText(/Could not load more/)).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("focuses the card heading after a successful text Retry", async () => {
    let fail = true;
    serve({
      "/api/documents/7": () => json(200, docBody(doc())),
      "/api/documents/7/text": () =>
        fail
          ? json(500, { error: { code: "internal", message: "the disk broke" } })
          : json(200, text([{ page: 1, title: "", offset: 0, text: "recovered" }])),
    });
    renderAt("/knowledge/documents/7");
    const user = userEvent.setup();

    const alert = await within(await findTextCard()).findByRole("alert", {}, { timeout: 3000 });
    fail = false;
    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("recovered")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("heading", { level: 2, name: "Text" })).toHaveFocus());
  });

  describe("while extracting or indexing", () => {
    afterEach(() => {
      vi.useRealTimers();
    });

    it("polls the document and reads the text once it is indexed", async () => {
      vi.useFakeTimers({ shouldAdvanceTime: true });
      const answers = [doc({ state: "extracting" }), doc({ state: "indexed" })];
      const urls = serve({
        "/api/documents/7": () =>
          json(200, docBody(answers.length > 1 ? (answers.shift() as DocumentJSON) : answers[0])),
        "/api/documents/7/text": () =>
          json(200, text([{ page: 1, title: "", offset: 0, text: "now readable" }])),
      });
      renderAt("/knowledge/documents/7");

      expect(await screen.findByText("The text is not ready yet.")).toBeInTheDocument();
      expect(texts(urls)).toEqual([]);

      await act(() => vi.advanceTimersByTimeAsync(pollMs));

      expect(await screen.findByText("now readable")).toBeInTheDocument();
      expect(screen.getByText("Indexed")).toHaveClass("pill");
      await act(() => vi.advanceTimersByTimeAsync(pollMs * 3));
      expect(urls.filter((u) => u === "/api/documents/7")).toHaveLength(2);
      expect(texts(urls)).toEqual(["/api/documents/7/text"]);
    });
  });

  it("says a deleted document was deleted and shows no text", async () => {
    const urls = serve({
      "/api/documents/7": () =>
        json(200, docBody(doc({ chunk_count: 0, deleted_at: "2026-11-28T10:00:00Z" }))),
    });
    renderAt("/knowledge/documents/7");

    expect(
      await screen.findByText("This document was deleted on 28 Nov 2026."),
    ).toBeInTheDocument();
    expect(screen.getByText("Deleted")).toHaveClass("pill");
    expect(texts(urls)).toEqual([]);
  });

  it.each([
    ["extracting", "The text is not ready yet."],
    ["no_text", "No text was found in this document."],
  ] as const)("asks for no text while the document is %s", async (state, message) => {
    const urls = serve({ "/api/documents/7": () => json(200, docBody(doc({ state }))) });
    renderAt("/knowledge/documents/7");

    expect(await screen.findByText(message)).toBeInTheDocument();
    expect(texts(urls)).toEqual([]);
  });

  it("shows a failed document's reason", async () => {
    serve({
      "/api/documents/7": () =>
        json(200, docBody(doc({ state: "failed", failure_reason: "cannot be parsed" }))),
    });
    renderAt("/knowledge/documents/7");

    expect(
      await screen.findByText("The text could not be extracted: cannot be parsed."),
    ).toBeInTheDocument();
  });

  it("says when the document does not exist", async () => {
    const urls = serve({});
    renderAt("/knowledge/documents/404");

    expect(await screen.findByText("Document not found")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Back to Knowledge" })).toHaveAttribute(
      "href",
      "/knowledge",
    );
    // A 404 is not retried.
    expect(urls).toEqual(["/api/documents/404"]);
  });

  it.each([["abc"], ["0"], ["07"], ["1e3"]])(
    "treats the number %s as not found without asking the server",
    async (id) => {
      const urls = serve({});
      renderAt(`/knowledge/documents/${id}`);

      expect(await screen.findByText("Document not found")).toBeInTheDocument();
      expect(urls).toEqual([]);
    },
  );

  it("shows a load failure with a retry", async () => {
    let fail = true;
    serve({
      "/api/documents/7": () =>
        fail
          ? json(500, { error: { code: "internal", message: "the database broke" } })
          : json(200, docBody(doc())),
      "/api/documents/7/text": () => json(200, text([])),
    });
    renderAt("/knowledge/documents/7");
    const user = userEvent.setup();

    const alert = await screen.findByRole("alert", {}, { timeout: 3000 });
    expect(alert).toHaveTextContent("Could not load the document");
    expect(alert).toHaveTextContent("the database broke");
    fail = false;
    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(
      await screen.findByRole("heading", { level: 2, name: "Payment gateway runbook.md" }),
    ).toHaveFocus();
    expect(await screen.findByText("This document has no text.")).toBeInTheDocument();
  });

  it("says it is loading", () => {
    mockFetch(() => never());
    renderAt("/knowledge/documents/7");

    expect(screen.getByText("Loading the document…")).toBeInTheDocument();
  });
});
