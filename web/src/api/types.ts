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
