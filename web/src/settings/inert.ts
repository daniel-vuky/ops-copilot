// The page behind a Settings dialog (ADR 0012 §15, ADR 0014 decision 11).

/**
 * makeRestInert marks every child of <body> but host inert, so the page behind
 * the dialog takes no clicks, focus or screen-reader reading, and returns a
 * function that undoes only what it changed.
 */
export function makeRestInert(host: Element | null): () => void {
  const changed: Element[] = [];
  for (const el of Array.from(document.body.children)) {
    if (el !== host && !el.hasAttribute("inert")) {
      el.setAttribute("inert", "");
      changed.push(el);
    }
  }
  return () => {
    for (const el of changed) {
      el.removeAttribute("inert");
    }
  };
}
