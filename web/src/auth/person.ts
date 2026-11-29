import type { Role } from "../api/types";

/** A letter or digit in any script. */
const letterOrDigit = /[\p{L}\p{N}]/u;

/** firstLetter is the first letter or digit of word, or undefined if it has none. */
function firstLetter(word: string): string | undefined {
  return Array.from(word).find((char) => letterOrDigit.test(char));
}

/**
 * initials is the avatar text of a person: the first letters of the first two
 * words of the name that hold a letter or digit, or, without such a word, the
 * first two letters or digits of the email's local part, upper-cased. Text is
 * NFC-normalised first, so a decomposed accent stays on its letter. It is "?"
 * when neither gives a letter.
 */
export function initials(name: string, email: string): string {
  const words = name.normalize("NFC").trim().split(/\s+/u);
  let chars = words
    .map(firstLetter)
    .filter((char): char is string => char !== undefined)
    .slice(0, 2);
  if (chars.length === 0) {
    const local = email.normalize("NFC").split("@")[0] ?? "";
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
