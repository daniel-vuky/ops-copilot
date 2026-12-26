// Hand-written types of the server's JSON (ADR 0001 §13: no generated API
// types). They follow the UC-01 contract of ADR 0007, the document
// contracts of ADR 0008 and ADR 0010, and the projects and webhooks
// contracts of ADR 0012.

/** Role is the role ADMIN_EMAILS gives a person, computed on every request. */
export type Role = "admin" | "member";

/** Me is the answer of GET /api/me: the signed-in person, the CSRF token and PUBLIC_URL. */
export type Me = {
  email: string;
  name: string;
  role: Role;
  /** csrfToken goes in the X-CSRF-Token header of every non-GET /api request (ADR 0007 §5). */
  csrfToken: string;
  /** publicUrl is PUBLIC_URL, the external origin the claude mcp add command names (ADR 0014 decision 11). */
  publicUrl: string;
};

/** SigninResult is the answer of GET /oauth/google/result (ADR 0007 §2). */
export type SigninResult = {
  state: "refused" | "failed" | "none";
  /** email is the refused address; set only when state is "refused". */
  email?: string;
};

/**
 * ErrorEnvelope is the body of every /api error (ADR 0007 §6). The projects
 * routes add field and entry, naming the request member and the refused value
 * (ADR 0012 §4).
 */
export type ErrorEnvelope = {
  error: { code: string; message: string; field?: string; entry?: string };
};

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

// ---------- Projects (ADR 0012 §1–4, §14) ----------

/** ProjectField is a request member a project error can name in error.field (ADR 0012 §4). */
export type ProjectField = "name" | "newrelic_apps" | "resource_groups" | "repositories" | "recipients";

/** ProjectSummary is one row of GET /api/projects: a project and the length of each list. */
export type ProjectSummary = {
  id: number;
  /** name is always shown as text. */
  name: string;
  /** builtin is true only for "Unassigned" (ADR 0012 §1). */
  builtin: boolean;
  newrelic_app_count: number;
  resource_group_count: number;
  repository_count: number;
  recipient_count: number;
  /** alert_count is the number of investigations of the project (ADR 0015 §13). */
  alert_count: number;
};

/** ProjectsResponse is the answer of GET /api/projects: "Unassigned" first, then by name. */
export type ProjectsResponse = { projects: ProjectSummary[] };

/**
 * Project is the answer of GET /api/projects/{id}, POST /api/projects and
 * each PUT: the project with all its lists, never null (a member reads
 * repositories and recipients too).
 */
export type Project = {
  id: number;
  name: string;
  builtin: boolean;
  newrelic_apps: string[];
  resource_groups: string[];
  repositories: string[];
  /** recipients are stored normalised (ADR 0012 §1). */
  recipients: string[];
  /** created_at and updated_at are RFC 3339 times in UTC. */
  created_at: string;
  updated_at: string;
};

/** ProjectCoreBody is the body of POST /api/projects and PUT /api/projects/{id}; every member is required. */
export type ProjectCoreBody = {
  name: string;
  newrelic_apps: string[];
  resource_groups: string[];
};

// ---------- Declared stacks (ADR 0016 §2–3, §12, §14) ----------

/** StackEcosystem is the ecosystem of a stack file (ADR 0016 §3). */
export type StackEcosystem = "npm" | "Packagist" | "Go" | "PyPI";

/** HandEcosystem is the ecosystem of a hand entry: Other is never scanned (ADR 0016 §12). */
export type HandEcosystem = StackEcosystem | "Other";

/** StackFile is one uploaded file of a project's stack. */
export type StackFile = {
  id: number;
  /** name is one of the eight accepted names (ADR 0016 §3). */
  name: string;
  ecosystem: StackEcosystem;
  package_count: number;
  /** guessed is true when at least one of its packages has a guessed version (ADR 0016 §5). */
  guessed: boolean;
  /** uploaded_at is an RFC 3339 time in UTC. */
  uploaded_at: string;
};

