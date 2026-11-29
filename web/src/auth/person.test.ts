import { describe, expect, it } from "vitest";
import { initials, roleLabel } from "./person";

describe("initials", () => {
  it.each([
    ["Ada Lovelace", "ada@example.com", "AL"],
    ["ada lovelace", "ada@example.com", "AL"],
    ["Ada King Lovelace", "ada@example.com", "AK"],
    ["  Ada   Lovelace  ", "ada@example.com", "AL"],
    ["Ada", "ada@example.com", "A"],
    ["Đức Nguyễn", "duc@example.com", "ĐN"],
    ["", "grace.hopper@example.com", "GR"],
    ["   ", "grace.hopper@example.com", "GR"],
    ["", "g.hopper@example.com", "GH"],
    ["", "x@example.com", "X"],
    ["", "1st.dev@example.com", "1S"],
    ["", "", "?"],
    ["(Ada) Lovelace", "ada@example.com", "AL"],
    ["— Ada Lovelace", "ada@example.com", "AL"],
    ["e\u0301mile Zola", "emile@example.com", "\u00c9Z"],
    ["!!! ???", "grace.hopper@example.com", "GR"],
  ])("initials(%j, %j) is %j", (name, email, want) => {
    expect(initials(name, email)).toBe(want);
  });
});

describe("roleLabel", () => {
  it("maps each role to its label", () => {
    expect(roleLabel("admin")).toBe("Admin");
    expect(roleLabel("member")).toBe("Member");
  });
});
