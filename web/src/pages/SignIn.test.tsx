import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { queryClient } from "../app/queryClient";
import { json, mockFetch, never } from "../test/fetch";
import { SignIn } from "./SignIn";

/** Renders SignIn alone with the app's query cache. */
function renderSignIn(focusTitle = false) {
  return render(
    <QueryClientProvider client={queryClient}>
      <SignIn focusTitle={focusTitle} />
    </QueryClientProvider>,
  );
}

/** The refused banner text from the spec. */
const refusedText =
  "Not on the allowlist. linh.pham@example.com can't sign in. Ask an admin to add this email, or sign in with another account.";

describe("SignIn", () => {
  afterEach(() => {
    window.history.replaceState(null, "", "/");
  });

  it("links to the Google start route with the current path and query", () => {
    window.history.replaceState(null, "", "/cve/findings/7?tab=a b&x=1/2");
    mockFetch(() => json(200, { state: "none" }));
    renderSignIn();

    const link = screen.getByRole("link", { name: "Sign in with Google" });
    expect(link).toHaveAttribute(
      "href",
      "/oauth/google/start?return_to=" +
        encodeURIComponent("/cve/findings/7?tab=a%20b&x=1/2"),
    );
    expect(link).toHaveClass("btn", "btn-google");
  });

  it("links with return_to=%2F at the root", () => {
    mockFetch(() => json(200, { state: "none" }));
    renderSignIn();
    expect(screen.getByRole("link", { name: "Sign in with Google" })).toHaveAttribute(
      "href",
      "/oauth/google/start?return_to=%2F",
    );
  });

  it("shows the title, subtitle, hint and brand panel", () => {
    mockFetch(() => json(200, { state: "none" }));
    renderSignIn();

    expect(
      screen.getByRole("heading", { level: 1, name: "Sign in to Ops Copilot" }),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Use the Google account an admin added to the allowlist."),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        "Only people on the allowlist can sign in. Apps such as Claude Code connect separately and ask for your consent first.",
      ),
    ).toHaveClass("hint");
    expect(screen.getByText("Internal tool")).toBeInTheDocument();
    expect(document.title).toBe("Sign in · Ops Copilot");
  });

  it("does not move focus on a first load", () => {
    mockFetch(() => json(200, { state: "none" }));
    renderSignIn();
    const title = screen.getByRole("heading", { level: 1, name: "Sign in to Ops Copilot" });
    expect(title).not.toHaveFocus();
    expect(document.activeElement).toBe(document.body);
  });

  it("focuses its title when it replaces the shell", () => {
    mockFetch(() => json(200, { state: "none" }));
    renderSignIn(true);
    const title = screen.getByRole("heading", { level: 1, name: "Sign in to Ops Copilot" });
    expect(title).toHaveFocus();
    expect(title).toHaveAttribute("tabindex", "-1");
  });

  it("reads the outcome from /oauth/google/result with a plain same-origin GET", async () => {
    const calls = mockFetch(() => json(200, { state: "none" }));
    renderSignIn();
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].url).toBe("/oauth/google/result");
    expect(calls[0].method).toBe("GET");
    expect(calls[0].headers.has("X-CSRF-Token")).toBe(false);
  });

  it("shows the refused banner with the email", async () => {
    mockFetch(() => json(200, { state: "refused", email: "linh.pham@example.com" }));
    renderSignIn();

    const banner = await screen.findByRole("alert");
    expect(banner).toHaveClass("banner");
    expect(banner).toHaveTextContent(refusedText);
    expect(banner.textContent?.replace(/\s+/g, " ").trim()).toBe(refusedText);
  });

  it("renders the refused email as text", async () => {
    mockFetch(() => json(200, { state: "refused", email: "<b>x</b>@example.com" }));
    renderSignIn();
    const banner = await screen.findByRole("alert");
    expect(banner).toHaveTextContent("<b>x</b>@example.com can't sign in.");
    expect(banner.querySelector("b")).toBeNull();
  });

  it("shows the failure banner", async () => {
    mockFetch(() => json(200, { state: "failed" }));
    renderSignIn();

    const banner = await screen.findByRole("alert");
    expect(banner).toHaveClass("banner");
    expect(banner.textContent?.replace(/\s+/g, " ").trim()).toBe(
      "Sign-in didn't finish. Try again.",
    );
  });

  it.each([
    ["none", () => json(200, { state: "none" })],
    ["a refused outcome without an email", () => json(200, { state: "refused" })],
    ["an unknown state", () => json(200, { state: "weird" })],
    ["a server error", () => json(500, { state: "failed" })],
    ["a network error", () => Promise.reject(new TypeError("Failed to fetch"))],
  ])("shows no banner for %s", async (_name, answer) => {
    const calls = mockFetch(answer);
    renderSignIn();
    await waitFor(() => expect(calls).toHaveLength(1));
    // Let the query settle before checking that nothing appeared.
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("shows no banner while the outcome loads", () => {
    mockFetch(() => never());
    renderSignIn();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByRole("link", { name: "Sign in with Google" })).toBeInTheDocument();
  });
});
