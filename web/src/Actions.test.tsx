import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "./App";
import { setToken } from "./auth";
import { json, kase, requested, session, stub, USERS, writes } from "./test-helpers";
import type { Case, CaseAction } from "./types";

function action(over: Partial<CaseAction> = {}): CaseAction {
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

// A tiny in-memory backoffice for case c1: mutations change its state, and the
// GETs the page makes after them read the new state.
function backend(init: { kase?: Partial<Case>; accountStatus?: string; actions?: CaseAction[] } = {}) {
  const state = {
    kase: { ...kase, ...init.kase } as Case,
    accountStatus: init.accountStatus ?? "active",
    actions: init.actions ?? [],
    events: [] as { id: number; type: string; actor: string; payload: unknown; at: string }[],
    // Set to make the next mutation fail with this status and message.
    fail: null as null | { status: number; error: string },
    // Set to hold mutations until released.
    gate: null as null | Promise<void>,
  };
  const me = () => session.me as { id: string };
  const event = (type: string, payload: unknown) =>
    state.events.push({ id: state.events.length + 1, type, actor: me().id, payload, at: "2026-01-02T11:00:00Z" });

  const handler = async (url: URL, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const body = init?.body ? JSON.parse(String(init.body)) : {};
    const p = url.pathname;
    if (method !== "GET") {
      if (state.gate) await state.gate;
      if (state.fail) return json({ error: state.fail.error }, state.fail.status);
    }
    if (method === "GET") {
      if (p === "/v1/cases") return json({ cases: [state.kase] });
      if (p === "/v1/cases/c1") return json(state.kase);
      if (p === "/v1/cases/c1/events") return json({ events: state.events });
      if (p === "/v1/cases/c1/account")
        return json({ account_id: "acct-9", status: state.accountStatus, payments: [], devices: [], linked_accounts: [] });
      if (p === "/v1/cases/c1/actions") return json({ actions: state.actions });
      if (p === "/v1/cases/c1/recommendation") return json({ recommendation: null });
      if (p === "/v1/actions") return json({ actions: state.actions.filter((a) => a.state === url.searchParams.get("state")) });
    }
    if (method === "PUT" && p === "/v1/cases/c1/assignee") {
      state.kase.assignee = body.assignee;
      event("assigned", { assignee: body.assignee });
      return json(state.kase);
    }
    if (method === "POST" && p === "/v1/cases/c1/comments") {
      event("commented", { text: body.text });
      return json({ id: 1 }, 201);
    }
    if (method === "POST" && p === "/v1/cases/c1/close") {
      state.kase.status = "closed";
      state.kase.resolution = body.resolution;
      event("closed", { resolution: body.resolution });
      return json(state.kase);
    }
    if (method === "POST" && p === "/v1/cases/c1/reopen") {
      state.kase.status = "open";
      state.kase.resolution = null;
      event("reopened", {});
      return json(state.kase);
    }
    if (method === "POST" && p === "/v1/cases/c1/actions") {
      state.actions.push(action({ kind: body.kind, requested_by: me().id }));
      event("action_requested", { kind: body.kind });
      return json(state.actions.at(-1), 201);
    }
    const decide = /^\/v1\/actions\/([^/]+)\/(approve|reject)$/.exec(p);
    if (method === "POST" && decide) {
      const a = state.actions.find((x) => x.id === decide[1])!;
      a.state = decide[2] === "approve" ? "executed" : "rejected";
      a.decision_reason = body.reason;
      return json(a);
    }
    return json({ error: "not found" }, 404);
  };
  return { state, handler };
}

function gets(path: string): number {
  return requested().filter((u) => u.pathname === path).length;
}

async function openCase(as: "analyst" | "lead" = "analyst", init: Parameters<typeof backend>[0] = {}) {
  session.me = USERS[as];
  const b = backend(init);
  stub(b.handler);
  window.location.hash = "#/cases/c1";
  render(<App />);
  await screen.findByRole("heading", { name: "Case" });
  await screen.findByText(/status:/); // account section loaded
  return b;
}

beforeEach(() => {
  setToken("dev-token-analyst-1");
  session.me = USERS.analyst;
  window.location.hash = "";
});
afterEach(() => vi.unstubAllGlobals());

describe("role-aware controls on the case page", () => {
  it("shows an analyst assign, comment, close and freeze, but not reassign or approvals", async () => {
    await openCase("analyst");
    expect(await screen.findByRole("button", { name: "Assign to me" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Add comment" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Close case" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Request freeze" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Reassign" })).toBeNull();
    expect(screen.queryByLabelText("Reassign to")).toBeNull();
    expect(screen.queryByRole("button", { name: /approve|reject/i })).toBeNull();
    expect(screen.queryByRole("link", { name: "Approvals" })).toBeNull();
    expect(await screen.findByRole("button", { name: "Test Analyst One analyst" })).toBeInTheDocument();
  });

  it("shows a lead reassign and the approvals link", async () => {
    await openCase("lead");
    expect(await screen.findByLabelText("Reassign to")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Reassign" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Approvals" })).toBeInTheDocument();
  });

  it("hides assign-to-me from an analyst when someone else holds the case, but not from a lead", async () => {
    await openCase("analyst", { kase: { assignee: "analyst-2" } });
    await screen.findByRole("button", { name: "Add comment" });
    expect(screen.queryByRole("button", { name: "Assign to me" })).toBeNull();
  });

  it("offers a lead assign-to-me on a case someone else holds", async () => {
    await openCase("lead", { kase: { assignee: "analyst-2" } });
    expect(await screen.findByRole("button", { name: "Assign to me" })).toBeInTheDocument();
  });

  it("offers only the request that fits the account status", async () => {
    await openCase("analyst", { accountStatus: "frozen" });
    expect(await screen.findByRole("button", { name: "Request unfreeze" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Request freeze" })).toBeNull();
  });

  it("offers no request for an unknown account status or when one is already pending", async () => {
    await openCase("analyst", { accountStatus: "unknown" });
    await screen.findByRole("button", { name: "Add comment" });
    expect(screen.queryByRole("button", { name: /request/i })).toBeNull();
  });

  it("explains a pending request instead of offering another", async () => {
    await openCase("analyst", { actions: [action()] });
    expect(await screen.findByText(/freeze request is already waiting/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Request freeze" })).toBeNull();
  });

  it("offers only reopen and comment on a closed case", async () => {
    await openCase("analyst", { kase: { status: "closed", resolution: "fraud" } });
    expect(await screen.findByRole("button", { name: "Reopen case" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Add comment" })).toBeInTheDocument();
    for (const name of ["Close case", "Assign to me", "Request freeze"]) {
      expect(screen.queryByRole("button", { name })).toBeNull();
    }
  });
});

describe("mutations", () => {
  const detailPaths = ["/v1/cases/c1", "/v1/cases/c1/events", "/v1/cases/c1/account", "/v1/cases/c1/actions"];

  it("assigns to me, then refreshes case, timeline, account and actions", async () => {
    await openCase("analyst");
    const before = detailPaths.map(gets);
    await userEvent.click(await screen.findByRole("button", { name: "Assign to me" }));

    await waitFor(() => expect(writes()).toEqual([{ call: "PUT /v1/cases/c1/assignee", body: { assignee: "analyst-1" } }]));
    await waitFor(() => expect(detailPaths.map(gets)).toEqual(before.map((n) => n + 1)));
    expect(await screen.findByText("Assigned")).toBeInTheDocument(); // new timeline entry
    expect(screen.queryByRole("button", { name: "Assign to me" })).toBeNull();
  });

  it("lets a lead reassign to another user", async () => {
    await openCase("lead");
    await userEvent.selectOptions(await screen.findByLabelText("Reassign to"), "analyst-2");
    await userEvent.click(screen.getByRole("button", { name: "Reassign" }));
    await waitFor(() => expect(writes()).toEqual([{ call: "PUT /v1/cases/c1/assignee", body: { assignee: "analyst-2" } }]));
    expect(await screen.findByText("analyst-2", { selector: "dd" })).toBeInTheDocument();
  });

  it("posts a comment, clears the box and shows it on the timeline", async () => {
    await openCase("analyst");
    const box = await screen.findByLabelText("Comment");
    await userEvent.type(box, "  card used abroad ");
    await userEvent.click(screen.getByRole("button", { name: "Add comment" }));
    await waitFor(() => expect(writes()).toEqual([{ call: "POST /v1/cases/c1/comments", body: { text: "card used abroad" } }]));
    expect(await screen.findByText("card used abroad")).toBeInTheDocument();
    expect(box).toHaveValue("");
  });

  it("will not submit an empty comment or a close without a resolution", async () => {
    await openCase("analyst");
    expect(await screen.findByRole("button", { name: "Add comment" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Close case" })).toBeDisabled();
  });

  it("closes with the chosen resolution, then offers reopen, which reopens", async () => {
    await openCase("analyst");
    await userEvent.selectOptions(await screen.findByLabelText("Resolution"), "legitimate");
    await userEvent.click(screen.getByRole("button", { name: "Close case" }));
    await waitFor(() => expect(writes()).toEqual([{ call: "POST /v1/cases/c1/close", body: { resolution: "legitimate" } }]));
    expect(await screen.findByText("closed (legitimate)")).toBeInTheDocument();

    await userEvent.click(await screen.findByRole("button", { name: "Reopen case" }));
    await waitFor(() => expect(writes().at(-1)!.call).toBe("POST /v1/cases/c1/reopen"));
    expect(await screen.findByRole("button", { name: "Close case" })).toBeInTheDocument();
  });

  it("requests a freeze and shows it as pending", async () => {
    await openCase("analyst");
    await userEvent.click(await screen.findByRole("button", { name: "Request freeze" }));
    await waitFor(() => expect(writes()).toEqual([{ call: "POST /v1/cases/c1/actions", body: { kind: "freeze" } }]));
    expect(await screen.findByText(/freeze \(requested\)/)).toBeInTheDocument();
    expect(await screen.findByText(/freeze request is already waiting/)).toBeInTheDocument();
  });

  it("requests an unfreeze for a frozen account", async () => {
    await openCase("analyst", { accountStatus: "frozen" });
    await userEvent.click(await screen.findByRole("button", { name: "Request unfreeze" }));
    await waitFor(() => expect(writes()).toEqual([{ call: "POST /v1/cases/c1/actions", body: { kind: "unfreeze" } }]));
  });
});

describe("server errors", () => {
  it.each([
    [403, "permission denied: analyst role may not reassign"],
    [409, "case is closed"],
    [422, "text must be 1 to 4000 characters"],
  ])("shows the server's message for a %i", async (status, error) => {
    const b = await openCase("analyst");
    b.state.fail = { status, error };
    await userEvent.type(await screen.findByLabelText("Comment"), "hello");
    await userEvent.click(screen.getByRole("button", { name: "Add comment" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(error);
    // The text is kept so the analyst can fix and resend, and the button is usable again.
    expect(screen.getByLabelText("Comment")).toHaveValue("hello");
    expect(screen.getByRole("button", { name: "Add comment" })).toBeEnabled();
  });

  it("refreshes after a 409 because the page was out of date", async () => {
    const b = await openCase("analyst");
    const before = gets("/v1/cases/c1");
    b.state.fail = { status: 409, error: "account is already frozen" };
    await userEvent.click(await screen.findByRole("button", { name: "Request freeze" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("account is already frozen");
    await waitFor(() => expect(gets("/v1/cases/c1")).toBe(before + 1));
    expect(screen.getByRole("alert")).toHaveTextContent("account is already frozen");
  });
});

describe("double submit", () => {
  it("disables the controls while a request is in flight and posts once", async () => {
    const b = await openCase("analyst");
    let release!: () => void;
    b.state.gate = new Promise<void>((r) => (release = r));
    await userEvent.type(await screen.findByLabelText("Comment"), "once");
    const button = screen.getByRole("button", { name: "Add comment" });
    await userEvent.dblClick(button);

    await waitFor(() => expect(button).toBeDisabled());
    expect(screen.getByRole("button", { name: "Request freeze" })).toBeDisabled();
    expect(writes()).toHaveLength(1);

    await act(async () => release());
    await waitFor(() => expect(writes()).toHaveLength(1));
    await waitFor(() => expect(screen.getByRole("button", { name: "Request freeze" })).toBeEnabled());
  });
});

describe("approvals page", () => {
  const pending = [
    action({ id: "a1", requested_by: "analyst-1", account_id: "acct-1" }),
    action({ id: "a2", requested_by: "lead-1", account_id: "acct-2", kind: "unfreeze", case_id: "c2" }),
  ];

  async function openApprovals(as: "analyst" | "lead", actions = pending) {
    session.me = USERS[as];
    const b = backend({ actions: structuredClone(actions) });
    stub(b.handler);
    window.location.hash = "";
    render(<App />);
    await userEvent.click(await screen.findByRole("link", { name: "Approvals" }));
    return b;
  }

  it("is reachable from the navigation and lists pending actions with case links", async () => {
    await openApprovals("lead");
    expect(await screen.findByRole("heading", { name: "Approvals" })).toBeInTheDocument();
    expect(requested().at(-1)!.search).toBe("?state=requested");
    const items = await screen.findAllByRole("listitem");
    expect(items).toHaveLength(2);
    expect(within(items[0]).getByText(/requested by analyst-1/)).toBeInTheDocument();
    expect(within(items[0]).getByRole("link", { name: "Open case" })).toHaveAttribute("href", "#/cases/c1");
    expect(within(items[1]).getByRole("link", { name: "Open case" })).toHaveAttribute("href", "#/cases/c2");
  });

  it("approves with a reason, and the action leaves the list", async () => {
    await openApprovals("lead");
    const approve = (await screen.findAllByRole("button", { name: "Approve" }))[0];
    expect(approve).toBeDisabled(); // a reason is required
    await userEvent.type(screen.getByLabelText("Reason for freeze on acct-1"), "  confirmed by call ");
    await userEvent.click(approve);
    await waitFor(() => expect(writes()).toEqual([{ call: "POST /v1/actions/a1/approve", body: { reason: "confirmed by call" } }]));
    await waitFor(() => expect(screen.queryByLabelText("Reason for freeze on acct-1")).toBeNull());
    expect(screen.getByLabelText("Reason for unfreeze on acct-2")).toBeInTheDocument();
  });

  it("keeps both buttons on a row disabled while its decision is in flight", async () => {
    const b = await openApprovals("lead");
    await screen.findAllByRole("listitem");
    let release!: () => void;
    b.state.gate = new Promise<void>((r) => (release = r));
    await userEvent.type(screen.getByLabelText("Reason for freeze on acct-1"), "checked");
    const row = within(screen.getAllByRole("listitem")[0]);
    await userEvent.click(row.getByRole("button", { name: "Approve" }));

    await waitFor(() => expect(row.getByRole("button", { name: "Approve" })).toBeDisabled());
    expect(row.getByRole("button", { name: "Reject" })).toBeDisabled();
    expect(writes()).toHaveLength(1);

    await act(async () => release());
    await waitFor(() => expect(screen.queryByLabelText("Reason for freeze on acct-1")).toBeNull());
  });

  it("rejects with a reason", async () => {
    await openApprovals("lead");
    await screen.findAllByRole("listitem");
    await userEvent.type(screen.getByLabelText("Reason for freeze on acct-1"), "customer verified");
    await userEvent.click(within(screen.getAllByRole("listitem")[0]).getByRole("button", { name: "Reject" }));
    await waitFor(() => expect(writes()).toEqual([{ call: "POST /v1/actions/a1/reject", body: { reason: "customer verified" } }]));
    await waitFor(() => expect(screen.queryByLabelText("Reason for freeze on acct-1")).toBeNull());
  });

  it("offers no approve for an action the lead requested, and says why, but still allows reject", async () => {
    await openApprovals("lead");
    const items = await screen.findAllByRole("listitem");
    expect(within(items[0]).getByRole("button", { name: "Approve" })).toBeInTheDocument();
    expect(within(items[1]).queryByRole("button", { name: "Approve" })).toBeNull();
    expect(within(items[1]).getByText(/You requested this, so you cannot approve it/)).toBeInTheDocument();
    expect(within(items[1]).getByRole("button", { name: "Reject" })).toBeInTheDocument();
  });

  it("shows the server's message when a decision is refused", async () => {
    const b = await openApprovals("lead");
    await screen.findAllByRole("listitem");
    b.state.fail = { status: 409, error: "action is not pending" };
    await userEvent.type(screen.getByLabelText("Reason for freeze on acct-1"), "ok");
    await userEvent.click(within(screen.getAllByRole("listitem")[0]).getByRole("button", { name: "Approve" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("action is not pending");
    expect(screen.getByLabelText("Reason for freeze on acct-1")).toBeInTheDocument();
  });

  it("tells an analyst approvals are for leads and offers no approve or reject", async () => {
    session.me = USERS.analyst;
    stub(backend({ actions: pending }).handler);
    window.location.hash = "#/approvals";
    render(<App />);
    expect(await screen.findByText("Approvals are for leads.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /approve|reject/i })).toBeNull();
    expect(screen.queryByRole("link", { name: "Approvals" })).toBeNull();
    expect(requested().some((u) => u.pathname === "/v1/actions")).toBe(false);
  });

  it("shows an empty state", async () => {
    await openApprovals("lead", []);
    expect(await screen.findByText("No pending approvals.")).toBeInTheDocument();
  });
});

describe("timeline fallbacks (#15 review)", () => {
  it("labels an unknown event type readably and prints a nested payload as JSON", async () => {
    const b = backend();
    b.state.events.push({ id: 1, type: "risk_score_changed", actor: "scorer", payload: { detail: { from: 40, to: 80 }, note: "" }, at: "2026-01-02T10:00:00Z" });
    stub(b.handler);
    window.location.hash = "#/cases/c1";
    render(<App />);
    expect(await screen.findByText("risk score changed")).toBeInTheDocument();
    expect(screen.getByText('detail: {"from":40,"to":80}')).toBeInTheDocument();
  });
});

describe("stale responses (#15 review)", () => {
  // A fetch stub that ignores the abort signal, like a transport that cannot cancel.
  function slowOpen() {
    let resolveOpen!: () => void;
    const gate = new Promise<void>((r) => (resolveOpen = r));
    stub(async (url) => {
      if (url.pathname !== "/v1/cases") return json({});
      if (url.searchParams.get("status") === "open") {
        await gate;
        return json({ cases: [{ ...kase, id: "open-1", account_id: "acct-open" }] });
      }
      return json({ cases: [{ ...kase, id: "closed-1", account_id: "acct-closed", status: "closed" }] });
    });
    return resolveOpen;
  }

  it("does not show a slow answer for the old filter after a newer one is shown", async () => {
    const resolveOpen = slowOpen();
    render(<App />);
    await userEvent.selectOptions(await screen.findByLabelText("Status"), "closed");
    expect(await screen.findByText("acct-closed")).toBeInTheDocument();

    await act(async () => resolveOpen());
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.getByText("acct-closed")).toBeInTheDocument();
    expect(screen.queryByText("acct-open")).toBeNull();
  });

  it("does not show a slow answer for the old filter while the new one is still loading", async () => {
    let resolveClosed!: () => void;
    const closedGate = new Promise<void>((r) => (resolveClosed = r));
    let resolveOpen!: () => void;
    const openGate = new Promise<void>((r) => (resolveOpen = r));
    stub(async (url) => {
      if (url.pathname !== "/v1/cases") return json({});
      if (url.searchParams.get("status") === "open") {
        await openGate;
        return json({ cases: [{ ...kase, id: "open-1", account_id: "acct-open" }] });
      }
      await closedGate;
      return json({ cases: [{ ...kase, id: "closed-1", account_id: "acct-closed", status: "closed" }] });
    });
    render(<App />);
    await userEvent.selectOptions(await screen.findByLabelText("Status"), "closed");
    await act(async () => resolveOpen());
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.queryByText("acct-open")).toBeNull();
    expect(screen.getByText(/Loading cases/)).toBeInTheDocument();

    await act(async () => resolveClosed());
    expect(await screen.findByText("acct-closed")).toBeInTheDocument();
  });

  it("shows loading, not the previous filter's rows, while a changed filter loads", async () => {
    stub(async (url) => {
      if (url.pathname !== "/v1/cases") return json({});
      if (url.searchParams.get("status") === "open") {
        return json({ cases: [{ ...kase, id: "open-1", account_id: "acct-open" }] });
      }
      return new Promise<Response>(() => {}); // the closed answer never arrives
    });
    render(<App />);
    expect(await screen.findByText("acct-open")).toBeInTheDocument();
    await userEvent.selectOptions(screen.getByLabelText("Status"), "closed");
    expect(await screen.findByText(/Loading cases/)).toBeInTheDocument();
    expect(screen.queryByText("acct-open")).toBeNull();
  });
});
