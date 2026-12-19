import { afterEach, describe, expect, it, vi } from "vitest";
import { missedSnapshot, resetMissed, setMissed, subscribeMissed } from "./missedWebhooks";

afterEach(() => {
  resetMissed();
});

describe("missedWebhooks", () => {
  it("keeps the same record and notifies nobody when nothing changes", () => {
    const listener = vi.fn();
    const unsubscribe = subscribeMissed(listener);
    const empty = missedSnapshot();

    setMissed("azure", null);
    expect(missedSnapshot()).toBe(empty);
    expect(listener).not.toHaveBeenCalled();

    setMissed("azure", { owner: "ada.lovelace@example.com", text: "note (test)" });
    const set = missedSnapshot();
    expect(set).not.toBe(empty);
    expect(set.azure).toEqual({ owner: "ada.lovelace@example.com", text: "note (test)" });
    expect(listener).toHaveBeenCalledTimes(1);

    setMissed("azure", { owner: "ada.lovelace@example.com", text: "note (test)" });
    expect(missedSnapshot()).toBe(set);
    expect(listener).toHaveBeenCalledTimes(1);

    unsubscribe();
    setMissed("azure", null);
    expect(missedSnapshot().azure).toBeUndefined();
    expect(listener).toHaveBeenCalledTimes(1);
  });
});