/** StackPackage is one hand entry of a project's stack. */
export type StackPackage = {
  id: number;
  ecosystem: HandEcosystem;
  /** name and version are always shown as text. */
  name: string;
  version: string;
  /** scanned is false only for Other. */
  scanned: boolean;
};

/**
 * Stack is the answer of GET /api/projects/{id}/stack and of every stack
 * write (ADR 0016 §14). package_count is the files' counts plus the hand
 * entries; packages are the hand entries only.
 */
export type Stack = {
  package_count: number;
  /** display_tz is the IANA zone dates are shown in (DISPLAY_TZ). */
  display_tz: string;
  files: StackFile[];
  packages: StackPackage[];
};

/** StackPackageBody is the body of POST /api/projects/{id}/stack/packages; every member is required. */
export type StackPackageBody = {
  ecosystem: HandEcosystem;
  name: string;
  version: string;
};

// ---------- Webhook URLs (ADR 0012 §5–8, §15) ----------

/** WebhookSource is a source that posts alerts to /hooks/<source>/<token> (ADR 0012 §5). */
export type WebhookSource = "newrelic" | "azure";

/** WebhookState says whether a source has a current token. */
export type WebhookState = "set" | "not_set";

/** Webhook is one source of GET /api/webhooks (ADR 0012 §8). */
export type Webhook = {
  source: WebhookSource;
  state: WebhookState;
  /**
   * path_hint is the masked path, as "/hooks/azure/•••••02fe": the token's
   * last 4 characters only. null when state is "not_set".
   */
  path_hint: string | null;
  /** last_accepted_at is an RFC 3339 time in UTC, or null when no request was accepted. */
  last_accepted_at: string | null;
};

/** WebhooksResponse is the answer of GET /api/webhooks (admins only), New Relic first. */
export type WebhooksResponse = {
  webhooks: Webhook[];
  /** display_tz is the IANA zone times are shown in (DISPLAY_TZ, ADR 0001 §2). */
  display_tz: string;
};

/**
 * WebhookURLResponse is the answer of POST /api/webhooks/{source}: the full
 * URL with the new token, returned this once (ADR 0012 §6). It is kept only
 * in the Webhooks panel's state while the dialog shows it.
 */
export type WebhookURLResponse = { url: string };

// ---------- MCP connections and API keys (ADR 0014 decisions 8, 9, 11) ----------

/**
 * McpConnection is one live connection of GET /api/connections (ADR 0014
 * decision 9): an app that connected to /mcp through the OAuth server.
 */
export type McpConnection = {
  id: number;
  /** app is the name the client registered, "" when it gave none; shown as text only. */
  app: string;
  /** redirect_host is the host[:port] of the app's redirect URI, in lower case. */
  redirect_host: string;
  /** loopback says the redirect goes to this machine (a local app such as Claude Code). */
  loopback: boolean;
  /** email is the person who connected the app. */
  email: string;
  /** created_at, last_used_at and expires_at are RFC 3339 times in UTC; last_used_at is null when never used. */
  created_at: string;
  last_used_at: string | null;
  expires_at: string;
};

/** ConnectionsResponse is the answer of GET /api/connections: own, or everyone's for an admin. */
export type ConnectionsResponse = {
  connections: McpConnection[];
  /** display_tz is the IANA zone times are shown in (DISPLAY_TZ, ADR 0001 §2). */
  display_tz: string;
};

/** ApiKey is one live key of GET /api/keys (ADR 0014 decision 8): never the key itself. */
export type ApiKey = {
  id: number;
  name: string;
  /** owner is the email of the person who created the key. */
  owner: string;
  /** prefix is "oc_" and the next 4 characters of the key (ADR 0004 §1). */
  prefix: string;
  /** scope is always "docs:read" (ADR 0002 §13). */
  scope: string;
  /** created_at, last_used_at and expires_at are RFC 3339 times in UTC; last_used_at is null when never used. */
  created_at: string;
  last_used_at: string | null;
  expires_at: string;
};

