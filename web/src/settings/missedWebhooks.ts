// missedWebhooks keeps, in memory only, what a webhook create or rotate did
// after its Webhooks panel had gone (the admin left Settings while it was in
// flight), so the panel the same admin sees next can say so. A note never
// holds the URL: only who started the request and the text to show. There is
// at most one note per source; every change replaces the whole record, so
// useSyncExternalStore sees a stable snapshot until something changes. A note
// is kept until that source's next create or rotate, or Dismiss.
import type { WebhookSource } from "../api/types";

/** MissedNote is the admin who started the request and what the panel says. */
export type MissedNote = { owner: string; text: string };

/** MissedNotes holds at most one note per source. */
export type MissedNotes = Readonly<Partial<Record<WebhookSource, MissedNote>>>;

let notes: MissedNotes = {};
const listeners = new Set<() => void>();

/** notify tells every subscriber that the record has changed. */
function notify() {
  for (const listener of listeners) {
    listener();
  }
}

/**
 * setMissed sets the note of source, or removes it when note is null. It
 * replaces the record with a new object and notifies the subscribers; when
 * nothing changes it keeps the same record and notifies nobody.
 */
export function setMissed(source: WebhookSource, note: MissedNote | null): void {
  const current = notes[source];
  if (note === null) {
    if (current === undefined) {
      return;
    }
    const next = { ...notes };
    delete next[source];
    notes = next;
  } else {
    if (current !== undefined && current.owner === note.owner && current.text === note.text) {
      return;
    }
    notes = { ...notes, [source]: note };
  }
  notify();
}

/** subscribeMissed calls onChange after every change; the result unsubscribes. */
export function subscribeMissed(onChange: () => void): () => void {
  listeners.add(onChange);
  return () => {
    listeners.delete(onChange);
  };
}

/** missedSnapshot is the current record: the same object until it changes. */
export function missedSnapshot(): MissedNotes {
  return notes;
}

/** resetMissed empties the record and notifies the subscribers (for tests). */
export function resetMissed(): void {
  notes = {};
  notify();
}
