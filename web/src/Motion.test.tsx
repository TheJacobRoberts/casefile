import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "./App";
import { setToken } from "./auth";
import { json, kase, session, stub, USERS, writes } from "./test-helpers";
import type { Case, CaseAction } from "./types";

// A small in-memory backoffice for case c1 (queue, case, mutations, approvals).
function backend() {
  const state = {
    kase: { ...kase } as Case,
    actions: [
      {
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
      },
    ] as CaseAction[],
    events: [{ id: 1, type: "created", actor: "scorer", payload: { rule: "card_testing" }, at: "2026-01-02T10:00:00Z" }] as {
      id: number;
      type: string;
      actor: string;
      payload: unknown;
      at: string;
    }[],
    status: "active",
    recommendation: null as unknown,
    fail: null as null | { status: number; error: string },
    gate: null as null | Promise<void>,
  };
  const event = (type: string, payload: unknown) =>
    state.events.push({ id: state.events.length + 1, type, actor: (session.me as { id: string }).id, payload, at: "2026-01-02T11:00:00Z" });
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
      if (p === "/v1/cases/c1/account") return json({ account_id: "acct-9", status: state.status, payments: [], devices: [], linked_accounts: [] });
      if (p === "/v1/cases/c1/actions") return json({ actions: state.actions });
      if (p === "/v1/cases/c1/recommendation") return json({ recommendation: state.recommendation });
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
      event("reopened", {});
      return json(state.kase);
    }
    if (method === "POST" && p === "/v1/cases/c1/actions") {
      event("action_requested", { kind: body.kind });
      return json({ id: "a2" }, 201);
    }
    const decide = /^\/v1\/actions\/([^/]+)\/(approve|reject)$/.exec(p);
    if (method === "POST" && decide) {
      const a = state.actions.find((x) => x.id === decide[1])!;
      a.state = decide[2] === "approve" ? "executed" : "rejected";
      return json(a);
    }
    return json({ error: "not found" }, 404);
  };
  return { state, handler };
}

async function openCase(as: "analyst" | "lead" = "analyst", init?: (b: ReturnType<typeof backend>) => void) {
  session.me = USERS[as];
  const b = backend();
  init?.(b);
  stub(b.handler);
  window.location.hash = "#/cases/c1";
  render(<App />);
  await screen.findByRole("button", { name: "Copy acct-9" });
  return b;
}

const notifications = () => screen.getByRole("log", { name: "Notifications" });
const toastTexts = () => [...notifications().querySelectorAll(".toast p")].map((p) => p.textContent);

beforeEach(() => {
  setToken("dev-token-analyst-1");
  session.me = USERS.analyst;
  window.location.hash = "";
});
afterEach(() => {
  vi.unstubAllGlobals();
});