/** ApiKeysResponse is the answer of GET /api/keys: own, or everyone's for an admin. */
export type ApiKeysResponse = {
  keys: ApiKey[];
  /** display_tz is the IANA zone times are shown in (DISPLAY_TZ, ADR 0001 §2). */
  display_tz: string;
};

/** CreateKeyBody is the body of POST /api/keys; expires_in_days is 1–365. */
export type CreateKeyBody = { name: string; expires_in_days: number };

/**
 * CreatedApiKey is the answer of POST /api/keys: the new key's list fields
 * and the full key, returned this once. It is kept only in the API keys
 * panel's state while the dialog shows it, never in a query or mutation
 * cache (ADR 0014 decision 11).
 */
export type CreatedApiKey = ApiKey & { key: string };

// ---------- Notifications (ADR 0017 decisions 18, 19) ----------

/** NotifyChannel is a notification channel (ADR 0017 decision 1). */
export type NotifyChannel = "email" | "chat";

/**
 * ChannelState is a channel's state from its latest send in sent, retrying
 * or failed: working, retrying or failed; none when there is no such send;
 * not_configured when the channel is not set up.
 */
export type ChannelState = "working" | "retrying" | "failed" | "none" | "not_configured";

/** ChannelStatus is one channel of GET /api/notifications/channels (ADR 0017 decision 18). */
export type ChannelStatus = {
  channel: NotifyChannel;
  configured: boolean;
  /** target is the SMTP host and sender, or the Chat space; null when not configured. Shown as text only. */
  target: string | null;
  state: ChannelState;
  /** failed_attempts is the number of attempts that failed so far, for state "retrying". */
  failed_attempts: number;
  /** last_at is the latest send's update time, RFC 3339 in UTC, or null. */
  last_at: string | null;
  /** pending is true while the channel has a send queued or retrying. */
  pending: boolean;
};

/** ChannelsResponse is the answer of GET /api/notifications/channels, email first. */
export type ChannelsResponse = {
  channels: ChannelStatus[];
  /** display_tz is the IANA zone times are shown in (DISPLAY_TZ, ADR 0001 §2). */
  display_tz: string;
};

/** TestSendResponse is the 202 answer of POST /api/notifications/test (admins only). */
export type TestSendResponse = { send_id: number };

/**
 * ServerConfigResponse is the answer of GET /api/settings/server (ADR 0019
 * decision 2): the read-only server configuration, one member per row. It
 * never holds a credential or an ALLOWED_EMAILS entry that is not an admin.
 */
export type ServerConfigResponse = {
  /** allowed_people is the number of ALLOWED_EMAILS entries. */
  allowed_people: number;
  /** allowed_domains is ALLOWED_DOMAINS, sorted; empty when none. */
  allowed_domains: string[];
  /** admins is ADMIN_EMAILS, sorted; empty when none. */
  admins: string[];
  /**
   * investigator is the mode the runs have, off when the server has no
   * investigator for INVESTIGATOR, and the pinned version of the Claude CLI,
   * null in every mode but cli (ADR 0029 decision 13).
   */
  investigator: { mode: "cli"; cli_version: string } | { mode: "api" | "off"; cli_version: null };
  /** model is MODEL, the model every investigation run asks (ADR 0024 decision 15). */
  model: string;
  /**
   * budget is the Budget per run row: INVESTIGATION_MAX_TOKENS,
   * INVESTIGATION_MAX_TURNS and INVESTIGATION_MAX_MINUTES.
   */
  budget: { tokens: number; turns: number; minutes: number };
  /**
   * concurrency is INVESTIGATION_CONCURRENCY and how many runs may wait
   * (always 20, a build constant).
   */
  concurrency: { running: number; waiting: number };
  /**
   * company_mcp says whether COMPANY_MCP_TOKEN is set and how many tools
   * COMPANY_MCP_TOOLS allows; neither value is sent (ADR 0023 decision 10).
   */
  company_mcp: { token_set: boolean; allowed_tools: number };
  /**
   * zero_wire is ZERO_WIRE_ENABLED and the last successful feed fetch
   * (RFC 3339 in UTC), null when off or never fetched (ADR 0020 decision 21).
   */
  zero_wire: { enabled: boolean; last_fetched_at: string | null };
  /** display_tz is DISPLAY_TZ, the zone the panel shows times in. */
  display_tz: string;
};

