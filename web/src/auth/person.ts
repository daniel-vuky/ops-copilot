import type { Role } from "../api/types";

/** The first character of each word that is a letter or a digit. */
const letterOrDigit = /[\p{L}\p{N}]/u;

/**
 * initials is the avatar text of a person: the first letters of the first two
 * words of the name, or, without a name, the first two letters of the email's
 * local part, upper-cased. It is "?" when neither gives a letter.
 */
export function initials(name: string, email: string): string {
  const words = name.trim().split(/\s+/u).filter((word) => word !== "");
  let chars: string[];
  if (words.length > 0) {
    chars = words.slice(0, 2).map((word) => Array.from(word)[0]);
  } else {
    const local = email.split("@")[0] ?? "";
    chars = Array.from(local)
      .filter((char) => letterOrDigit.test(char))
      .slice(0, 2);
  }
  const text = chars.join("").toUpperCase();
  return text === "" ? "?" : text;
}

/** roleLabel is the text the shell shows for a role. */
export function roleLabel(role: Role): "Admin" | "Member" {
  return role === "admin" ? "Admin" : "Member";
}
