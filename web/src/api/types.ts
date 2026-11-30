// Hand-written types of the server's JSON (ADR 0001 §13: no generated API
// types). They follow the UC-01 contract of ADR 0007.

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

/** DocumentState is where a document is in its extraction (ADR 0008 §4). */
export type DocumentState = "extracting" | "extracted" | "no_text" | "failed";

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
