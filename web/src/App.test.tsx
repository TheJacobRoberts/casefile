import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "./App";
import { setToken } from "./auth";
import { fetchMock, json, pairsOf, requested, session, stub, USERS, kase, type Handler } from "./test-helpers";

beforeEach(() => {
  setToken("dev-token-analyst-1");
  session.me = USERS.analyst;
  window.location.hash = "";
});
afterEach(() => vi.unstubAllGlobals());

// The copy buttons and the identifiers of a linked-account item, in document order.
function idsOf(li: HTMLElement) {
  return {
    buttons: within(li).getAllByRole("button").map((b) => b.getAttribute("aria-label")),
    codes: [...li.querySelectorAll("code")].map((c) => c.textContent),
  };
}


describe("sign-in", () => {
  it("shows sign-in without a token and sends the chosen dev token", async () => {
    setToken(null);
    stub(() => json({ cases: [] }));
    render(<App />);
    expect(screen.getByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();

    await userEvent.click(screen.getByRole("button", { name: "Sign in as lead-1" }));
    await screen.findByText("No cases match these filters.");
    const init = fetchMock.mock.calls[0][1] as RequestInit;
    expect(init.headers).toEqual({ Authorization: "Bearer dev-token-lead-1" });
  });

  it("lists each dev user as a row with name and role, under the development-only warning", () => {
    setToken(null);
    render(<App />);
    expect(
      screen.getByText("Development sign-in only. These tokens are public; never use this against a real deployment."),
    ).toBeInTheDocument();
    const rows = screen.getAllByRole("listitem");
    expect(rows).toHaveLength(4);
    expect(within(rows[2]).getByText("Test Lead One")).toBeInTheDocument();
    expect(within(rows[2]).getByText("lead")).toBeInTheDocument();
    expect(within(rows[2]).getByRole("button", { name: "Sign in as lead-1" })).toBeInTheDocument();
  });

  it("accepts a pasted token", async () => {
    setToken(null);
    stub(() => json({ cases: [] }));
    render(<App />);
    await userEvent.type(screen.getByLabelText(/paste a bearer token/i), "my-token");
    await userEvent.click(screen.getByRole("button", { name: "Use token" }));
    await screen.findByText("No cases match these filters.");
    expect((fetchMock.mock.calls[0][1] as RequestInit).headers).toEqual({
      Authorization: "Bearer my-token",
    });
  });

  it("returns to sign-in on a 401", async () => {
    stub(() => json({ error: "unauthorized" }, 401));
    render(<App />);
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
  });
});

describe("queue", () => {
  it("lists cases with their fields", async () => {
    stub(() => json({ cases: [kase, { ...kase, id: "c2", rule: "velocity_burst", score: 60, assignee: "analyst-2", status: "in_review" }] }));
    render(<App />);
    await screen.findByRole("link", { name: "card testing" });
    const rows = screen.getAllByRole("row");
    expect(rows).toHaveLength(3);
    const first = within(rows[1]);
    expect(first.getByRole("link", { name: "card testing" })).toBeInTheDocument();
    expect(first.getByText("80")).toBeInTheDocument();
    expect(first.getByText("High severity")).toBeInTheDocument();
    expect(first.getByText("open")).toBeInTheDocument();
    expect(first.getByText("unassigned")).toBeInTheDocument();
    expect(first.getByText("acct-9")).toHaveAttribute("title", "acct-9");
    const second = within(rows[2]);
    expect(second.getByText("60")).toBeInTheDocument();
    expect(second.getByText("Low severity")).toBeInTheDocument();
    expect(second.getByText("in review")).toBeInTheDocument();
    expect(second.getByText("analyst-2")).toBeInTheDocument();
  });

  it("keeps the order the server sent, whatever the scores", async () => {
    stub(() =>
      json({
        cases: [
          { ...kase, id: "c1", account_id: "acct-low", score: 60 },
          { ...kase, id: "c2", account_id: "acct-high", score: 95 },
          { ...kase, id: "c3", account_id: "acct-mid", score: 75 },
        ],
      }),
    );
    render(<App />);
    await screen.findByText("acct-low");
    const accounts = screen.getAllByRole("row").slice(1).map((r) => within(r).getAllByRole("cell")[4].textContent);
    expect(accounts).toEqual(["acct-low", "acct-high", "acct-mid"]);
  });

  it("changes the request when filters change, always sending the status", async () => {
    stub(() => json({ cases: [kase] }));
    render(<App />);
    await screen.findByRole("link", { name: "card testing" });
    expect(requested().at(-1)!.search).toBe("?status=open");
    expect(screen.getByRole("button", { name: "Open" })).toHaveAttribute("aria-pressed", "true");

    await userEvent.click(screen.getByRole("button", { name: "Closed" }));
    await waitFor(() => expect(requested().at(-1)!.searchParams.get("status")).toBe("closed"));
    expect(screen.getByRole("button", { name: "Closed" })).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByRole("button", { name: "Open" })).toHaveAttribute("aria-pressed", "false");

    await userEvent.click(screen.getByRole("button", { name: "device sharing" }));
    await waitFor(() => expect(requested().at(-1)!.searchParams.get("rule")).toBe("device_sharing"));

    await userEvent.click(screen.getByRole("button", { name: "Unassigned" }));
    await waitFor(() => expect(requested().at(-1)!.searchParams.get("assignee")).toBe("unassigned"));

    await userEvent.click(screen.getByRole("button", { name: "analyst-2" }));
    await waitFor(() => expect(requested().at(-1)!.searchParams.get("assignee")).toBe("analyst-2"));
    expect(screen.getByRole("button", { name: "Unassigned" })).toHaveAttribute("aria-pressed", "false");

    await userEvent.click(screen.getByRole("button", { name: "All" }));
    await waitFor(() => {
      const last = requested().at(-1)!;
      expect(last.searchParams.get("status")).toBe("");
      expect(last.searchParams.get("rule")).toBe("device_sharing");
      expect(last.searchParams.get("assignee")).toBe("analyst-2");
    });

    // Pressing a pressed chip clears that filter; the status is still sent.
    await userEvent.click(screen.getByRole("button", { name: "device sharing" }));
    await userEvent.click(screen.getByRole("button", { name: "analyst-2" }));
    await waitFor(() => expect(requested().at(-1)!.search).toBe("?status="));
  });

  it("says which filters excluded the cases, for each filter", async () => {
    stub(() => json({ cases: [] }));
    render(<App />);
    expect(await screen.findByText("No cases match these filters.")).toBeInTheDocument();
    expect(screen.getByText("Filtered by status open.")).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "velocity burst" }));
    expect(await screen.findByText("Filtered by status open, rule velocity burst.")).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "analyst-2" }));
    expect(await screen.findByText("Filtered by status open, rule velocity burst, assignee analyst-2.")).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "In review" }));
    expect(await screen.findByText(/^Filtered by status in review, rule velocity burst/)).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "velocity burst" }));
    await userEvent.click(screen.getByRole("button", { name: "analyst-2" }));
    await userEvent.click(screen.getByRole("button", { name: "All" }));
    expect(await screen.findByText("The queue is clear.")).toBeInTheDocument();
    expect(screen.getByText("No filters are set.")).toBeInTheDocument();
    expect(screen.queryByText("No cases match these filters.")).toBeNull();
  });

  it("shows an error, with the table and filters still in place", async () => {
    stub(() => json({ error: "internal error" }, 500));
    render(<App />);
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load cases: internal error");
    expect(screen.getByRole("columnheader", { name: "Score" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Open" })).toBeInTheDocument();
  });

  it("shows skeleton rows and announces loading before the response arrives", async () => {
    stub(() => new Promise<Response>(() => {}) as unknown as Response);
    render(<App />);
    expect(screen.getByRole("status")).toHaveTextContent("Loading cases");
    expect(screen.getByRole("table")).toHaveAttribute("aria-busy", "true");
    expect(screen.getByRole("columnheader", { name: "Score" })).toBeInTheDocument();
    expect(document.querySelectorAll(".row-skeleton")).toHaveLength(8);
  });

  it("shows the exact time on hover and a relative age", async () => {
    stub(() => json({ cases: [{ ...kase, created_at: new Date(Date.now() - 4 * 60_000 - 5_000).toISOString() }] }));
    render(<App />);
    const age = await screen.findByText(/min ago/);
    expect(age).toHaveTextContent(/^[34] min ago$/);
    expect(age.closest("time")).toHaveAttribute("title", new Date(age.closest("time")!.getAttribute("datetime")!).toLocaleString());
  });
});

describe("case detail", () => {
  const detail: Handler = (url) => {
    switch (url.pathname) {
      case "/v1/cases":
        return json({ cases: [kase] });
      case "/v1/cases/c1":
        return json(kase);
      case "/v1/cases/c1/events":
        return json({
          events: [
            { id: 1, type: "created", actor: "scorer", payload: {}, at: "2026-01-02T10:00:00Z" },
            { id: 2, type: "rule_hit", actor: "scorer", payload: { rule: "card_testing", score: 80 }, at: "2026-01-02T10:00:01Z" },
            { id: 3, type: "commented", actor: "analyst-1", payload: { text: "Looks like testing" }, at: "2026-01-02T10:05:00Z" },
            { id: 4, type: "action_requested", actor: "analyst-1", payload: { kind: "freeze" }, at: "2026-01-02T10:06:00Z" },
            { id: 5, type: "recommendation", actor: "triage-agent", payload: { verdict: "fraud", evidence_ids: ["c1", "e1"], note: { a: 1 } }, at: "2026-01-02T10:07:00Z" },
          ],
        });
      case "/v1/cases/c1/account":
        return json({
          account_id: "acct-9",
          status: "active",
          payments: [
            { event_id: "e1", amount_minor: 150, currency: "USD", device_id: "dev-a", occurred_at: "2026-01-02T09:59:00Z", ingested_at: "2026-01-02T09:59:00Z" },
          ],
          devices: [{ device_id: "dev-a", first_seen: "2026-01-02T09:59:00Z", last_seen: "2026-01-02T09:59:00Z" }],
          linked_accounts: [
            { account_id: "acct-linked", shared_devices: ["dev-a", "dev-b"] },
            { account_id: "acct-other", shared_devices: ["dev-c"] },
          ],
        });
      case "/v1/cases/c1/recommendation":
        return json({
          recommendation: {
            id: "r1",
            case_id: "c1",
            verdict: "fraud",
            confidence: 0.8,
            reasoning: "A run of small payments looks like card testing.",
            evidence_ids: ["c1", "e1"],
            model: "stub-triage-1",
            prompt_version: "triage-v1",
            created_by: "triage-agent",
            created_at: "2026-01-02T10:00:30Z",
          },
        });
      case "/v1/cases/c1/actions":
        return json({
          actions: [
            { id: "a1", case_id: "c1", account_id: "acct-9", kind: "freeze", state: "requested", requested_by: "analyst-1", decided_by: null, decision_reason: null, requested_at: "2026-01-02T10:06:00Z", decided_at: null, executed_at: null },
          ],
        });
    }
    return json({ error: "not found" }, 404);
  };

  it("opens from the queue and renders every section", async () => {
    stub(detail);
    render(<App />);
    await userEvent.click(await screen.findByRole("link", { name: "card testing" }));

    expect(await screen.findByRole("heading", { name: "Case" })).toBeInTheDocument();
    expect(await screen.findByText("Case opened")).toBeInTheDocument();

    // Timeline: oldest first, readable labels, comment text.
    const items = within(screen.getAllByRole("list")[0]).getAllByRole("listitem");
    expect(items.map((li) => li.querySelector("strong")!.textContent)).toEqual([
      "Case opened",
      "Rule hit",
      "Comment added",
      "Action requested",
      "AI recommendation (advice only)",
    ]);
    expect(screen.getByText("Looks like testing")).toBeInTheDocument();
    // Details: labelled pairs; a list of identifiers has one copyable value each; a nested value is JSON.
    expect(pairsOf(items[1])).toEqual({ rule: "card_testing", score: "80" });
    expect(pairsOf(items[4])).toEqual({ verdict: "fraud", "evidence ids": "c1e1", note: '{"a":1}' });
    expect(within(items[4]).getByRole("button", { name: "Copy c1" })).toBeInTheDocument();
    expect(within(items[4]).getByRole("button", { name: "Copy e1" })).toBeInTheDocument();

    // Account context.
    const accountSection = screen.getByRole("heading", { name: "Account" }).closest("section")!;
    expect((await within(accountSection).findByText("Account status", { selector: "dt" })).nextElementSibling).toHaveTextContent("active");
    const payment = within(accountSection).getByText("$1.50").closest("tr")!;
    expect(within(payment).getByText("dev-a")).toBeInTheDocument();

    // Linked accounts and their shared devices.
    const linkedItems = within(within(accountSection).getByRole("list")).getAllByRole("listitem");
    expect(linkedItems.map(idsOf)).toEqual([
      { buttons: ["Copy acct-linked", "Copy dev-a", "Copy dev-b"], codes: ["acct-linked", "dev-a", "dev-b"] },
      { buttons: ["Copy acct-other", "Copy dev-c"], codes: ["acct-other", "dev-c"] },
    ]);
    for (const li of linkedItems) expect(li).toHaveTextContent("Shared devices");

    // The agent's recommendation, labelled as advice, with its evidence and provenance.
    const advice = screen.getByRole("heading", { name: "Recommendation" }).closest("section")!;
    expect(within(advice).getByText(/Advice from an AI model, not a decision/)).toBeInTheDocument();
    expect(within(advice).getByText("Likely fraud")).toBeInTheDocument();
    expect(within(advice).getByText(/confidence 80%/)).toBeInTheDocument();
    expect(within(advice).getByText("A run of small payments looks like card testing.")).toBeInTheDocument();
    // The evidence cited, exactly: e1 names a payment on the page (a button), c1 nothing (plain text).
    const cited = within(advice).getByRole("group", { name: "Evidence cited" });
    expect(await within(cited).findByRole("button", { name: "Show e1 in recent payments" })).toBeInTheDocument();
    expect(cited.textContent).toBe("c1e1");
    expect(within(cited).getByText("c1").closest("button")).toBeNull();
    expect(within(advice).getByText(/Model stub-triage-1, prompt triage-v1/)).toBeInTheDocument();

    // Actions, read only.
    const actions = screen.getByRole("heading", { name: "Actions" }).closest("section")!;
    expect(await within(actions).findByText("requested")).toBeInTheDocument();
    expect(within(actions).getByText("freeze")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /approve|reject|reassign/i })).toBeNull();

    // All requests carried the token and were reads.
    for (const call of fetchMock.mock.calls) {
      const init = call[1] as RequestInit;
      expect(init.headers).toEqual({ Authorization: "Bearer dev-token-analyst-1" });
      expect(init.method).toBeUndefined();
    }
  });

  it("shows no confidence for a needs-manual-triage recommendation", async () => {
    stub((url) => {
      if (url.pathname.endsWith("/recommendation"))
        return json({
          recommendation: {
            id: "r1",
            case_id: "c1",
            verdict: "needs_manual_triage",
            confidence: 0,
            reasoning: "The triage agent could not produce advice for this case.",
            evidence_ids: [],
            model: "stub-triage-1",
            prompt_version: "triage-v1",
            created_by: "triage-agent",
            created_at: "2026-01-02T10:00:30Z",
          },
        });
      return detail(url);
    });
    window.location.hash = "#/cases/c1";
    render(<App />);
    const advice = (await screen.findByRole("heading", { name: "Recommendation" })).closest("section")!;
    expect(await within(advice).findByText("Needs manual triage")).toBeInTheDocument();
    expect(within(advice).queryByText(/confidence/i)).toBeNull();
    expect(within(advice).queryByText(/0%/)).toBeNull();
  });

  it("goes back to the queue", async () => {
    stub(detail);
    render(<App />);
    await userEvent.click(await screen.findByRole("link", { name: "card testing" }));
    await userEvent.click(await screen.findByRole("link", { name: "Back to queue" }));
    expect(await screen.findByRole("heading", { name: "Case queue" })).toBeInTheDocument();
  });

  it("shows empty states for sections with nothing", async () => {
    stub((url) => {
      if (url.pathname.endsWith("/events")) return json({ events: [] });
      if (url.pathname.endsWith("/actions")) return json({ actions: [] });
      if (url.pathname.endsWith("/recommendation")) return json({ recommendation: null });
      if (url.pathname.endsWith("/account"))
        return json({ account_id: "acct-9", status: "unknown", payments: [], devices: [], linked_accounts: [] });
      return json(kase);
    });
    window.location.hash = "#/cases/c1";
    render(<App />);
    expect(await screen.findByText("No events yet.")).toBeInTheDocument();
    expect(screen.getByText("No payments recorded.")).toBeInTheDocument();
    expect(screen.getByText("No linked accounts.")).toBeInTheDocument();
    expect(screen.getByText("No actions on this case.")).toBeInTheDocument();
    expect(screen.getByText("No AI recommendation yet.")).toBeInTheDocument();
  });

  it("shows an error for the case and for a failing section independently", async () => {
    stub((url) => {
      if (url.pathname.endsWith("/events")) return json({ error: "boom" }, 500);
      if (url.pathname.endsWith("/account")) return json({ error: "account gone" }, 404);
      if (url.pathname.endsWith("/actions")) return json({ actions: [] });
      return json({ error: "case not found" }, 404);
    });
    window.location.hash = "#/cases/c1";
    render(<App />);
    expect(await screen.findByText("Could not load case: case not found")).toBeInTheDocument();
    expect(await screen.findByText("Could not load timeline: boom")).toBeInTheDocument();
    expect(await screen.findByText("Could not load account: account gone")).toBeInTheDocument();
  });

  it("returns to sign-in on a 401 from the detail view", async () => {
    stub(() => json({ error: "unauthorized" }, 401));
    window.location.hash = "#/cases/c1";
    render(<App />);
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
  });
});

