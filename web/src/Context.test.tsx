import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { readFileSync } from "node:fs";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ACTION_TONE } from "./ActionHistory";
import { App } from "./App";
import { setToken } from "./auth";
import { json, kase, stub, type Handler } from "./test-helpers";

const PAYMENTS = [
  { event_id: "e1", amount_minor: 150, currency: "USD", device_id: "dev-a", occurred_at: "2026-01-02T09:59:00Z", ingested_at: "2026-01-02T09:59:00Z" },
  { event_id: "e2", amount_minor: 123456, currency: "USD", device_id: null, occurred_at: "2026-01-02T09:58:00Z", ingested_at: "2026-01-02T09:58:00Z" },
];

function action(over: Record<string, unknown> = {}) {
  return {
    id: "a1",
    case_id: "c1",
    account_id: "acct-9",
    kind: "freeze",
    state: "requested",
    requested_by: "analyst-1",
    decided_by: null,
    decision_reason: null,
    requested_at: "2026-01-02T10:06:00Z",
    decided_at: null,
    executed_at: null,
    ...over,
  };
}

// The copy buttons and the identifiers of a linked-account item, in document order.
function idsOf(li: HTMLElement) {
  return {
    buttons: within(li).getAllByRole("button").map((b) => b.getAttribute("aria-label")),
    codes: [...li.querySelectorAll("code")].map((c) => c.textContent),
  };
}

function account(over: Record<string, unknown> = {}) {
  return {
    account_id: "acct-9",
    status: "active",
    payments: PAYMENTS,
    devices: [],
    linked_accounts: [
      { account_id: "acct-linked", shared_devices: ["dev-a", "dev-b"] },
      { account_id: "acct-other", shared_devices: ["dev-c"] },
    ],
    ...over,
  };
}

function backend(over: { account?: Response | Promise<Response>; actions?: Response | Promise<Response> } = {}): Handler {
  return (url) => {
    switch (url.pathname) {
      case "/v1/cases":
        return json({ cases: [kase] });
      case "/v1/cases/c1":
        return json(kase);
      case "/v1/cases/c1/events":
        return json({ events: [{ id: 1, type: "created", actor: "scorer", payload: {}, at: "2026-01-02T10:00:00Z" }] });
      case "/v1/cases/c1/account":
        return over.account ?? json(account());
      case "/v1/cases/c1/recommendation":
        return json({ recommendation: null });
      case "/v1/cases/c1/actions":
        return over.actions ?? json({ actions: [action()] });
    }
    return json({ error: "not found" }, 404);
  };
}

beforeEach(() => {
  setToken("dev-token-analyst-1");
  window.location.hash = "#/cases/c1";
  Element.prototype.scrollIntoView = vi.fn();
});
afterEach(() => {
  vi.useRealTimers();
  Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true });
});

async function accountSection() {
  return within((await screen.findByRole("heading", { name: "Account" })).closest("section")!);
}
async function actionsSection() {
  return within((await screen.findByRole("heading", { name: "Actions" })).closest("section")!);
}

