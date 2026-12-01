// Hand-written types of the server's JSON (ADR 0001 §13: no generated API
// types). They follow the UC-01 contract of ADR 0007 and the document
// contracts of ADR 0008 and ADR 0010.

/** Role is the role ADMIN_EMAILS gives a person, computed on every request. */
export type Role = "admin" | "member";

/** Me is the answer of GET /api/me: the signed-in person and the CSRF token. */
export type Me = {
  email: string;
  name: string;
  role: Role;
  /** csrfToken goes in the X-CSRF-Token header of every non-GET /api request (ADR 0007 §5). */
  csrfToken: string;
};

/** SigninResult is the answer of GET /oauth/google/result (ADR 0007 §2). */
export type SigninResult = {
  state: "refused" | "failed" | "none";
  /** email is the refused address; set only when state is "refused". */
  email?: string;
};

/** ErrorEnvelope is the body of every /api error (ADR 0007 §6). */
export type ErrorEnvelope = { error: { code: string; message: string } };

/** DocumentType is a document's file type, read from its name (ADR 0008 §6). */
export type DocumentType = "markdown" | "pdf" | "docx" | "drawio";

/**
 * DocumentState is where a document is in its extraction and indexing (ADR
 * 0008 §4, amended by ADR 0010 §5): extracted is the step between extraction
 * and indexing; indexed, no_text and failed are final.
 */
export type DocumentState = "extracting" | "extracted" | "indexed" | "no_text" | "failed";

/** DocumentJSON is one live document of GET /api/documents, POST and PUT. */
export type DocumentJSON = {
  /** id is the number cited as "doc N". */
  id: number;
  /** name is the client's file name, kept for display and always shown as text. */
  name: string;
  type: DocumentType;
  size_bytes: number;
  state: DocumentState;
  /** failure_reason is one of the fixed reasons; set only when state is "failed". */
  failure_reason?: string;
  /** uploaded_at is an RFC 3339 time in UTC. */
  uploaded_at: string;
  /** uploaded_by is the uploader's email. */
  uploaded_by: string;
  uploaded_by_name: string;
  /** chunk_count is the number of search chunks; 0 in every state but indexed (ADR 0010 §5). */
  chunk_count: number;
  /** deleted_at is an RFC 3339 time in UTC; set only by GET /api/documents/{id} for a deleted document. */
  deleted_at?: string;
};

/** DocumentUsage is the library's size and its limits, in bytes (MB = 2^20). */
export type DocumentUsage = {
  used_bytes: number;
  limit_bytes: number;
  max_file_bytes: number;
};

/** DocumentsResponse is the answer of GET /api/documents. */
export type DocumentsResponse = {
  /** documents are the live documents, newest upload first. */
  documents: DocumentJSON[];
  usage: DocumentUsage;
  /** display_tz is the IANA zone times are shown in (DISPLAY_TZ, ADR 0001 §2). */
  display_tz: string;
};

/** DocumentResponse is the answer of GET /api/documents/{id}, live or deleted. */
export type DocumentResponse = {
  document: DocumentJSON;
  /** display_tz is the IANA zone times are shown in (DISPLAY_TZ, ADR 0001 §2). */
  display_tz: string;
};

/**
 * SnippetSegment is one run of a hit's snippet. The text is folded (ADR 0010
 * §3) and always rendered as text; mark is true for a run that matched.
 */
export type SnippetSegment = { text: string; mark: boolean };

/** SearchHit is one chunk that matched a search (ADR 0010 §4). */
export type SearchHit = {
  document_id: number;
  /** name and type are the document's; the name is always shown as text. */
  name: string;
  type: DocumentType;
  /** page is the number of the page that holds the chunk. */
  page: number;
  /** section is the title of the chunk's section, or "" when it has none. */
  section: string;
  /** start and end are the chunk's byte range in its page's text (ADR 0010 §7). */
  start: number;
  end: number;
  snippet: SnippetSegment[];
  /** score is the negated bm25(), so higher is better. */
  score: number;
};

/** SearchResponse is the answer of GET /api/documents/search?q=: at most 20 hits, best first. */
export type SearchResponse = { hits: SearchHit[] };

/** TextCursor is where a read of a document's text starts: a page and a byte offset in it. */
export type TextCursor = { page: number; offset: number };

/** TextPart is a run of one page's text (ADR 0010 §7). */
export type TextPart = {
  page: number;
  /** title is the page's title, or "" when it has none. */
  title: string;
  /** offset is the byte offset of text in the page's text. */
  offset: number;
  text: string;
};

/** TextResponse is the answer of GET /api/documents/{id}/text: next is null at the end. */
export type TextResponse = { parts: TextPart[]; next: TextCursor | null };
