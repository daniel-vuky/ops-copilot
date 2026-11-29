import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { App } from "./app/App";
import { json, mockFetch, testMe } from "./test/fetch";

describe("TestRootRenders", () => {
  it("renders the shell at / with the providers", async () => {
    mockFetch((url) => (url === "/api/me" ? json(200, testMe) : json(404, {})));
    render(<App />);
    expect(await screen.findByRole("heading", { level: 1, name: "Dashboard" })).toBeInTheDocument();
    expect(screen.getByRole("navigation", { name: "Main navigation" })).toBeInTheDocument();
  });
});