describe("shell", () => {
  const empty: Handler = () => json({ cases: [] });
  // Enough of every endpoint for the queue, a case and approvals to render.
  const shellBackend: Handler = (url) => {
    switch (url.pathname) {
      case "/v1/cases/c1":
        return json(kase);
      case "/v1/cases/c1/events":
        return json({ events: [] });
      case "/v1/cases/c1/account":
        return json({ account_id: "acct-9", status: "active", payments: [], devices: [], linked_accounts: [] });
      case "/v1/cases/c1/actions":
      case "/v1/actions":
        return json({ actions: [] });
      default:
        return json({ cases: [] });
    }
  };

  it("shows the rail and the top strip on the queue, a case and approvals", async () => {
    stub(shellBackend);
    session.me = USERS.lead;
    render(<App />);
    for (const hash of ["#/", "#/cases/c1", "#/approvals"]) {
      window.location.hash = hash;
      expect(await screen.findByRole("navigation", { name: "Main" })).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Queue" })).toBeInTheDocument();
      expect(await screen.findByRole("button", { name: /Test Lead One/ })).toBeInTheDocument();
      expect(screen.getByRole("group", { name: "Theme" })).toBeInTheDocument();
    }
  });

  it("marks the active location with aria-current, and Queue stays active on a case", async () => {
    stub(shellBackend);
    session.me = USERS.lead;
    render(<App />);
    const queue = await screen.findByRole("link", { name: "Queue" });
    expect(queue).toHaveAttribute("aria-current", "page");
    expect(screen.getByRole("link", { name: "Approvals" })).not.toHaveAttribute("aria-current");
    window.location.hash = "#/cases/c1";
    await screen.findByRole("heading", { name: "Case" });
    expect(screen.getByRole("link", { name: "Queue" })).toHaveAttribute("aria-current", "page");
    window.location.hash = "#/approvals";
    await waitFor(() => expect(screen.getByRole("link", { name: "Approvals" })).toHaveAttribute("aria-current", "page"));
    expect(screen.getByRole("link", { name: "Queue" })).not.toHaveAttribute("aria-current");
  });

  it("hides the Approvals link from analysts", async () => {
    stub(empty);
    render(<App />);
    await screen.findByRole("button", { name: /Test Analyst One/ });
    expect(screen.queryByRole("link", { name: "Approvals" })).toBeNull();
  });

  it("opens the identity menu by keyboard, shows name and role, and closes on Escape", async () => {
    stub(empty);
    render(<App />);
    const trigger = await screen.findByRole("button", { name: /Test Analyst One/ });
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("button", { name: "Sign out" })).toBeNull();

    trigger.focus();
    await userEvent.keyboard("{Enter}");
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    const menu = screen.getByRole("group", { name: "Account" });
    expect(within(menu).getByText("Test Analyst One")).toBeInTheDocument();
    expect(within(menu).getByText("analyst")).toBeInTheDocument();
    expect(within(menu).getByText("analyst-1")).toBeInTheDocument();
    expect(within(menu).getByRole("button", { name: "Sign out" })).toBeInTheDocument();

    await userEvent.keyboard("{Escape}");
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("button", { name: "Sign out" })).toBeNull();
  });

  it("returns focus to the menu button on Escape from inside the menu", async () => {
    stub(empty);
    render(<App />);
    const trigger = await screen.findByRole("button", { name: /Test Analyst One/ });
    trigger.focus();
    await userEvent.keyboard("{Enter}");
    await userEvent.tab();
    expect(screen.getByRole("button", { name: "Sign out" })).toHaveFocus();
    await userEvent.keyboard("{Escape}");
    expect(trigger).toHaveFocus();
  });

  it("closes the identity menu on a click outside it", async () => {
    stub(empty);
    render(<App />);
    const trigger = await screen.findByRole("button", { name: /Test Analyst One/ });
    await userEvent.click(trigger);
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    await userEvent.click(document.body);
    expect(trigger).toHaveAttribute("aria-expanded", "false");
  });

  it("closes the identity menu when focus leaves it", async () => {
    stub(empty);
    render(<App />);
    const trigger = await screen.findByRole("button", { name: /Test Analyst One/ });
    trigger.focus();
    await userEvent.keyboard("{Enter}");
    await userEvent.tab();
    expect(screen.getByRole("button", { name: "Sign out" })).toHaveFocus();
    await userEvent.tab();
    expect(trigger).toHaveAttribute("aria-expanded", "false");
  });

  it("keeps the identity menu open when the pointer goes down on its own text", async () => {
    stub(empty);
    render(<App />);
    const trigger = await screen.findByRole("button", { name: /Test Analyst One/ });
    await userEvent.click(trigger);
    const menu = screen.getByRole("group", { name: "Account" });
    await userEvent.pointer({ keys: "[MouseLeft>]", target: within(menu).getByText("Test Analyst One") });
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByRole("button", { name: "Sign out" })).toBeInTheDocument();
  });

  it("still offers Sign out when the account lookup fails", async () => {
    stub(empty);
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      return Promise.resolve(url.pathname === "/v1/me" ? json({ error: "boom" }, 500) : empty(url));
    });
    render(<App />);
    expect(await screen.findByText("Could not load your account: boom")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Account" }));
    await userEvent.click(screen.getByRole("button", { name: "Sign out" }));
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    expect(sessionStorage.getItem("casefile.dev-token")).toBeNull();
  });

  it("signs out: clears the token and returns to sign-in", async () => {
    stub(empty);
    render(<App />);
    await userEvent.click(await screen.findByRole("button", { name: /Test Analyst One/ }));
    await userEvent.click(screen.getByRole("button", { name: "Sign out" }));
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    expect(sessionStorage.getItem("casefile.dev-token")).toBeNull();
  });

  it("keeps the theme toggle in the rail, switching and remembering the theme", async () => {
    stub(empty);
    render(<App />);
    await screen.findByRole("button", { name: /Test Analyst One/ });
    await userEvent.click(within(screen.getByRole("group", { name: "Theme" })).getByRole("button", { name: "Dark" }));
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(localStorage.getItem("casefile.theme")).toBe("dark");
    localStorage.removeItem("casefile.theme");
    delete document.documentElement.dataset.theme;
  });

  it("labels the development sign-in strip", async () => {
    stub(empty);
    render(<App />);
    expect(await screen.findByText("Development sign-in")).toBeInTheDocument();
  });
});