describe("layout", () => {
  it("puts timeline and recommendation before account and actions, in two columns", async () => {
    stub(backend());
    render(<App />);
    await screen.findByRole("button", { name: "Copy acct-9" });
    const heads = ["Recommendation", "Timeline", "Account", "Actions"].map((n) => screen.getByRole("heading", { name: n }));
    const cols = heads.map((h) => h.closest(".case-col"));
    expect(cols[0]).toBe(cols[1]);
    expect(cols[2]).toBe(cols[3]);
    expect(cols[0]).not.toBe(cols[2]);
    for (let i = 1; i < heads.length; i++) {
      expect(heads[i - 1].compareDocumentPosition(heads[i]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    }
  });

  it("lets the columns wrap to one by a token width, not a pixel breakpoint", () => {
    const css = readFileSync("src/styles.css", "utf8");
    expect(css).toMatch(/\.case-cols\s*\{[^}]*repeat\(auto-fit,\s*minmax\(min\(100%,\s*var\(--width-case-col\)\),\s*1fr\)\)/);
  });
});

describe("account section", () => {
  it("shows a skeleton while loading, then the account", async () => {
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const slow = backend();
    stub(async (url, init) => {
      if (url.pathname.endsWith("/account")) await gate;
      return slow(url, init);
    });
    render(<App />);
    expect(await screen.findByRole("status", { name: "Loading account…" })).toBeInTheDocument();
    expect(screen.queryByText(/^Loading account/)).toBeNull(); // a shaped placeholder, not a bare line
    expect(screen.queryByRole("table")).toBeNull();
    await act(async () => release());
    expect(await screen.findByRole("table")).toBeInTheDocument();
    expect(screen.queryByRole("status", { name: "Loading account…" })).toBeNull();
  });

  it("shows a failed load as an alert with the server message, and the rest of the page still loads", async () => {
    stub(backend({ account: json({ error: "account gone" }, 404) }));
    render(<App />);
    const section = await accountSection();
    expect(await section.findByRole("alert")).toHaveTextContent("Could not load account: account gone");
    expect(await screen.findByText("freeze")).toBeInTheDocument();
  });

  it("says when there are no payments and no linked accounts", async () => {
    stub(backend({ account: json(account({ payments: [], linked_accounts: [] })) }));
    render(<App />);
    const section = await accountSection();
    expect(await section.findByText("No payments recorded.")).toBeInTheDocument();
    expect(section.getByText("No linked accounts.")).toBeInTheDocument();
    expect(section.queryByRole("table")).toBeNull();
  });

  it.each([
    ["active", "active"],
    ["frozen", "frozen"],
    ["unknown", "unknown"],
  ])("writes the account status %s out as a word", async (status, word) => {
    stub(backend({ account: json(account({ status })) }));
    render(<App />);
    const section = await accountSection();
    const label = await section.findByText("Account status", { selector: "dt" });
    expect(label.nextElementSibling).toHaveTextContent(word);
  });

  it("lists the payments in order, as a table with column headers, amounts formatted and a missing device as none", async () => {
    stub(backend());
    render(<App />);
    const table = await screen.findByRole("table");
    expect(within(table).getAllByRole("columnheader").map((h) => h.textContent)).toEqual(["Time", "Amount", "Device"]);
    const rows = within(table).getAllByRole("row").slice(1);
    expect(rows.map((r) => within(r).getAllByRole("cell")[1].textContent)).toEqual(["$1.50", "$1,234.56"]);
    expect(within(rows[0]).getAllByRole("cell")[2]).toHaveTextContent("dev-a");
    expect(within(rows[1]).getAllByRole("cell")[2]).toHaveTextContent("none");
    expect(within(rows[1]).queryByRole("button")).toBeNull(); // nothing to copy
  });

  it("aligns amounts to the right in tabular figures, header included", async () => {
    stub(backend());
    render(<App />);
    const tableEl = await screen.findByRole("table");
    // Every payments-table rule in styles.css hangs off this class.
    expect(tableEl).toHaveClass("payments-table");
    const table = within(tableEl);
    // The rule below right-aligns whatever carries "num": the Amount header and every amount cell, and no other column.
    const numbered = [...table.getAllByRole("columnheader"), ...table.getAllByRole("cell")].filter((e) => e.classList.contains("num"));
    expect(numbered.map((e) => e.textContent)).toEqual(["Amount", "$1.50", "$1,234.56"]);
    const css = readFileSync("src/styles.css", "utf8");
    expect(css).toMatch(/\.payments-table \.num\s*\{[^}]*text-align:\s*right[^}]*tabular-nums/);
  });

  it("shows linked accounts with the devices they share", async () => {
    stub(backend());
    render(<App />);
    const section = await accountSection();
    const items = within(await section.findByRole("list")).getAllByRole("listitem");
    expect(items.map(idsOf)).toEqual([
      { buttons: ["Copy acct-linked", "Copy dev-a", "Copy dev-b"], codes: ["acct-linked", "dev-a", "dev-b"] },
      { buttons: ["Copy acct-other", "Copy dev-c"], codes: ["acct-other", "dev-c"] },
    ]);
    for (const li of items) expect(li).toHaveTextContent("Shared devices");
  });

  it("makes the account, a payment's device, a linked account and a shared device copyable", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    stub(backend());
    render(<App />);
    await screen.findByRole("table");
    const user = userEvent.setup(); // replaces navigator.clipboard, so first
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    const section = await accountSection();
    const table = section.getByRole("table");
    const linked = section.getByText("acct-linked").closest("li")!;
    for (const [scope, name] of [
      [section, "Copy acct-9"],
      [within(table), "Copy dev-a"],
      [within(linked), "Copy acct-linked"],
      [within(linked), "Copy dev-b"],
    ] as const) {
      await user.click(scope.getByRole("button", { name }));
      expect(writeText).toHaveBeenLastCalledWith(name.replace("Copy ", ""));
    }
    // It said so only after the write, through the page's one status line.
    expect(screen.getByRole("status", { name: "" })).toHaveTextContent("Copied dev-b");
  });

  it("keeps a payment's highlight while focus moves to its copy button, and clears it when focus leaves the row", async () => {
    stub(
      (url, init) =>
        url.pathname.endsWith("/recommendation")
          ? json({
              recommendation: {
                id: "r1", case_id: "c1", verdict: "fraud", confidence: 0.8, reasoning: "r", evidence_ids: ["e1", "timeline:1"],
                model: "m", prompt_version: "p", created_by: "triage-agent", created_at: "2026-01-02T10:00:30Z",
              },
            })
          : backend()(url, init),
    );
    render(<App />);
    await userEvent.click(await screen.findByRole("button", { name: "Show e1 in recent payments" }));
    const row = screen.getByText("$1.50").closest("tr")!;
    expect(row).toHaveFocus();
    expect(row).toHaveAttribute("data-hit", "true");
    const table = within(screen.getByRole("table"));
    act(() => table.getByRole("button", { name: "Copy dev-a" }).focus());
    expect(row).toHaveAttribute("data-hit", "true");
    act(() => screen.getByRole("button", { name: "Show timeline:1 in the timeline" }).focus());
    expect(row).not.toHaveAttribute("data-hit");
  });
});

