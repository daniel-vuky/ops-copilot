import { describe, expect, it } from "vitest";
import type { Stack } from "../api/types";
import { meQueryKey, queryClient } from "../app/queryClient";
import { json, mockFetch, testMe } from "../test/fetch";
import { projectsQueryKey } from "./api";
import {
  addStackPackage,
  fetchStack,
  removeStackFile,
  removeStackPackage,
  stackQueryKey,
  uploadStackFile,
} from "./stackApi";

/** stack is a minimal answer of every stack route. */
const stack: Stack = { package_count: 0, display_tz: "UTC", files: [], packages: [] };

/** record stubs fetch with a 200 stack answer and records every request's init. */
function record() {
  queryClient.setQueryData(meQueryKey, testMe);
  const inits: RequestInit[] = [];
  const calls = mockFetch((_url, init) => {
    inits.push(init);
    return json(200, stack);
  });
  return { calls, inits };
}

describe("stack routes", () => {
  it("stackQueryKey sits under the projects key, one per project", () => {
    expect(stackQueryKey(2).slice(0, projectsQueryKey.length)).toEqual([...projectsQueryKey]);
    expect(stackQueryKey(2)).not.toEqual(stackQueryKey(3));
  });

  it("GET /api/projects/{id}/stack reads the stack", async () => {
    const { calls } = record();
    expect(await fetchStack(2)).toEqual(stack);
    expect(calls[0]).toMatchObject({ url: "/api/projects/2/stack", method: "GET" });
  });

  it("POST /api/projects/{id}/stack/files sends one multipart part named file", async () => {
    const { calls, inits } = record();
    const file = new File(["{}"], "package-lock.json", { type: "application/json" });
    expect(await uploadStackFile(2, file)).toEqual(stack);
    expect(calls[0]).toMatchObject({ url: "/api/projects/2/stack/files", method: "POST" });
    expect(calls[0].headers.get("X-CSRF-Token")).toBe(testMe.csrfToken);
    // The browser sets the multipart Content-Type with its boundary.
    expect(calls[0].headers.get("Content-Type")).toBeNull();
    const body = inits[0].body as FormData;
    expect(body).toBeInstanceOf(FormData);
    expect([...body.keys()]).toEqual(["file"]);
    expect((body.get("file") as File).name).toBe("package-lock.json");
  });

  it("DELETE /api/projects/{id}/stack/files/{fileID} removes a file", async () => {
    const { calls } = record();
    await removeStackFile(2, 7);
    expect(calls[0]).toMatchObject({ url: "/api/projects/2/stack/files/7", method: "DELETE" });
    expect(calls[0].headers.get("X-CSRF-Token")).toBe(testMe.csrfToken);
  });

  it("POST /api/projects/{id}/stack/packages sends one JSON object", async () => {
    const { calls, inits } = record();
    await addStackPackage(2, { ecosystem: "Other", name: "nginx", version: "1.24.0" });
    expect(calls[0]).toMatchObject({ url: "/api/projects/2/stack/packages", method: "POST" });
    expect(calls[0].headers.get("Content-Type")).toBe("application/json");
    expect(calls[0].headers.get("X-CSRF-Token")).toBe(testMe.csrfToken);
    expect(JSON.parse(inits[0].body as string)).toEqual({
      ecosystem: "Other",
      name: "nginx",
      version: "1.24.0",
    });
  });

  it("DELETE /api/projects/{id}/stack/packages/{packageID} removes a hand entry", async () => {
    const { calls } = record();
    await removeStackPackage(2, 9);
    expect(calls[0]).toMatchObject({ url: "/api/projects/2/stack/packages/9", method: "DELETE" });
  });
});
