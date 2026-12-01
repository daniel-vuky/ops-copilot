import { describe, expect, it } from "vitest";
import { meQueryKey, queryClient } from "../app/queryClient";
import { ApiError } from "../api/client";
import { json, mockFetch, testMe } from "../test/fetch";
import {
  createProject,
  errorField,
  fromLines,
  parseSelection,
  sameList,
  setRecipients,
  setRepositories,
  toLines,
  updateProject,
} from "./api";

/** project is a minimal answer of a project write. */
const project = {
  id: 2,
  name: "Payments",
  builtin: false,
  newrelic_apps: [],
  resource_groups: [],
  repositories: [],
  recipients: [],
  created_at: "2026-12-01T09:00:00Z",
  updated_at: "2026-12-01T09:00:00Z",
};

/** writeCalls stubs fetch with a 200 project answer and records method, URL, body and CSRF header. */
function writeCalls() {
  queryClient.setQueryData(meQueryKey, testMe);
  const bodies: unknown[] = [];
  const calls = mockFetch((_url, init) => {
    bodies.push(JSON.parse(init.body as string));
    return json(200, project);
  });
  return { calls, bodies };
}

describe("project writes", () => {
  it("POST /api/projects sends every core member", async () => {
    const { calls, bodies } = writeCalls();
    await createProject({ name: "Payments", newrelic_apps: ["pay-api"], resource_groups: [] });
    expect(calls[0]).toMatchObject({ url: "/api/projects", method: "POST" });
    expect(calls[0].headers.get("X-CSRF-Token")).toBe(testMe.csrfToken);
    expect(bodies[0]).toEqual({ name: "Payments", newrelic_apps: ["pay-api"], resource_groups: [] });
  });

  it("PUT /api/projects/{id} sends every core member", async () => {
    const { calls, bodies } = writeCalls();
    await updateProject(2, { name: "Pay", newrelic_apps: [], resource_groups: ["rg-pay"] });
    expect(calls[0]).toMatchObject({ url: "/api/projects/2", method: "PUT" });
    expect(bodies[0]).toEqual({ name: "Pay", newrelic_apps: [], resource_groups: ["rg-pay"] });
  });

  it("PUT repositories and recipients send their one member", async () => {
    const { calls, bodies } = writeCalls();
    await setRepositories(2, ["acme/pay"]);
    await setRecipients(1, ["ops@example.com"]);
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "PUT /api/projects/2/repositories",
      "PUT /api/projects/1/recipients",
    ]);
    expect(bodies).toEqual([{ repositories: ["acme/pay"] }, { recipients: ["ops@example.com"] }]);
  });
});

describe("parseSelection", () => {
  it.each([
    [null, { kind: "none" }],
    ["", { kind: "none" }],
    ["new", { kind: "new" }],
    ["1", { kind: "id", id: 1 }],
    ["42", { kind: "id", id: 42 }],
    ["0", { kind: "invalid" }],
    ["01", { kind: "invalid" }],
    ["+2", { kind: "invalid" }],
    ["-2", { kind: "invalid" }],
    ["2.0", { kind: "invalid" }],
    ["abc", { kind: "invalid" }],
    ["99999999999999999999", { kind: "invalid" }],
  ])("%j is %j", (value, want) => {
    expect(parseSelection(value)).toEqual(want);
  });
});

describe("lines", () => {
  it("splits on any line ending, trims and drops blank lines, keeping commas", () => {
    expect(toLines("  pay-api \r\n\ncheckout, web\r  \nrg-1\n")).toEqual([
      "pay-api",
      "checkout, web",
      "rg-1",
    ]);
    expect(toLines("")).toEqual([]);
  });

  it("joins a list one entry per line", () => {
    expect(fromLines(["a", "b"])).toBe("a\nb");
    expect(fromLines([])).toBe("");
  });

  it("compares lists in order", () => {
    expect(sameList(["a", "b"], ["a", "b"])).toBe(true);
    expect(sameList(["a", "b"], ["b", "a"])).toBe(false);
    expect(sameList(["a"], ["a", "b"])).toBe(false);
  });
});

describe("errorField", () => {
  it("names a known field", () => {
    const err = new ApiError(409, "duplicate", "taken", { field: "resource_groups", entry: "rg" });
    expect(errorField(err)).toBe("resource_groups");
  });

  it("is null for an unknown field, no field, or another error", () => {
    expect(errorField(new ApiError(400, "bad_request", "x", { field: "declared_stack" }))).toBeNull();
    expect(errorField(new ApiError(403, "forbidden", "x"))).toBeNull();
    expect(errorField(new Error("x"))).toBeNull();
  });
});
