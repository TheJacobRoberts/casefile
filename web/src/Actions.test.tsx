import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "./App";
import { setToken } from "./auth";
import { fetchMock, json, kase, pairsOf, requested, session, stub, USERS, writes } from "./test-helpers";
import { formatTime } from "./format";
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
  await screen.findByRole("button", { name: "Copy acct-9" }); // account section loaded
  return b;
}

// Holds the next mutations until released.
function gate(b: Awaited<ReturnType<typeof openCase>>) {
  let open!: () => void;
  b.state.gate = new Promise<void>((r) => (open = r));
  return { release: () => act(async () => open()) };
}

// What Chrome does to the focused button when it becomes disabled.
function dropFocus() {
  act(() => (document.activeElement as HTMLElement | null)?.blur());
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
    expect(screen.queryByRole("button", { name: "Reopen case" })).toBeNull(); // open cases only offer close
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
    // On the status line (the timeline's own "assignee" pair also says analyst-2).
    const assignee = screen.getByText("Assignee", { selector: "dt" }).parentElement!;
    await waitFor(() => expect(within(assignee).getByText("analyst-2")).toBeInTheDocument());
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
    // Closing is confirmed in a dialog; its confirm button needs a resolution.
    await userEvent.click(screen.getByRole("button", { name: "Close case" }));
    expect(await screen.findByRole("button", { name: "Confirm close" })).toBeDisabled();
  });

  it("closes with the chosen resolution, then offers reopen, which reopens", async () => {
    await openCase("analyst");
    await userEvent.click(await screen.findByRole("button", { name: "Close case" }));
    await userEvent.selectOptions(await screen.findByLabelText("Resolution"), "legitimate");
    await userEvent.click(screen.getByRole("button", { name: "Confirm close" }));
    await waitFor(() => expect(writes()).toEqual([{ call: "POST /v1/cases/c1/close", body: { resolution: "legitimate" } }]));
    expect(await screen.findByText("closed (legitimate)")).toBeInTheDocument();

    await userEvent.click(await screen.findByRole("button", { name: "Reopen case" }));
    await waitFor(() => expect(writes().at(-1)!.call).toBe("POST /v1/cases/c1/reopen"));
    expect(await screen.findByRole("button", { name: "Close case" })).toBeInTheDocument();
  });

  it("requests a freeze and shows it as pending", async () => {
    await openCase("analyst");
    await userEvent.click(await screen.findByRole("button", { name: "Request freeze" }));
    await userEvent.click(await screen.findByRole("button", { name: "Send freeze request" }));
    await waitFor(() => expect(writes()).toEqual([{ call: "POST /v1/cases/c1/actions", body: { kind: "freeze" } }]));
    const history = (await screen.findByRole("heading", { name: "Actions" })).closest("section")!;
    const item = await within(history).findByRole("listitem");
    expect(item).toHaveTextContent("freezerequested");
    expect(item).toHaveTextContent("requested by analyst-1");
    expect(await screen.findByText(/freeze request is already waiting/)).toBeInTheDocument();
  });

  it("requests an unfreeze for a frozen account", async () => {
    await openCase("analyst", { accountStatus: "frozen" });
    await userEvent.click(await screen.findByRole("button", { name: "Request unfreeze" }));
    await userEvent.click(await screen.findByRole("button", { name: "Send unfreeze request" }));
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
    // Focus does not fall to the page: it goes back to the comment box to fix and resend.
    await waitFor(() => expect(screen.getByLabelText("Comment")).toHaveFocus());
  });

  it("returns focus to the bar when a bar button's request fails", async () => {
    const b = await openCase("lead");
    b.state.fail = { status: 409, error: "case is closed" };
    await userEvent.click(await screen.findByRole("button", { name: "Assign to me" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("case is closed");
    await waitFor(() => expect(screen.getByRole("region", { name: "Case controls" })).toHaveFocus());
  });

  it("keeps focus in the close dialog on its confirm after a failure", async () => {
    const b = await openCase("lead");
    await userEvent.click(await screen.findByRole("button", { name: "Close case" }));
    await userEvent.selectOptions(await screen.findByLabelText("Resolution"), "fraud");
    b.state.fail = { status: 422, error: "bad resolution" };
    const gated = gate(b);
    const confirm = screen.getByRole("button", { name: "Confirm close" });
    await userEvent.click(confirm);
    await waitFor(() => expect(confirm).toBeDisabled());
    dropFocus(); // Chrome drops focus from a button that becomes disabled; jsdom does not
    expect(confirm).not.toHaveFocus();
    await gated.release();
    expect(await within(screen.getByRole("dialog")).findByRole("alert")).toHaveTextContent("bad resolution");
    await waitFor(() => expect(screen.getByRole("button", { name: "Confirm close" })).toHaveFocus());
  });

  it("refreshes after a 409 because the page was out of date", async () => {
    const b = await openCase("analyst");
    const before = gets("/v1/cases/c1");
    b.state.fail = { status: 409, error: "account is already frozen" };
    await userEvent.click(await screen.findByRole("button", { name: "Request freeze" }));
    await userEvent.click(await screen.findByRole("button", { name: "Send freeze request" }));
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
    expect(screen.getByRole("button", { name: "Assign to me" })).toBeDisabled();
    expect(writes()).toHaveLength(1);

    await act(async () => release());
    await waitFor(() => expect(writes()).toHaveLength(1));
    await waitFor(() => expect(screen.getByRole("button", { name: "Request freeze" })).toBeEnabled());
  });

  it("disables Reopen case on a closed case while a request is in flight", async () => {
    const b = await openCase("analyst", { kase: { status: "closed", resolution: "fraud" } });
    let release!: () => void;
    b.state.gate = new Promise<void>((r) => (release = r));
    await userEvent.type(await screen.findByLabelText("Comment"), "note");
    await userEvent.click(screen.getByRole("button", { name: "Add comment" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Reopen case" })).toBeDisabled());
    await act(async () => release());
    await waitFor(() => expect(screen.getByRole("button", { name: "Reopen case" })).toBeEnabled());
  });
});

describe("case status line", () => {
  // The dd beside a dt label in the status line.
  const value = (label: string) => screen.getByText(label, { selector: "dt" }).parentElement!.querySelector("dd")!;

  it("shows rule, score, status, assignee, account and age in one strip", async () => {
    await openCase("analyst", { kase: { assignee: "analyst-2", status: "in_review" } });
    expect(await screen.findByText("analyst-2", { selector: "dd" })).toBeInTheDocument();
    expect(value("Rule")).toHaveTextContent("card testing");
    expect(value("Score")).toHaveTextContent("80");
    expect(value("Score")).toHaveTextContent("High severity"); // in words, not only colour
    expect(value("Status")).toHaveTextContent("in review");
    expect(value("Account")).toHaveTextContent("acct-9");
    expect(value("Account")).toHaveClass("mono"); // identifiers are mono
    expect(screen.getByText("analyst-2", { selector: "dd" })).toHaveClass("mono");
    // The age reads relative; the exact time is machine-readable and on hover.
    const opened = value("Created").querySelector("time")!;
    expect(opened).toHaveAttribute("datetime", "2026-01-02T10:00:00Z");
    expect(opened).toHaveAttribute("title");
  });

  it("dates Created from created_at, not updated_at", async () => {
    await openCase("analyst", { kase: { updated_at: "2026-03-04T05:06:00Z" } });
    const opened = (await screen.findByText("Created", { selector: "dt" })).parentElement!.querySelector("time")!;
    expect(opened).toHaveAttribute("datetime", "2026-01-02T10:00:00Z");
    expect(opened.getAttribute("title")).toBe(formatTime("2026-01-02T10:00:00Z"));
  });

  it("shows a loading status in place of the strip until the case arrives", async () => {
    session.me = USERS.analyst;
    stub((url) => (url.pathname === "/v1/cases" ? json({ cases: [] }) : new Promise<Response>(() => {}))); // the case never arrives
    window.location.hash = "#/cases/c1";
    render(<App />);
    expect(await screen.findByRole("status", { name: "Loading case…" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Case controls" })).toBeNull();
  });

  it("says unassigned when nobody holds the case, and shows the resolution of a closed one", async () => {
    await openCase("analyst", { kase: { status: "closed", resolution: "fraud" } });
    expect(await screen.findByText("closed (fraud)")).toBeInTheDocument();
    expect(value("Assignee")).toHaveTextContent("unassigned");
  });
});

describe("close and freeze dialogs", () => {
  const detailPaths = ["/v1/cases/c1", "/v1/cases/c1/events", "/v1/cases/c1/account", "/v1/cases/c1/actions"];
  // Reads only: a POST to /actions would otherwise count as a refetch of it.
  const reads = (path: string) =>
    fetchMock.mock.calls.filter((c) => !(c[1] as RequestInit | undefined)?.method && new URL(String(c[0]), "http://localhost").pathname === path).length;

  it("opens the close dialog as a modal that states the consequence, and sends nothing until confirmed", async () => {
    const showModal = vi.spyOn(HTMLDialogElement.prototype, "showModal");
    try {
      await openCase("analyst");
      expect(screen.queryByRole("dialog")).toBeNull();
      await userEvent.click(await screen.findByRole("button", { name: "Close case" }));
      const dialog = await screen.findByRole("dialog", { name: "Close this case?" });
      expect(showModal).toHaveBeenCalledTimes(1); // the native modal is what traps focus
      expect(dialog).toHaveTextContent(/records your resolution/);
      expect(dialog).toHaveTextContent(/can be reopened/);
      expect(writes()).toEqual([]);
    } finally {
      showModal.mockRestore();
    }
  });

  it.each([
    ["Escape", () => userEvent.keyboard("{Escape}")],
    ["Cancel", () => userEvent.click(screen.getByRole("button", { name: "Cancel" }))],
  ])("closes the close dialog on %s, sends nothing and returns focus to the button that opened it", async (_name, dismiss) => {
    await openCase("analyst");
    const opener = await screen.findByRole("button", { name: "Close case" });
    await userEvent.click(opener);
    await userEvent.selectOptions(await screen.findByLabelText("Resolution"), "fraud");
    await dismiss();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(opener).toHaveFocus();
    expect(writes()).toEqual([]);
    // Reopening starts clean.
    await userEvent.click(opener);
    expect(await screen.findByLabelText("Resolution")).toHaveValue("");
  });

  it("states what a freeze does and that a lead must approve it, and returns focus on Escape", async () => {
    await openCase("analyst");
    const opener = await screen.findByRole("button", { name: "Request freeze" });
    await userEvent.click(opener);
    const dialog = await screen.findByRole("dialog", { name: "Request a freeze?" });
    expect(dialog).toHaveTextContent("Approval marks account acct-9 as frozen.");
    expect(within(dialog).getByText("acct-9")).toHaveClass("mono"); // identifiers are mono
    expect(dialog).toHaveTextContent("nothing changes until a lead approves it");
    await userEvent.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(opener).toHaveFocus();
    expect(writes()).toEqual([]);
  });

  it("states what an unfreeze does", async () => {
    await openCase("analyst", { accountStatus: "frozen" });
    await userEvent.click(await screen.findByRole("button", { name: "Request unfreeze" }));
    const dialog = await screen.findByRole("dialog", { name: "Request an unfreeze?" });
    expect(dialog).toHaveTextContent("Approval marks account acct-9 as active again.");
    expect(within(dialog).getByText("acct-9")).toHaveClass("mono");
    expect(dialog).toHaveTextContent("nothing changes until a lead approves it");
  });

  it("refreshes case, timeline, account and actions after a close, and puts focus on the bar", async () => {
    await openCase("analyst");
    const before = detailPaths.map(reads);
    await userEvent.click(await screen.findByRole("button", { name: "Close case" }));
    await userEvent.selectOptions(await screen.findByLabelText("Resolution"), "fraud");
    await userEvent.click(screen.getByRole("button", { name: "Confirm close" }));
    await waitFor(() => expect(detailPaths.map(reads)).toEqual(before.map((n) => n + 1)));
    expect(screen.queryByRole("dialog")).toBeNull();
    // The Close button is gone (Reopen took its place), so focus must not be lost.
    expect(await screen.findByRole("button", { name: "Reopen case" })).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Case controls" })).toHaveFocus();
  });

  it("refreshes after a freeze request and puts focus on the bar", async () => {
    await openCase("analyst");
    const before = detailPaths.map(reads);
    await userEvent.click(await screen.findByRole("button", { name: "Request freeze" }));
    await userEvent.click(await screen.findByRole("button", { name: "Send freeze request" }));
    await waitFor(() => expect(detailPaths.map(reads)).toEqual(before.map((n) => n + 1)));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(await screen.findByText(/freeze request is already waiting/)).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Case controls" })).toHaveFocus();
  });

  it("keeps the comment box focused after a comment, and the bar after an assignment", async () => {
    await openCase("analyst");
    await userEvent.type(await screen.findByLabelText("Comment"), "note");
    await userEvent.click(screen.getByRole("button", { name: "Add comment" }));
    await waitFor(() => expect(screen.getByLabelText("Comment")).toHaveFocus());
    await userEvent.click(screen.getByRole("button", { name: "Assign to me" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Assign to me" })).toBeNull());
    expect(screen.getByRole("region", { name: "Case controls" })).toHaveFocus();
  });

  it.each([
    [403, "permission denied: analyst role may not close"],
    [409, "case is closed"],
    [422, "resolution must be fraud or legitimate"],
  ])("shows a %i from a close inside the dialog, keeps the choice, and drops the message on Cancel", async (status, error) => {
    const b = await openCase("analyst");
    await userEvent.click(await screen.findByRole("button", { name: "Close case" }));
    await userEvent.selectOptions(await screen.findByLabelText("Resolution"), "fraud");
    b.state.fail = { status, error };
    await userEvent.click(screen.getByRole("button", { name: "Confirm close" }));
    const dialog = screen.getByRole("dialog");
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(error);
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(within(dialog).getByLabelText("Resolution")).toHaveValue("fraud");
    expect(within(dialog).getByRole("button", { name: "Confirm close" })).toBeEnabled();

    await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("shows a refused freeze request inside its dialog", async () => {
    const b = await openCase("analyst");
    await userEvent.click(await screen.findByRole("button", { name: "Request freeze" }));
    b.state.fail = { status: 403, error: "permission denied" };
    const gated = gate(b);
    const confirm = await screen.findByRole("button", { name: "Send freeze request" });
    await userEvent.click(confirm);
    await waitFor(() => expect(confirm).toBeDisabled());
    dropFocus(); // Chrome drops focus from a button that becomes disabled; jsdom does not
    expect(confirm).not.toHaveFocus();
    await gated.release();
    const alert = await within(screen.getByRole("dialog")).findByRole("alert");
    expect(alert).toHaveTextContent("permission denied");
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    // The confirm was disabled while the request ran: focus must not fall back to the page.
    // It goes to the confirm button, not the alert (alerts announce themselves; focusing one reads it twice).
    await waitFor(() => expect(screen.getByRole("button", { name: "Send freeze request" })).toHaveFocus());
    expect(alert).not.toHaveFocus();
  });

  it("does not show an earlier error in a dialog opened later", async () => {
    const b = await openCase("analyst");
    b.state.fail = { status: 422, error: "text must be 1 to 4000 characters" };
    await userEvent.type(await screen.findByLabelText("Comment"), "x");
    await userEvent.click(screen.getByRole("button", { name: "Add comment" }));
    expect(await screen.findByRole("alert")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Close case" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("disables the dialog's confirm and the bar while the request is in flight, and posts once", async () => {
    const b = await openCase("analyst");
    await userEvent.click(await screen.findByRole("button", { name: "Request freeze" }));
    const confirm = await screen.findByRole("button", { name: "Send freeze request" });
    let release!: () => void;
    b.state.gate = new Promise<void>((r) => (release = r));
    await userEvent.dblClick(confirm);

    await waitFor(() => expect(confirm).toBeDisabled());
    expect(screen.getByRole("button", { name: "Close case" })).toBeDisabled();
    expect(writes()).toHaveLength(1);

    await act(async () => release());
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(writes()).toHaveLength(1);
  });

  it("keeps the close confirm disabled while a request is in flight", async () => {
    const b = await openCase("analyst");
    await userEvent.click(await screen.findByRole("button", { name: "Close case" }));
    await userEvent.selectOptions(await screen.findByLabelText("Resolution"), "fraud");
    let release!: () => void;
    b.state.gate = new Promise<void>((r) => (release = r));
    const confirm = screen.getByRole("button", { name: "Confirm close" });
    await userEvent.click(confirm);
    await waitFor(() => expect(confirm).toBeDisabled());
    expect(writes()).toHaveLength(1);
    await act(async () => release());
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("keeps Reassign disabled while a request is in flight", async () => {
    const b = await openCase("lead");
    await userEvent.selectOptions(await screen.findByLabelText("Reassign to"), "analyst-2");
    const gated = gate(b);
    const reassign = screen.getByRole("button", { name: "Reassign" });
    expect(reassign).toBeEnabled();
    await userEvent.click(reassign);
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(reassign).toBeDisabled(); // a user is still chosen, so only the request disables it
    expect(screen.getByLabelText("Reassign to")).toHaveValue("analyst-2");
    await gated.release();
    await waitFor(() => expect(reassign).toBeDisabled()); // chosen user cleared
  });
});

describe("where focus goes when a request settles", () => {
  const bar = () => screen.getByRole("region", { name: "Case controls" });

  it("leaves focus where the user put it after a success", async () => {
    const b = await openCase("lead");
    const gated = gate(b);
    const assign = await screen.findByRole("button", { name: "Assign to me" });
    await userEvent.click(assign);
    await waitFor(() => expect(assign).toBeDisabled());
    await userEvent.click(screen.getByLabelText("Comment")); // the user moves on while it runs
    await gated.release();
    await waitFor(() => expect(screen.queryByRole("button", { name: "Assign to me" })).toBeNull());
    await userEvent.keyboard("kept");
    expect(screen.getByLabelText("Comment")).toHaveFocus();
    expect(screen.getByLabelText("Comment")).toHaveValue("kept");
  });

  it("leaves focus where the user put it after a failure", async () => {
    const b = await openCase("lead");
    b.state.fail = { status: 409, error: "case is closed" };
    const gated = gate(b);
    const assign = await screen.findByRole("button", { name: "Assign to me" });
    await userEvent.click(assign);
    await waitFor(() => expect(assign).toBeDisabled());
    const back = screen.getByRole("link", { name: "Back to queue" });
    act(() => back.focus());
    await gated.release();
    expect(await screen.findByRole("alert")).toHaveTextContent("case is closed");
    expect(back).toHaveFocus();
  });

  it("ignores a second submit while one is in flight: focus does not move to the comment box", async () => {
    const b = await openCase("analyst");
    await userEvent.type(await screen.findByLabelText("Comment"), "once");
    const gated = gate(b);
    await userEvent.click(screen.getByRole("button", { name: "Add comment" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Add comment" })).toBeDisabled());
    const back = screen.getByRole("link", { name: "Back to queue" });
    act(() => back.focus());
    await act(async () => {
      fireEvent.submit(screen.getByLabelText("Comment").closest("form")!);
    });
    expect(back).toHaveFocus();
    expect(writes()).toHaveLength(1);
    await gated.release();
    await waitFor(() => expect(screen.getByLabelText("Comment")).toHaveValue(""));
    expect(back).toHaveFocus();
  });

  it("ends on the bar, not the page, when Escape closed the dialog and the request then failed", async () => {
    const b = await openCase("analyst");
    await userEvent.click(await screen.findByRole("button", { name: "Close case" }));
    await userEvent.selectOptions(await screen.findByLabelText("Resolution"), "fraud");
    b.state.fail = { status: 409, error: "case is closed" };
    const gated = gate(b);
    const confirm = screen.getByRole("button", { name: "Confirm close" });
    await userEvent.click(confirm);
    await waitFor(() => expect(confirm).toBeDisabled());
    await userEvent.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).toBeNull();
    dropFocus(); // the opener is disabled, so Chrome leaves focus on the page
    await gated.release();
    expect(await screen.findByRole("alert")).toHaveTextContent("case is closed");
    await waitFor(() => expect(bar()).toHaveFocus());
  });
});

describe("second submit before the re-render", () => {
  it("is ignored: two submits of the comment form in one tick post once", async () => {
    await openCase("analyst");
    await userEvent.type(await screen.findByLabelText("Comment"), "once");
    const form = screen.getByLabelText("Comment").closest("form")!;
    // No render happens between the two events, so only the in-flight ref can stop the second.
    act(() => {
      fireEvent.submit(form);
      fireEvent.submit(form);
    });
    await waitFor(() => expect(screen.getByLabelText("Comment")).toHaveValue(""));
    expect(writes()).toHaveLength(1);
  });
});

describe("a closed case for a lead", () => {
  it("offers reopen and comment only: no reassign, assign or close", async () => {
    await openCase("lead", { kase: { status: "closed", resolution: "fraud" } });
    expect(await screen.findByRole("button", { name: "Reopen case" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Add comment" })).toBeInTheDocument();
    expect(screen.queryByLabelText("Reassign to")).toBeNull();
    expect(screen.queryByRole("button", { name: "Reassign" })).toBeNull();
    for (const name of ["Close case", "Assign to me", "Request freeze"]) {
      expect(screen.queryByRole("button", { name })).toBeNull();
    }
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
    const items = await screen.findAllByRole("listitem");
    // Exactly one list request, with the state filter (each row also reads its account).
    expect(requested().filter((u) => u.pathname === "/v1/actions").map((u) => u.search)).toEqual(["?state=requested"]);
    expect(items).toHaveLength(2);
    expect(items[0].querySelector(".appr-who")).toHaveTextContent("requested by analyst-1");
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
    expect(requested()).toEqual([]); // no list, no account lookups: nothing at all
  });

  it("shows an empty state", async () => {
    await openApprovals("lead", []);
    expect(await screen.findByText("No pending approvals.")).toBeInTheDocument();
  });
});

describe("approvals decision list", () => {
  const pending = [
    action({ id: "a1", requested_by: "analyst-1", account_id: "acct-1" }),
    action({ id: "a2", requested_by: "analyst-1", account_id: "acct-2", kind: "unfreeze", case_id: "c2" }),
    action({ id: "a3", requested_by: "lead-1", account_id: "acct-3", case_id: "c3" }),
  ];
  const listGets = () => requested().filter((u) => u.pathname === "/v1/actions").length;

  async function open(init: Parameters<typeof backend>[0] = {}) {
    session.me = USERS.lead;
    const b = backend({ actions: structuredClone(pending), ...init });
    stub(b.handler);
    window.location.hash = "#/approvals";
    render(<App />);
    await screen.findAllByRole("listitem");
    return b;
  }
  const row = (n: number) => within(screen.getAllByRole("listitem")[n]);
  const reasonOf = (n: number) => row(n).getByRole("textbox") as HTMLInputElement;

  it("shows the case, who asked, when, and the account's state as a word on every request", async () => {
    await open({ accountStatus: "frozen" });
    const first = row(0);
    expect(first.getByText("freeze")).toBeInTheDocument();
    expect(screen.getAllByRole("listitem")[0].querySelector(".appr-who")).toHaveTextContent("requested by analyst-1");
    // An identifier is mono here as on the case page.
    expect(first.getByText("analyst-1")).toHaveClass("mono");
    expect(first.getByRole("button", { name: "Copy acct-1" })).toBeInTheDocument();
    expect(first.getByRole("button", { name: "Copy c1" })).toBeInTheDocument();
    expect(first.getByRole("link", { name: "Open case" })).toHaveAttribute("href", "#/cases/c1");
    await waitFor(() => expect(pairsOf(screen.getAllByRole("listitem")[0])["Account status"]).toBe("frozen"));
    // c2 and c3 have no account in the fake: the lookup failing says so and does not hide the request.
    await waitFor(() => expect(pairsOf(screen.getAllByRole("listitem")[1])["Account status"]).toBe("unavailable"));
    expect(row(1).getByRole("button", { name: "Approve" })).toBeInTheDocument();
  });

  it("copies an identifier through the page's status line only after the write succeeded", async () => {
    const user = userEvent.setup(); // replaces navigator.clipboard, so first
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    await open();
    await user.click(row(0).getByRole("button", { name: "Copy acct-1" }));
    await waitFor(() => expect(screen.getByRole("status", { name: "" })).toHaveTextContent("Copied acct-1"));
    expect(writeText).toHaveBeenCalledWith("acct-1");
  });

  it("names the decision buttons' group by the action and account they apply to", async () => {
    await open();
    const group = screen.getByRole("group", { name: "Decision for freeze on acct-1" });
    expect(within(group).getByRole("button", { name: "Approve" })).toBeInTheDocument();
    expect(within(group).getByRole("button", { name: "Reject" })).toBeInTheDocument();
    // Approve and Reject differ by their words and, on a lead's own request, by presence.
    expect(within(screen.getByRole("group", { name: "Decision for freeze on acct-3" })).queryByRole("button", { name: "Approve" })).toBeNull();
  });

  it("refetches the list and drops the row after a successful decision", async () => {
    await open();
    expect(listGets()).toBe(1);
    await userEvent.type(reasonOf(0), "checked");
    await userEvent.click(row(0).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(listGets()).toBe(2));
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
    expect(screen.queryByLabelText("Reason for freeze on acct-1")).toBeNull();
  });

  it("after a refused decision: keeps the row, its typed reason and the list, shows the message and reads no list again", async () => {
    const b = await open();
    b.state.fail = { status: 409, error: "action is not pending" };
    await userEvent.type(reasonOf(0), "my reason");
    await userEvent.click(row(0).getByRole("button", { name: "Approve" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("action is not pending");
    expect(listGets()).toBe(1); // not treated as decided: no refetch
    expect(screen.getAllByRole("listitem")).toHaveLength(3);
    expect(reasonOf(0)).toHaveValue("my reason");
    expect(row(0).getByRole("button", { name: "Approve" })).toBeEnabled();
    // The alert belongs to the row that failed.
    expect(within(screen.getAllByRole("listitem")[1]).queryByRole("alert")).toBeNull();
  });

  it("ignores a second submit before the re-render: one request, no alert, and nothing reloaded until the first settles", async () => {
    const b = await open();
    const g = gate(b as never);
    await userEvent.type(reasonOf(0), "once");
    const approve = row(0).getByRole("button", { name: "Approve" });
    act(() => {
      fireEvent.click(approve);
      fireEvent.click(approve); // no render between: only the in-flight ref can stop it
    });
    await waitFor(() => expect(approve).toBeDisabled());
    expect(writes()).toHaveLength(1);
    expect(listGets()).toBe(1); // the ignored call did not count as a decision
    expect(screen.queryByRole("alert")).toBeNull();
    await g.release();
    await waitFor(() => expect(listGets()).toBe(2));
    expect(writes()).toHaveLength(1);
  });

  it("sends one request for a double-click on Approve and on Reject", async () => {
    for (const verb of ["Approve", "Reject"]) {
      cleanup();
      vi.unstubAllGlobals();
      const b = await open();
      const g = gate(b as never);
      await userEvent.type(reasonOf(0), "dbl");
      await userEvent.dblClick(row(0).getByRole("button", { name: verb }));
      await g.release();
      await waitFor(() => expect(listGets()).toBe(2));
      expect(writes()).toHaveLength(1);
    }
  });

  it("disables every row's buttons and Refresh while any decision is in flight", async () => {
    const b = await open();
    const g = gate(b as never);
    await userEvent.type(reasonOf(0), "one");
    await userEvent.type(reasonOf(1), "two");
    await userEvent.click(row(0).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(row(1).getByRole("button", { name: "Approve" })).toBeDisabled());
    expect(row(1).getByRole("button", { name: "Reject" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Refresh" })).toBeDisabled();
    await g.release();
    await waitFor(() => expect(screen.getByRole("button", { name: "Refresh" })).toBeEnabled());
  });

  it("Refresh reads the list again", async () => {
    await open();
    await userEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => expect(listGets()).toBe(2));
  });

  it("moves focus to the next request's reason field when a decided row leaves, and to the heading after the last", async () => {
    const b = await open();
    const g = gate(b as never);
    await userEvent.type(reasonOf(0), "yes");
    await userEvent.click(row(0).getByRole("button", { name: "Approve" }));
    dropFocus(); // what Chrome does to the pressed, now disabled, button
    await g.release();
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
    await waitFor(() => expect(reasonOf(0)).toHaveFocus()); // acct-2, the next one
    b.state.gate = null;
    // The last row: nothing after it, so the previous one gets focus.
    await userEvent.type(reasonOf(1), "no");
    await userEvent.click(row(1).getByRole("button", { name: "Reject" }));
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(1));
    await waitFor(() => expect(reasonOf(0)).toHaveFocus());
    // Deciding the only row left leaves the heading.
    await userEvent.type(reasonOf(0), "x");
    await userEvent.click(row(0).getByRole("button", { name: "Reject" }));
    expect(await screen.findByText("No pending approvals.")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("heading", { name: "Approvals" })).toHaveFocus());
  });

  it("moves focus to the FOLLOWING request's reason field when a middle row is decided", async () => {
    const b = await open();
    const g = gate(b as never);
    await userEvent.type(reasonOf(1), "yes");
    await userEvent.click(row(1).getByRole("button", { name: "Approve" }));
    dropFocus();
    await g.release();
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
    // Rows now: acct-1, acct-3. The next one after the decided acct-2 is acct-3.
    await waitFor(() => expect(screen.getByLabelText("Reason for freeze on acct-3")).toHaveFocus());
  });

  it("reads each row's account status again on Refresh and after a decision", async () => {
    const same = pending.map((a) => ({ ...a, case_id: "c1" }));
    const b = await open({ actions: structuredClone(same), accountStatus: "active" });
    const status = (n: number) => pairsOf(screen.getAllByRole("listitem")[n])["Account status"];
    await waitFor(() => expect(status(0)).toBe("active"));
    b.state.accountStatus = "frozen";
    await userEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => expect(status(0)).toBe("frozen"));
    await waitFor(() => expect(status(1)).toBe("frozen"));
    b.state.accountStatus = "active";
    await userEvent.type(reasonOf(0), "yes");
    await userEvent.click(row(0).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
    await waitFor(() => expect(status(0)).toBe("active"));
  });

  it("puts focus on the heading when the decision went through but the list cannot be read again", async () => {
    const b = await open();
    let listFails = false;
    stub(async (url, init) => (listFails && url.pathname === "/v1/actions" ? json({ error: "boom" }, 500) : b.handler(url, init)));
    const g = gate(b as never);
    await userEvent.type(reasonOf(0), "yes");
    await userEvent.click(row(0).getByRole("button", { name: "Approve" }));
    dropFocus();
    listFails = true;
    await g.release();
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load pending requests: boom");
    await waitFor(() => expect(screen.getByRole("heading", { name: "Approvals" })).toHaveFocus());
  });

  it("does not move focus to the heading after a failed re-read when the user moved it", async () => {
    const b = await open();
    let listFails = false;
    stub(async (url, init) => (listFails && url.pathname === "/v1/actions" ? json({ error: "boom" }, 500) : b.handler(url, init)));
    const g = gate(b as never);
    await userEvent.type(reasonOf(0), "yes");
    await userEvent.click(row(0).getByRole("button", { name: "Approve" }));
    const queue = screen.getByRole("link", { name: "Queue" });
    act(() => queue.focus()); // somewhere that survives the failed re-read
    listFails = true;
    await g.release();
    await screen.findByRole("alert");
    expect(queue).toHaveFocus();
  });

  it("does not take focus from where the user moved it while the decision ran", async () => {
    const b = await open();
    const g = gate(b as never);
    await userEvent.type(reasonOf(0), "yes");
    await userEvent.click(row(0).getByRole("button", { name: "Approve" }));
    await userEvent.click(screen.getByRole("button", { name: "Copy c2" }));
    const copy = screen.getByRole("button", { name: "Copy c2" });
    expect(copy).toHaveFocus();
    await g.release();
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
    expect(screen.getByRole("button", { name: "Copy c2" })).toHaveFocus();
  });

  it("does not take focus either when the user moves it after the decision settled but before the refreshed list arrives", async () => {
    const b = await open();
    let releaseList!: () => void;
    let listHeld: Promise<void> | null = null;
    stub(async (url, init) => {
      if (listHeld && url.pathname === "/v1/actions") await listHeld;
      return b.handler(url, init);
    });
    await userEvent.type(reasonOf(0), "yes");
    listHeld = new Promise<void>((r) => (releaseList = r));
    await userEvent.click(row(0).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(writes()).toHaveLength(1));
    dropFocus(); // the decision settled with focus on the page body
    await userEvent.click(screen.getByRole("button", { name: "Copy c2" }));
    await act(async () => releaseList());
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
    expect(screen.getByRole("button", { name: "Copy c2" })).toHaveFocus();
  });

  it("returns focus to the pressed button after a refused decision, unless the user moved it", async () => {
    const b = await open();
    b.state.fail = { status: 409, error: "nope" };
    const g = gate(b as never);
    await userEvent.type(reasonOf(0), "yes");
    await userEvent.click(row(0).getByRole("button", { name: "Reject" }));
    dropFocus();
    await g.release();
    await screen.findByRole("alert");
    await waitFor(() => expect(row(0).getByRole("button", { name: "Reject" })).toHaveFocus());
    // Second round: the user moves to another row's field meanwhile.
    const g2 = gate(b as never);
    await userEvent.click(row(0).getByRole("button", { name: "Approve" }));
    await userEvent.click(reasonOf(1));
    await g2.release();
    await waitFor(() => expect(row(0).getByRole("button", { name: "Approve" })).toBeEnabled());
    expect(reasonOf(1)).toHaveFocus();
  });

  it("shows a skeleton while the list loads and an alert when it cannot be read", async () => {
    session.me = USERS.lead;
    let fail = true;
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    stub(async (url) => {
      if (url.pathname === "/v1/actions") {
        await held;
        return fail ? json({ error: "boom" }, 500) : json({ actions: [] });
      }
      return json({ error: "x" }, 404);
    });
    window.location.hash = "#/approvals";
    render(<App />);
    expect(await screen.findByRole("status", { name: "Loading approvals…" })).toBeInTheDocument();
    await act(async () => release());
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load pending requests: boom");
    fail = false;
    await userEvent.click(screen.getByRole("button", { name: "Refresh" }));
    expect(await screen.findByText("No pending approvals.")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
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
    const item = screen.getByText("risk score changed").closest("li")!;
    // The empty "note" is left out; the nested value is JSON.
    expect(pairsOf(item)).toEqual({ detail: '{"from":40,"to":80}' });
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
    await userEvent.click(await screen.findByRole("button", { name: "Closed" }));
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
    await userEvent.click(await screen.findByRole("button", { name: "Closed" }));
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
    await userEvent.click(screen.getByRole("button", { name: "Closed" }));
    expect(await screen.findByText(/Loading cases/)).toBeInTheDocument();
    expect(screen.queryByText("acct-open")).toBeNull();
  });
});
