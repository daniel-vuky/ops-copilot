// Vitest setup: jest-dom matchers, a clean DOM, the real fetch, no spy left
// in place and an empty query cache between tests (the app keeps one
// module-level queryClient).
import "@testing-library/jest-dom/vitest";
import { cleanup } from "@testing-library/react";
import { afterEach, vi } from "vitest";
import { queryClient } from "../app/queryClient";

afterEach(() => {
  cleanup();
  queryClient.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});