describe("action history", () => {
  it("shows a skeleton while loading, then the actions", async () => {
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const slow = backend();
    stub(async (url, init) => {
      if (url.pathname.endsWith("/actions")) await gate;
      return slow(url, init);
    });
    render(<App />);
    expect(await screen.findByRole("status", { name: "Loading actions…" })).toBeInTheDocument();
    expect(screen.queryByText(/^Loading actions/)).toBeNull();
    await act(async () => release());
    expect(await screen.findByText("freeze")).toBeInTheDocument();
    expect(screen.queryByRole("status", { name: "Loading actions…" })).toBeNull();
  });

  it("says when the case has no actions", async () => {
    stub(backend({ actions: json({ actions: [] }) }));
    render(<App />);
    expect(await (await actionsSection()).findByText("No actions on this case.")).toBeInTheDocument();
  });

  it("shows a failed load as an alert with the server message", async () => {
    stub(backend({ actions: json({ error: "actions down" }, 500) }));
    render(<App />);
    expect(await (await actionsSection()).findByRole("alert")).toHaveTextContent("Could not load actions: actions down");
  });

  it("shows each action's kind, state in words, requester, decider and reason", async () => {
    stub(
      backend({
        actions: json({
          actions: [
            action({ id: "a1" }),
            action({ id: "a2", kind: "unfreeze", state: "rejected", decided_by: "lead-1", decision_reason: "Customer verified by phone" }),
            action({ id: "a3", state: "approved", decided_by: "lead-1", decision_reason: "Confirmed" }),
            action({ id: "a4", state: "executed", decided_by: "lead-2", decision_reason: "Looks right" }),
          ],
        }),
      }),
    );
    render(<App />);
    const section = await actionsSection();
    const items = await section.findAllByRole("listitem");
    expect(items).toHaveLength(4);
    expect(items.map((li) => li.querySelector("strong")!.textContent)).toEqual(["freeze", "unfreeze", "freeze", "freeze"]);
    expect(within(items[0]).getByText("requested")).toBeInTheDocument();
    expect(within(items[1]).getByText("rejected")).toBeInTheDocument();
    expect(within(items[2]).getByText("approved")).toBeInTheDocument();
    expect(within(items[3]).getByText("executed")).toBeInTheDocument();
    expect(items[0]).toHaveTextContent("requested by analyst-1");
    expect(items[0]).not.toHaveTextContent("decided by");
    expect(items[1]).toHaveTextContent("requested by analyst-1, decided by lead-1");
    expect(within(items[1]).getByText("Customer verified by phone")).toBeInTheDocument();
    expect(within(items[0]).getByText(new Date("2026-01-02T10:06:00Z").toLocaleString())).toBeInTheDocument();
  });

  it("gives each action state its own tone as well as its word", () => {
    const states = ["requested", "approved", "rejected", "executed"];
    expect(Object.keys(ACTION_TONE).sort()).toEqual([...states].sort());
    expect(new Set(states.map((s) => ACTION_TONE[s])).size).toBe(4);
  });
});
