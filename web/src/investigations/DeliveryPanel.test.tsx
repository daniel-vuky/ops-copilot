import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type {
  DeliveryChannel,
  DeliveryState,
  InvestigationRunDetail,
  InvestigationRunState,
  RunDelivery,
} from "../api/types";
import { DeliveryPanel } from "./DeliveryPanel";

const at = "2026-12-25T02:36:00Z";
const atText = "25 Dec 2026 09:36";
const emailLabel = "Email to the project's recipients";
const addresses = "lan@example.org, mia@example.org";

/** email builds the email channel: sent to two recipients. */
function email(over: Partial<DeliveryChannel> = {}): DeliveryChannel {
  return {
    channel: "email",
    target: "smtp.example.test:587 · ops@example.test",
    recipients: ["lan@example.org", "mia@example.org"],
    skipped: [],
    state: "sent",
    attempts: 1,
    at,
    ...over,
  };
}

/** chat builds the Chat channel: sent. */
function chat(over: Partial<DeliveryChannel> = {}): DeliveryChannel {
  return {
    channel: "chat",
    target: "space AAAA",
    recipients: [],
    skipped: [],
    state: "sent",
    attempts: 1,
    at,
    ...over,
  };
}

/** showPanel renders the panel of run 2, in state, with delivery, and returns its section. */
function showPanel(
  delivery: Partial<RunDelivery>,
  state: InvestigationRunState = "reported",
): HTMLElement {
  const run: InvestigationRunDetail = {
    number: 2,
    origin: "alert",
    requested_by: null,
    state,
    end_reason: null,
    stopped_by: null,
    stop_requested_at: null,
    created_at: "2026-12-25T02:31:00Z",
    started_at: null,
    finished_at: null,
    spend: { tokens: 0, turns: 0, running_ms: 0 },
    report: { summary: null, finding: null, fix: null, fix_kind: null },
    steps_omitted: 0,
    steps: [],
    delivery: {
      requested_by: null,
      requested_at: null,
      channels: [email(), chat()],
      ...delivery,
    },
  };
  render(<DeliveryPanel run={run} displayTZ="Asia/Ho_Chi_Minh" />);
  return screen.getByRole("region", { name: "Report delivery" });
}

/** rows are the channels' rows, without the lists inside them. */
function rows(panel: HTMLElement): HTMLElement[] {
  return Array.from(panel.querySelectorAll<HTMLElement>("li.li"));
}

/** pill is the row's pill. */
function pill(row: HTMLElement): Element | null {
  return row.querySelector(".pill");
}

describe("DeliveryPanel", () => {
  it("has one row per channel, email then chat, under its heading", () => {
    const panel = showPanel({});

    expect(panel.tagName).toBe("SECTION");
    expect(panel).toHaveClass("glass");
    expect(within(panel).getByRole("heading", { level: 2, name: "Report delivery" })).toHaveClass(
      "card-t",
    );
    expect(rows(panel).map((r) => r.textContent)).toEqual([
      `Sent${emailLabel} · ${addresses}${atText}`,
      `SentGoogle Chat · space AAAA${atText}`,
    ]);
  });

  // The text of a row is its pill, its channel, then what stands beside them.
  it.each<
    [string, InvestigationRunState, Partial<DeliveryChannel>, string, string, string]
  >([
    ["waiting, open", "investigating", { state: "waiting", attempts: 0, at: null }, "p-neutral", "Waiting", "when done"],
    ["waiting, final", "reported", { state: "waiting", attempts: 0, at: null }, "p-neutral", "Waiting", ""],
    ["retrying", "reported", { state: "retrying", attempts: 2 }, "p-warning", "Retrying · 2 failed", atText],
    ["sent", "reported", { state: "sent" }, "p-success", "Sent", atText],
    ["failed", "reported", { state: "failed", attempts: 4 }, "p-danger", "Failed", atText],
    ["not_sent", "stopped", { state: "not_sent", attempts: 0, at: null }, "p-neutral", "Not sent", ""],
    ["any other", "reported", { state: "paused" as DeliveryState }, "p-neutral", "paused", ""],
  ])("shows %s on both channels", (_name, run, over, className, text, beside) => {
    const [mail, space] = rows(showPanel({ channels: [email(over), chat(over)] }, run));

    expect(pill(mail)).toHaveClass("pill", className);
    expect(pill(mail)?.textContent).toBe(text);
    expect(mail.textContent).toBe(`${text}${emailLabel} · ${addresses}${beside}`);
    expect(pill(space)).toHaveClass("pill", className);
    expect(space.textContent).toBe(`${text}Google Chat · space AAAA${beside}`);
  });

  it("shows skipped with why and when", () => {
    const [mail] = rows(showPanel({ channels: [email({ state: "skipped" }), chat()] }));

    expect(pill(mail)).toHaveClass("p-neutral");
    expect(mail.textContent).toBe(
      `Not sent${emailLabel} · ${addresses}no recipient may receive mail · ${atText}`,
    );
  });

  it("shows no_recipients with why, and no address", () => {
    const none = email({ state: "no_recipients", recipients: [], attempts: 0, at: null });
    const [mail] = rows(showPanel({ channels: [none, chat()] }, "queued"));

    expect(pill(mail)).toHaveClass("p-neutral");
    expect(mail.textContent).toBe(`Not sent${emailLabel}the project has no recipients`);
  });

  it("shows not_configured with no target, and an open run's recipients all the same", () => {
    const off = { state: "not_configured", target: null, attempts: 0, at: null } as const;
    const [mail, space] = rows(showPanel({ channels: [email(off), chat(off)] }, "investigating"));

    expect(pill(mail)).toHaveClass("p-neutral");
    expect(mail.textContent).toBe(`Not configured${emailLabel} · ${addresses}`);
    expect(pill(space)).toHaveClass("p-neutral");
    expect(space.textContent).toBe("Not configuredGoogle Chat");
  });

  it("lists the recipients left out under their row, with why", () => {
    const skipped = [
      { email: "mia@example.org", reason: "not_allowed" },
      { email: "nam@example.org", reason: "550 5.1.1" },
    ];
    const [mail, space] = rows(showPanel({ channels: [email({ skipped }), chat()] }));

    expect(within(mail).getAllByRole("listitem").map((li) => li.textContent)).toEqual([
      "mia@example.org: not on the allowlist",
      "nam@example.org: refused",
    ]);
    expect(within(space).queryByRole("list")).toBeNull();
  });

  it("has no list when nobody was left out", () => {
    const [mail] = rows(showPanel({}));
    expect(within(mail).queryByRole("list")).toBeNull();
  });

  it("says who resent the report, and when", () => {
    const panel = showPanel({
      requested_by: "nam@example.org",
      requested_at: "2026-12-25T03:10:00Z",
    });
    expect(panel).toHaveTextContent("Resent by nam@example.org · 25 Dec 2026 10:10");
  });

  it("says nothing of a resend for the automatic send", () => {
    expect(showPanel({})).not.toHaveTextContent("Resent");
  });

  it("shows markup in every value as text, each isolated", () => {
    const markup = '<img src="https://example.test/x.png">@example.org';
    const panel = showPanel({
      requested_by: markup,
      requested_at: at,
      channels: [
        email({ recipients: [markup], skipped: [{ email: markup, reason: "invalid" }] }),
        chat({ target: markup }),
      ],
    });

    const shown = within(panel).getAllByText(markup);
    expect(shown.map((e) => e.tagName)).toEqual(["BDI", "BDI", "BDI", "BDI"]);
    expect(panel.querySelector("img, a")).toBeNull();
  });
});