// ---------- CVE findings (ADR 0020 decision 16, ADR 0018 decision 10) ----------

/** CveSeverity is a finding's band (ADR 0001 §8). */
export type CveSeverity = "critical" | "high" | "medium" | "low";

/** CveState is a finding's stored state (ADR 0020 decision 12). */
export type CveState = "open" | "resolved" | "ignored";

/** CveListState is the state filter of the list: New is open and in the latest scan. */
export type CveListState = "open" | "new" | "ignored";

/** CveCounts are the open, new and ignored counts within the project filter. */
export type CveCounts = { open: number; new: number; ignored: number };

/** CveScan is the scan state of the list's header; times are RFC 3339 in UTC. */
export type CveScan = {
  /** last_at is the latest ok scan's finish, or null when none completed. */
  last_at: string | null;
  /** failed_at is the newest scan row's finish when it failed, else null. */
  failed_at: string | null;
  /** next_at is the start of the next daily period, or null when unknown. */
  next_at: string | null;
  /** active is true while a scan is queued or running. */
  active: boolean;
};

/** CveNotScanned is one stack entry no scan queries: an Other entry or one with no version. */
export type CveNotScanned = {
  project_id: number;
  project: string;
  ecosystem: HandEcosystem;
  name: string;
  reason: "other" | "unknown_version";
};

/** CveStack is the server-wide summary of the declared stacks. */
export type CveStack = {
  /** projects is the number of projects with at least one queried package. */
  projects: number;
  /** packages is the number of distinct queried packages. */
  packages: number;
  /** not_scanned_total is the number of entries not scanned; not_scanned lists at most 50. */
  not_scanned_total: number;
  not_scanned: CveNotScanned[];
};

/** CveTiles are the counts of each band within the project filter. */
export type CveTiles = Record<CveSeverity, CveCounts>;

/** CveZeroWireMark is the Zero Wire briefing that names one of a finding's CVE ids. */
export type CveZeroWireMark = {
  slug: string;
  title: string;
  /** reviewed_on is the UTC date of the review, YYYY-MM-DD. */
  reviewed_on: string;
};

/** CveIgnored says who ignored a finding, when (RFC 3339 in UTC) and why. */
export type CveIgnored = { by: string; at: string; reason: string };

/** CveFinding is one finding of the list or of its own page. Every string is shown as text. */
export type CveFinding = {
  id: number;
  project_id: number;
  project: string;
  severity: CveSeverity;
  advisory_id: string;
  aliases: string[];
  summary: string;
  ecosystem: StackEcosystem;
  package: string;
  installed: string;
  /** guessed is true when installed was read from a range. */
  guessed: boolean;
  fixed: string | null;
  /** source is the stack file name, or "by_hand" for a hand entry. */
  source: string;
  first_seen_at: string;
  state: CveState;
  /** new is true for an open finding first seen, or found again, in the latest scan. */
  new: boolean;
  resolved_at: string | null;
  ignored: CveIgnored | null;
  zero_wire: CveZeroWireMark | null;
};

/** CveZeroWireState is whether Zero Wire is on and its last successful fetch. */
export type CveZeroWireState = { enabled: boolean; fetched_at: string | null };

/**
 * CveFindingsResponse is the answer of GET /api/cve/findings. stack and
 * tiles are absent on pages after the first (offset > 0).
 */