describe("a toast confirms each successful change, once", () => {
  it("says Assigned to you after Assign to me", async () => {
    await openCase();
    await userEvent.click(screen.getByRole("button", { name: "Assign to me" }));
    await waitFor(() => expect(toastTexts()).toEqual(["Assigned to you"]));
  });

  it("names the assignee after a reassignment", async () => {
    await openCase("lead");
    await userEvent.selectOptions(screen.getByLabelText("Reassign to"), "analyst-1");
    await userEvent.click(screen.getByRole("button", { name: "Reassign" }));
    await waitFor(() => expect(toastTexts()).toEqual(["Reassigned to analyst-1"]));
  });

  it("says Comment added after a comment, and the comment box keeps focus", async () => {
    await openCase();
    await userEvent.type(screen.getByLabelText("Comment"), "looks bad");
    await userEvent.click(screen.getByRole("button", { name: "Add comment" }));
    await waitFor(() => expect(toastTexts()).toEqual(["Comment added"]));
    await waitFor(() => expect(screen.getByLabelText("Comment")).toHaveFocus());
  });

  it("names the resolution after Confirm close", async () => {
    await openCase();
    await userEvent.click(screen.getByRole("button", { name: "Close case" }));
    await userEvent.selectOptions(screen.getByLabelText("Resolution"), "fraud");
    await userEvent.click(screen.getByRole("button", { name: "Confirm close" }));
    await waitFor(() => expect(toastTexts()).toEqual(["Case closed as fraud"]));
  });

  it("says Case reopened after Reopen case", async () => {
    await openCase("analyst", (b) => (b.state.kase.status = "closed"));
    await userEvent.click(screen.getByRole("button", { name: "Reopen case" }));
    await waitFor(() => expect(toastTexts()).toEqual(["Case reopened"]));
  });

  it("says a freeze was requested, not that anything was frozen", async () => {
    await openCase("analyst", (b) => (b.state.actions = []));
    await userEvent.click(await screen.findByRole("button", { name: "Request freeze" }));
    await userEvent.click(screen.getByRole("button", { name: "Send freeze request" }));
    await waitFor(() => expect(toastTexts()).toEqual(["Freeze requested"]));
  });

  it("says an unfreeze was requested for a frozen account, not a freeze", async () => {
    await openCase("analyst", (b) => {
      b.state.actions = [];
      b.state.status = "frozen";
    });
    await userEvent.click(await screen.findByRole("button", { name: "Request unfreeze" }));
    await userEvent.click(screen.getByRole("button", { name: "Send unfreeze request" }));
    await waitFor(() => expect(toastTexts()).toEqual(["Unfreeze requested"]));
  });

  it.each([
    ["Approve", "Freeze request approved"],
    ["Reject", "Freeze request rejected"],
  ])("says %s was recorded on the approvals page", async (button, text) => {
    session.me = USERS.lead;
    const b = backend();
    stub(b.handler);
    window.location.hash = "#/approvals";
    render(<App />);
    await userEvent.type(await screen.findByRole("textbox", { name: "Reason for freeze on acct-9" }), "checked");
    await userEvent.click(screen.getByRole("button", { name: button }));
    await waitFor(() => expect(toastTexts()).toEqual([text]));
  });

  it("shows no toast when the change fails, and the failure alert stays where it was", async () => {
    const b = await openCase();
    b.state.fail = { status: 403, error: "not allowed" };
    await userEvent.click(screen.getByRole("button", { name: "Assign to me" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("not allowed");
    expect(toastTexts()).toEqual([]);
  });

  async function approvals() {
    session.me = USERS.lead;
    const b = backend();
    stub(b.handler);
    window.location.hash = "#/approvals";
    render(<App />);
    await userEvent.type(await screen.findByRole("textbox", { name: "Reason for freeze on acct-9" }), "checked");
    return b;
  }

  it("shows no toast when a decision fails on the approvals page, only the alert in its row", async () => {
    const b = await approvals();
    b.state.fail = { status: 409, error: "already decided" };
    await userEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("already decided");
    expect(toastTexts()).toEqual([]);
  });

  it("shows one toast, and sends one request, for a double click on Approve while the first is in flight", async () => {
    const b = await approvals();
    let open!: () => void;
    b.state.gate = new Promise<void>((r) => (open = r));
    const approve = screen.getByRole("button", { name: "Approve" });
    act(() => {
      approve.click();
      approve.click();
    });
    await act(async () => open());
    await waitFor(() => expect(toastTexts()).toEqual(["Freeze request approved"]));
    expect(writes()).toEqual([{ call: "POST /v1/actions/a1/approve", body: { reason: "checked" } }]);
  });

  it("shows no toast for a submit that was ignored because one was in flight, only one for the request that ran", async () => {
    const b = await openCase();
    let open!: () => void;
    b.state.gate = new Promise<void>((r) => (open = r));
    await userEvent.type(screen.getByLabelText("Comment"), "once");
    const form = screen.getByLabelText("Comment").closest("form")!;
    act(() => {
      form.requestSubmit();
      form.requestSubmit();
    });
    await act(async () => open());
    await waitFor(() => expect(toastTexts()).toEqual(["Comment added"]));
    expect(writes()).toHaveLength(1);
  });

  it("shows no toast for a comment that is only spaces", async () => {
    await openCase();
    await userEvent.type(screen.getByLabelText("Comment"), "   ");
    screen.getByLabelText("Comment").closest("form")!.requestSubmit();
    // Then a real comment. Wait for what only the real submit produces (its timeline entry), then
    // give a late toast from the blank one time to land: exactly one toast, one write.
    await userEvent.clear(screen.getByLabelText("Comment"));
    await userEvent.type(screen.getByLabelText("Comment"), "real");
    await userEvent.click(screen.getByRole("button", { name: "Add comment" }));
    await screen.findByText("real");
    await waitFor(() => expect(toastTexts()).toContain("Comment added"));
    await new Promise((r) => setTimeout(r, 400));
    expect(toastTexts()).toEqual(["Comment added"]);
    expect(writes()).toEqual([{ call: "POST /v1/cases/c1/comments", body: { text: "real" } }]);
  });

  it("signs out with the toasts cleared: the next sign-in starts with none", async () => {
    await openCase();
    await userEvent.click(screen.getByRole("button", { name: "Assign to me" }));
    await waitFor(() => expect(toastTexts()).toEqual(["Assigned to you"]));
    await userEvent.click(screen.getByRole("button", { name: /Test Analyst One/ }));
    await userEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await userEvent.click(await screen.findByRole("button", { name: "Sign in as analyst-1" }));
    await screen.findByRole("button", { name: /Test Analyst One/ });
    expect(toastTexts()).toEqual([]);
  });

  it("never moves focus into the toast, and leaves the focus rules after a request as they were", async () => {
    await openCase();
    await userEvent.click(screen.getByRole("button", { name: "Assign to me" }));
    await waitFor(() => expect(toastTexts()).toEqual(["Assigned to you"]));
    await waitFor(() => expect(screen.getByRole("region", { name: "Case controls" })).toHaveFocus());
    expect(notifications().contains(document.activeElement)).toBe(false);
  });

  it("keeps the toast when the user leaves the case for the queue", async () => {
    await openCase();
    await userEvent.click(screen.getByRole("button", { name: "Assign to me" }));
    await waitFor(() => expect(toastTexts()).toEqual(["Assigned to you"]));
    await userEvent.click(screen.getByRole("link", { name: "Back to queue" }));
    expect(toastTexts()).toEqual(["Assigned to you"]);
  });
});

describe("a new timeline entry washes in once", () => {
  const entry = (name: string) => screen.getByText(name, { selector: "strong" }).closest("li")!;

  it("marks the entry a change added, and not the entries the page loaded with", async () => {
    await openCase();
    expect(entry("Case opened")).not.toHaveAttribute("data-new");
    await userEvent.type(screen.getByLabelText("Comment"), "hello");
    await userEvent.click(screen.getByRole("button", { name: "Add comment" }));
    await waitFor(() => expect(entry("Comment added")).toHaveAttribute("data-new", "true"));
    expect(entry("Case opened")).not.toHaveAttribute("data-new");
  });

  it("does not mark anything when the timeline first shows", async () => {
    await openCase("analyst", (b) => b.state.events.push({ id: 2, type: "assigned", actor: "analyst-1", payload: {}, at: "2026-01-02T10:30:00Z" }));
    // Both entries are on the page before looking: the timeline has shown.
    await screen.findByText("Assigned", { selector: "strong" });
    expect(entry("Case opened")).toBeInTheDocument();
    expect(document.querySelectorAll('[data-new="true"]')).toHaveLength(0);
  });

  it("is separate from the evidence highlight: the cited entry has data-hit only, the new one data-new only", async () => {
    Element.prototype.scrollIntoView = vi.fn();
    await openCase("analyst", (b) => {
      b.state.recommendation = {
        id: "r1",
        case_id: "c1",
        verdict: "fraud",
        confidence: 0.8,
        reasoning: "Looks like testing.",
        evidence_ids: ["timeline:1"],
        model: "stub-triage-1",
        prompt_version: "triage-v1",
        created_by: "triage-agent",
        created_at: "2026-01-02T10:00:30Z",
      };
    });
    // The new entry first: any later click would move focus off the cited entry, which ends its highlight.
    await userEvent.type(screen.getByLabelText("Comment"), "hello");
    await userEvent.click(screen.getByRole("button", { name: "Add comment" }));
    await waitFor(() => expect(entry("Comment added")).toHaveAttribute("data-new", "true"));
    await userEvent.click(await screen.findByRole("button", { name: "Show timeline:1 in the timeline" }));
    expect(entry("Case opened")).toHaveAttribute("data-hit", "true");
    expect(entry("Case opened")).not.toHaveAttribute("data-new");
    expect(entry("Comment added")).toHaveAttribute("data-new", "true");
    expect(entry("Comment added")).not.toHaveAttribute("data-hit");
  });
});

describe("opening a case from the queue", () => {
  async function queue() {
    session.me = USERS.analyst;
    const b = backend();
    stub(b.handler);
    render(<App />);
    return screen.findByRole("link", { name: /card.testing/i });
  }

  it("opens the case at once, takes focus on the heading, and the URL changes", async () => {
    await userEvent.click(await queue());
    expect(window.location.hash).toBe("#/cases/c1");
    expect(await screen.findByRole("heading", { name: "Case" })).toBeInTheDocument();
    await screen.findByRole("button", { name: "Copy acct-9" });
    await waitFor(() => expect(screen.getByRole("heading", { name: "Case" })).toHaveFocus());
  });

  it("goes back to the queue and focuses the row that was open", async () => {
    await userEvent.click(await queue());
    await userEvent.click(await screen.findByRole("link", { name: "Back to queue" }));
    expect(window.location.hash).toBe("#/");
    const row = await screen.findByRole("link", { name: /card.testing/i });
    await waitFor(() => expect(row).toHaveFocus());
  });

  it("follows the browser's own back button", async () => {
    await userEvent.click(await queue());
    await screen.findByRole("heading", { name: "Case" });
    act(() => {
      window.location.hash = "#/";
    });
    expect(await screen.findByRole("link", { name: /card.testing/i })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Case" })).toBeNull();
  });
});