export type CveFindingsResponse = {
  display_tz: string;
  scan: CveScan;
  stack?: CveStack;
  tiles?: CveTiles;
  counts: CveCounts;
  /** zero_wire.match_count counts the findings in Zero Wire within the state and project filters. */
  zero_wire: CveZeroWireState & { match_count: number };
  findings: CveFinding[];
  total: number;
};

/** CveFindingResponse is the answer of GET /api/cve/findings/{id}. */
export type CveFindingResponse = {
  display_tz: string;
  finding: CveFinding;
  zero_wire: CveZeroWireState;
};

/** CveFindingChange is the answer of an ignore or a reopen. */
export type CveFindingChange = { display_tz: string; finding: CveFinding };

/** CveProjectCount is one project with at least one open finding. */
export type CveProjectCount = { project_id: number; open: number; new: number };

/** CveProjectsResponse is the answer of GET /api/cve/projects, ordered by project id. */
export type CveProjectsResponse = { projects: CveProjectCount[] };

/**
 * CitedDocument is a document a report cites and that has a row: the number
 * N of "doc N", its name and whether it was deleted (ADR 0027 decision 4).
 */
export type CitedDocument = { id: number; name: string; deleted: boolean };

/** InvestigationFilter is which investigations the list holds, by their latest run. */
export type InvestigationFilter = "all" | "open" | "failed";

/** InvestigationRunState is where a run stands (ADR 0024 §5). */
export type InvestigationRunState =
  | "queued"
  | "investigating"
  | "reported"
  | "failed"
  | "stopped"
  | "skipped";

/** InvestigationSummary is an investigation of the list (ADR 0027 decision 3). */
export type InvestigationSummary = {
  id: number;
  severity: string;
  /** title may be empty. */
  title: string;
  source: string;
  project_id: number;
  project: string;
  opened_at: string;
  /** state is the latest run's state; null when there is no run. */
  state: InvestigationRunState | null;
  latest_run: number | null;
};

/** InvestigationsResponse is one page of GET /api/investigations. */
export type InvestigationsResponse = {
  display_tz: string;
  /** counts cover every investigation, whatever the filter. */
  counts: { all: number; open: number; failed: number };
  /** total is the count for the filter. */
  total: number;
  investigations: InvestigationSummary[];
};

/** InvestigationRunSummary is a run of the run history (ADR 0027 decision 4). */
export type InvestigationRunSummary = {
  number: number;
  origin: "alert" | "rerun";
  requested_by: string | null;
  state: InvestigationRunState;
  end_reason: string | null;
  stopped_by: string | null;
  stop_requested_at: string | null;
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
};

/**
 * InvestigationStepPreview is a finished tool call of the selected run.
 * arguments and answer are cut; arguments_more and answer_more say that more
 * follows.
 */
export type InvestigationStepPreview = {
  /** id is the step's own number, never reused; seq starts again with each attempt. */
  id: number;
  seq: number;
  tool: string;
  source: "docs" | "newrelic" | "company" | "other";
  arguments: string;
  arguments_more: boolean;
  outcome: string;
  answer: string;
  answer_more: boolean;
  duration_ms: number;
  /** called_at is when the finished call was recorded (ADR 0026 §1). */
  called_at: string;
};

/** InvestigationStep is a step with its whole arguments and answer (ADR 0027 decision 5). */
export type InvestigationStep = Omit<InvestigationStepPreview, "arguments_more" | "answer_more">;

/**
 * DeliveryState is where a report's delivery on a channel stands (ADR 0030
 * decision 7): that of its send (waiting, retrying, sent, failed, skipped),
 * or why there is none (not_configured, no_recipients, not_sent). waiting is
 * also an open run whose end will send its report.
 */
export type DeliveryState =
  | "waiting"
  | "retrying"
  | "sent"
  | "failed"
  | "skipped"
  | "not_configured"
  | "no_recipients"
  | "not_sent";

/** DeliveryChannel is the delivery of a run's report on one channel. */
export type DeliveryChannel = {
  channel: NotifyChannel;
  /** target is the SMTP host and sender, or the Chat space; null when not configured. Shown as text only. */
  target: string | null;
  /** recipients are the send's, or the project's current ones while the run is open; [] for chat. */
  recipients: string[];
  /** skipped are the recipients the send left out; reason is "not_allowed", "invalid", "refused" or a reply code. */
  skipped: { email: string; reason: string }[];
  state: DeliveryState;
  /** attempts is the send's; for state "retrying", every one of them failed. */
  attempts: number;
  /** at is when the send last changed; null while waiting and with no send. */
  at: string | null;
};

/** RunDelivery is the latest delivery of a run's report, or what stands in for one. */
export type RunDelivery = {
  /** requested_by is who resent the report; it and requested_at are null for the automatic send and for none. */
  requested_by: string | null;
  requested_at: string | null;
  /** channels are email, then chat, whatever is configured. */
  channels: DeliveryChannel[];
};

/** InvestigationRunDetail is the selected run: its spend, report, steps and delivery. */
export type InvestigationRunDetail = InvestigationRunSummary & {
  spend: { tokens: number; turns: number; running_ms: number };
  /** report is provisional while the run is not final; an unset part is null. */
  report: {
    summary: string | null;
    finding: string | null;
    fix: string | null;
    fix_kind: "text" | "diff" | null;
  };
  /** steps_omitted counts the later calls that were not kept. */
  steps_omitted: number;
  steps: InvestigationStepPreview[];
  delivery: RunDelivery;
};

/** InvestigationDetailResponse is the answer of GET /api/investigations/{id}. */
export type InvestigationDetailResponse = {
  display_tz: string;
  /** investigator and budget are the server's current settings, not the run's (ADR 0027 decision 11). */
  investigator: { mode: "cli" | "api" | "off"; model: string };
  budget: { tokens: number; turns: number; minutes: number };
  investigation: InvestigationSummary & {
    /** incident_ref may be empty. */
    incident_ref: string;
    last_event_at: string;
    alert_resolved_at: string | null;
    more_alerts: number;
  };
  /** runs are the newest runs, newest first; runs_total counts them all. */
  runs: InvestigationRunSummary[];
  runs_total: number;
  /** resend_run is the number of the latest finished run with a report; null when there is none (ADR 0030 decision 7). */
  resend_run: number | null;
  /** run is null when the investigation has no run or ?run= names none. */
  run: InvestigationRunDetail | null;
  /** documents are the ones the selected run's report cites. */
  documents: CitedDocument[];
};

/** InvestigationStepResponse is the answer of GET /api/investigations/{id}/runs/{number}/steps/{seq}. */
export type InvestigationStepResponse = { display_tz: string; step: InvestigationStep };

/** InvestigationRunAccepted is the answer of a stop, a rerun or a resend; run.id is the run's own id. */
export type InvestigationRunAccepted = {
  run: { id: number; number: number; state: InvestigationRunState };
};

// ---------- The live shell and the dashboard (ADR 0031 decisions 3, 4) ----------

/** InvestigatorMode is the investigator a deployment runs; off when it has none (ADR 0027 decision 11). */
export type InvestigatorMode = "cli" | "api" | "off";

/** InvestigatorState is whether the investigator can run (ADR 0029 decision 7). */
export type InvestigatorState = "off" | "checking" | "ready" | "disabled";

/** SchedulerState is whether the scheduler starts jobs as it should (ADR 0031 decision 12). */
export type SchedulerState = "running" | "stalled";

/** CompanyMcpState is the last try to reach the company MCP; off when it is not configured (ADR 0023 decision 9). */
export type CompanyMcpState = "off" | "checking" | "reachable" | "unreachable";

/** StatusResponse is the answer of GET /api/status, which the shell polls on every page. */
export type StatusResponse = {
  /** display_tz is the IANA zone times are shown in (DISPLAY_TZ, ADR 0001 §2). */
  display_tz: string;
  investigator: { state: InvestigatorState; mode: InvestigatorMode };
  /** last_run_at is when a job last started, RFC 3339 in UTC; null when none ever did. */
  scheduler: { state: SchedulerState; last_run_at: string | null };
  company_mcp: { state: CompanyMcpState };
  /** secret_filter is always on: the filter has no switch. */
  secret_filter: { state: "on" };
  badges: {
    /** investigating is the number of runs in state investigating. */
    investigating: number;
    /** new_urgent_findings is the number of New findings of severity high or critical. */
    new_urgent_findings: number;
  };
};

/** DashboardRun is a run being investigated, with its spend so far. */
export type DashboardRun = {
  investigation_id: number;
  /** title may be empty. */
  title: string;
  source: string;
  number: number;
  started_at: string | null;
  turns: number;
  tokens: number;
  running_ms: number;
};

/** DashboardAlert is a firing alert event of Recent activity. Every string is shown as text. */
export type DashboardAlert = {
  event_id: number;
  at: string;
  /** severity is the event's own. */
  severity: string;
  investigation_id: number;
  /** title is the investigation's; it may be empty. */
  title: string;
  source: string;
  project_id: number;
  project: string;
  /** first is true for the event that opened the investigation. */
  first: boolean;
  /** state, end_reason, turns and has_fix are the latest run's; state is null when there is no run. */
  state: InvestigationRunState | null;
  end_reason: string | null;
  turns: number;
  has_fix: boolean;
};

/** DashboardFinding is a finding of Recent activity. Every string is shown as text. */
export type DashboardFinding = {
  finding_id: number;
  /** at is the finish of the scan the finding became New in. */
  at: string;
  severity: CveSeverity;
  advisory_id: string;
  package: string;
  installed: string;
  fixed: string | null;
  /** source is the stack file name, or "by_hand" for a hand entry. */
  source: string;
  project_id: number;
  project: string;
  state: CveState;
  /** new is true for an open finding first seen, or found again, in the latest scan. */
  new: boolean;
};

/** DashboardWebhook is an alert source: whether it is set and its last accepted call, never its path. */
export type DashboardWebhook = Pick<Webhook, "source" | "state" | "last_accepted_at">;

/** DashboardChannel is a notification channel, without its target. */
export type DashboardChannel = Pick<
  ChannelStatus,
  "channel" | "state" | "failed_attempts" | "last_at"
>;

/** DashboardResponse is the answer of GET /api/dashboard; times are RFC 3339 in UTC. */
export type DashboardResponse = {
  display_tz: string;
  /** now is the server's clock, which "today" and the last 24 hours are measured from. */
  now: string;
  /** alerts counts the firing alert events of the last 24 hours, by source. */
  alerts: Record<WebhookSource, number>;
  runs: {
    investigating: number;
    queued: number;
    /** limit is INVESTIGATION_CONCURRENCY. */
    limit: number;
    /** current holds at most 8 investigating runs, the latest started first. */
    current: DashboardRun[];
  };
  /** budget is the server's current setting for one run. */
  budget: { tokens: number; turns: number; minutes: number };
  cves: {
    /** new counts the New findings by severity. */
    new: Record<CveSeverity, number>;
    scan: Pick<CveScan, "last_at" | "failed_at" | "active">;
  };
  documents: { count: number; size_bytes: number; without_text: number };
  /** activity holds at most 20 alerts and 20 findings, the newest first. */
  activity: { alerts: DashboardAlert[]; findings: DashboardFinding[] };
  /** webhooks are the alert sources, New Relic first. */
  webhooks: DashboardWebhook[];
  /** channels are the notification channels, email first. */
  channels: DashboardChannel[];
};
