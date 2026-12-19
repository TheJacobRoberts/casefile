import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { readFileSync } from "node:fs";
import { App } from "./App";
import { setToken } from "./auth";
import { json, kase, pairsOf, stub, type Handler } from "./test-helpers";

const EVENTS = [
  { id: 1, type: "created", actor: "scorer", payload: {}, at: "2026-01-02T10:00:00Z" },
  { id: 2, type: "commented", actor: "analyst-1", payload: { text: "Looks like testing" }, at: "2026-01-02T10:05:00Z" },
  { id: 3, type: "action_requested", actor: "analyst-1", payload: { kind: "freeze", action_id: "a-77" }, at: "2026-01-02T10:06:00Z" },
  { id: 4, type: "recommendation", actor: "triage-agent", payload: { verdict: "fraud", evidence_ids: ["timeline:2", "e1"] }, at: "2026-01-02T10:07:00Z" },
];
const PAYMENTS = [
  { event_id: "e1", amount_minor: 150, currency: "USD", device_id: "dev-a", occurred_at: "2026-01-02T09:59:00Z", ingested_at: "2026-01-02T09:59:00Z" },
  { event_id: "e2", amount_minor: 250, currency: "USD", device_id: null, occurred_at: "2026-01-02T09:58:00Z", ingested_at: "2026-01-02T09:58:00Z" },
];

function advice(over: Record<string, unknown> = {}) {
  return {
    id: "r1",
    case_id: "c1",
    verdict: "fraud",
    confidence: 0.8,
    reasoning: "Small payments in a run.",
    evidence_ids: ["timeline:2", "e1", "e-nothing", "timeline:99", "acct-9"],
    model: "stub-triage-1",
    prompt_version: "triage-v1",
    created_by: "triage-agent",
    created_at: "2026-01-02T10:00:30Z",
    ...over,
  };
}

function backend(over: { recommendation?: Response; events?: Response; account?: Response } = {}): Handler {
  const handler: Handler = (url) => {
    switch (url.pathname) {
      case "/v1/cases":
        return json({ cases: [kase] });
      case "/v1/cases/c1":
        return json(kase);
      case "/v1/cases/c1/events":
        return over.events ?? json({ events: EVENTS });
      case "/v1/cases/c1/account":
        return over.account ?? json({ account_id: "acct-9", status: "active", payments: PAYMENTS, devices: [], linked_accounts: [] });
      case "/v1/cases/c1/recommendation":
        return over.recommendation ?? json({ recommendation: advice() });
      case "/v1/cases/c1/actions":
        return json({ actions: [] });
    }
    return json({ error: "not found" }, 404);
  };
  return handler;
}

const scroll = vi.fn();

beforeEach(() => {
  setToken("dev-token-analyst-1");
  window.location.hash = "#/cases/c1";
  Element.prototype.scrollIntoView = scroll;
});
afterEach(() => {
  scroll.mockReset();
  vi.useRealTimers();
  Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true });
});

async function timelineItem(label: string): Promise<HTMLElement> {
  return (await screen.findByText(label, { selector: "strong" })).closest("li")!;
}

describe("timeline rail", () => {
  it("shows who acted by node shape and by text, for human, agent and system", async () => {
    stub(backend());
    render(<App />);
    const system = await timelineItem("Case opened");
    const human = await timelineItem("Comment added");
    const agent = await timelineItem("AI recommendation (advice only)");
    expect(within(system).getByText("(system)")).toBeInTheDocument();
    expect(within(human).getByText("(human)")).toBeInTheDocument();
    expect(within(agent).getByText("(agent)")).toBeInTheDocument();
    const shape = (li: HTMLElement) => li.querySelector("[data-kind]")?.getAttribute("data-kind");
    expect([shape(system), shape(human), shape(agent)]).toEqual(["system", "human", "agent"]);
    // The node is decoration: the text carries the kind for assistive technology.
    expect(system.querySelector("[data-kind]")).toHaveAttribute("aria-hidden", "true");
  });

  it("is a list of events oldest first", async () => {
    stub(backend());
    render(<App />);
    await timelineItem("Case opened");
    const list = screen.getAllByRole("list")[0];
    expect(within(list).getAllByRole("listitem").map((li) => li.querySelector("strong")!.textContent)).toEqual([
      "Case opened",
      "Comment added",
      "Action requested",
      "AI recommendation (advice only)",
    ]);
  });

  it("shows a comment as prose and other payloads as labelled pairs with identifiers in mono", async () => {
    stub(backend());
    render(<App />);
    const comment = await timelineItem("Comment added");
    expect(within(comment).getByText("Looks like testing")).toBeInTheDocument();
    expect(comment.querySelector("dl")).toBeNull();
    const action = await timelineItem("Action requested");
    expect(pairsOf(action)).toEqual({ kind: "freeze", "action id": "a-77" });
    expect(within(action).getByText("a-77").tagName).toBe("CODE");
    expect(within(action).getByText("a-77")).toHaveClass("mono");
    expect(within(action).getByText("freeze").tagName).toBe("DD");
  });

  it("has no pairs for an event without payload", async () => {
    stub(backend());
    render(<App />);
    expect((await timelineItem("Case opened")).querySelector("dl")).toBeNull();
  });

  it("shows a skeleton while loading, then the timeline", async () => {
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const slow = backend();
    stub(async (url, init) => {
      if (url.pathname.endsWith("/events") || url.pathname.endsWith("/recommendation")) await gate;
      return slow(url, init);
    });
    render(<App />);
    expect(await screen.findByRole("status", { name: "Loading timeline…" })).toBeInTheDocument();
    expect(screen.getByRole("status", { name: "Loading recommendation…" })).toBeInTheDocument();
    expect(screen.queryByText(/^Loading timeline/)).toBeNull();
    await act(async () => release());
    expect(await screen.findByText("Case opened")).toBeInTheDocument();
    expect(screen.queryByRole("status", { name: "Loading timeline…" })).toBeNull();
  });

  it("shows a failed load as an alert with the server message", async () => {
    stub(backend({ events: json({ error: "log down" }, 500) }));
    render(<App />);
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load timeline: log down");
  });
});

describe("copy", () => {
  async function actionItem() {
    return within(await timelineItem("Action requested"));
  }

  it("copies the identifier and says so only after the write succeeded", async () => {
    let finish!: () => void;
    const writeText = vi.fn().mockReturnValue(new Promise<void>((r) => (finish = r)));
    stub(backend());
    render(<App />);
    const item = await actionItem();
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    fireEvent.click(item.getByRole("button", { name: "Copy a-77" }));
    expect(writeText).toHaveBeenCalledWith("a-77");
    // The write has not resolved: nothing is claimed yet.
    expect(item.queryByText("Copied")).toBeNull();
    expect(screen.getByRole("status", { name: "" })).toBeEmptyDOMElement();
    await act(async () => finish());
    expect(await item.findByText("Copied")).toBeInTheDocument();
    expect(screen.getByRole("status", { name: "" })).toHaveTextContent("Copied a-77");
  });

  it("says it failed, and selects the text, when the write is refused", async () => {
    let refuse!: (e: Error) => void;
    const writeText = vi.fn().mockReturnValue(new Promise<void>((_, rej) => (refuse = rej)));
    stub(backend());
    render(<App />);
    const item = await actionItem();
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    fireEvent.click(item.getByRole("button", { name: "Copy a-77" }));
    expect(item.queryByText("Copied")).toBeNull();
    await act(async () => refuse(new Error("denied")));
    expect(await item.findByText("Copy failed, text selected")).toBeInTheDocument();
    expect(item.queryByText("Copied")).toBeNull();
    expect(window.getSelection()?.toString()).toBe("a-77");
    expect(screen.getByRole("status", { name: "" })).toHaveTextContent("Could not copy a-77");
  });

  it("fails the same way when there is no clipboard API", async () => {
    stub(backend());
    render(<App />);
    const item = await actionItem();
    Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true });
    fireEvent.click(item.getByRole("button", { name: "Copy a-77" }));
    expect(await item.findByText("Copy failed, text selected")).toBeInTheDocument();
    expect(item.queryByText("Copied")).toBeNull();
  });

  it("forgets the note after a couple of seconds", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    stub(backend());
    render(<App />);
    const item = await actionItem();
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    vi.useFakeTimers({ shouldAdvanceTime: true });
    fireEvent.click(item.getByRole("button", { name: "Copy a-77" }));
    expect(await item.findByText("Copied")).toBeInTheDocument();
    await act(async () => void vi.advanceTimersByTime(2500));
    expect(item.queryByText("Copied")).toBeNull();
  });

  it("gives every copy button a name and keeps it keyboard operable", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    stub(backend());
    render(<App />);
    const item = await actionItem();
    // userEvent.setup replaces navigator.clipboard, so it comes first.
    const user = userEvent.setup();
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    const button = item.getByRole("button", { name: "Copy a-77" });
    act(() => button.focus());
    expect(button).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(writeText).toHaveBeenCalledWith("a-77");
  });
});

describe("recommendation", () => {
  it("is labelled advice only and always carries the guardrail wording", async () => {
    stub(backend());
    render(<App />);
    const section = (await screen.findByRole("heading", { name: "Recommendation" })).closest("section")!;
    expect(await within(section).findByText("Advice only")).toBeVisible();
    expect(within(section).getByText("Advice from an AI model, not a decision. The decision is yours; it cannot act on the account.")).toBeVisible();
    expect(within(section).getByText("Likely fraud")).toBeInTheDocument();
    expect(within(section).getByText("confidence 80%")).toBeInTheDocument();
  });

  it("keeps the guardrail wording on a needs-manual-triage recommendation, with no confidence", async () => {
    stub(backend({ recommendation: json({ recommendation: advice({ verdict: "needs_manual_triage", confidence: 0, evidence_ids: [] }) }) }));
    render(<App />);
    const section = (await screen.findByRole("heading", { name: "Recommendation" })).closest("section")!;
    expect(await within(section).findByText("Needs manual triage")).toBeInTheDocument();
    expect(within(section).getByText(/Advice from an AI model, not a decision/)).toBeVisible();
    expect(within(section).getByText("Advice only")).toBeVisible();
    expect(within(section).queryByText(/confidence/i)).toBeNull();
    expect(within(section).queryByRole("group", { name: "Evidence cited" })).toBeNull();
  });

  it("shows a verdict for a legitimate recommendation", async () => {
    stub(backend({ recommendation: json({ recommendation: advice({ verdict: "legitimate", confidence: 0.55 }) }) }));
    render(<App />);
    expect(await screen.findByText("Likely legitimate")).toBeInTheDocument();
    expect(screen.getByText("confidence 55%")).toBeInTheDocument();
  });

  it("shows an empty state", async () => {
    stub(backend({ recommendation: json({ recommendation: null }) }));
    render(<App />);
    expect(await screen.findByText("No AI recommendation yet.")).toBeInTheDocument();
  });

  it("shows a failed load as an alert", async () => {
    stub(backend({ recommendation: json({ error: "agent down" }, 500) }));
    render(<App />);
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load recommendation: agent down");
  });
});

describe("evidence chips", () => {
  async function chips() {
    const group = await screen.findByRole("group", { name: "Evidence cited" });
    return within(group);
  }

  it("makes an ID that names a payment or a timeline event a button, and leaves the rest as text", async () => {
    stub(backend());
    render(<App />);
    const c = await chips();
    expect(await c.findByRole("button", { name: "Show e1 in recent payments" })).toBeInTheDocument();
    expect(c.getByRole("button", { name: "Show timeline:2 in the timeline" })).toBeInTheDocument();
    // No match anywhere on the page: plain text, not a dead link or button.
    for (const id of ["e-nothing", "timeline:99", "acct-9"]) {
      expect(c.getByText(id).closest("button")).toBeNull();
      expect(c.getByText(id).closest("a")).toBeNull();
    }
    expect(c.getAllByRole("button")).toHaveLength(2);
  });

  it("does not link a payment ID until the payments are known", async () => {
    stub(backend({ account: json({ error: "account gone" }, 404) }));
    render(<App />);
    const c = await chips();
    expect(await c.findByRole("button", { name: "Show timeline:2 in the timeline" })).toBeInTheDocument();
    expect(await screen.findByText("Could not load account: account gone")).toBeInTheDocument();
    expect(c.queryByRole("button", { name: /e1/ })).toBeNull();
    expect(c.getByText("e1")).toBeInTheDocument();
  });

  it("jumps to a payment: scrolls it into view, focuses it and highlights it", async () => {
    stub(backend());
    render(<App />);
    const c = await chips();
    await userEvent.click(await c.findByRole("button", { name: "Show e1 in recent payments" }));
    const row = screen.getByText("$1.50").closest("tr")!;
    expect(row).toHaveFocus();
    expect(row).toHaveAttribute("data-hit", "true");
    expect(scroll).toHaveBeenCalledTimes(1);
    expect(scroll.mock.contexts[0]).toBe(row);
    expect(scroll).toHaveBeenCalledWith({ block: "center", behavior: "smooth" });
    // Only that row.
    expect(screen.getByText("$2.50").closest("tr")).not.toHaveAttribute("data-hit");
  });

  it("jumps to a timeline event and moves the highlight with the next chip", async () => {
    stub(backend());
    render(<App />);
    const c = await chips();
    await c.findByRole("button", { name: "Show e1 in recent payments" });
    await userEvent.click(c.getByRole("button", { name: "Show timeline:2 in the timeline" }));
    const comment = await timelineItem("Comment added");
    expect(comment).toHaveFocus();
    expect(comment).toHaveAttribute("data-hit", "true");
    expect(scroll.mock.contexts[0]).toBe(comment);
    await userEvent.click(c.getByRole("button", { name: "Show e1 in recent payments" }));
    expect(comment).not.toHaveAttribute("data-hit");
    expect(screen.getByText("$1.50").closest("tr")).toHaveAttribute("data-hit", "true");
  });

  it("scrolls without animation when reduced motion is asked for", async () => {
    vi.stubGlobal("matchMedia", (q: string) => ({ matches: q.includes("reduce"), media: q, addEventListener() {}, removeEventListener() {} }));
    stub(backend());
    render(<App />);
    const c = await chips();
    await userEvent.click(await c.findByRole("button", { name: "Show e1 in recent payments" }));
    expect(scroll).toHaveBeenCalledWith({ block: "center", behavior: "auto" });
    vi.unstubAllGlobals();
  });

  it("clears the highlight when focus leaves the target, but not when it moves inside it", async () => {
    stub(backend({ recommendation: json({ recommendation: advice({ evidence_ids: ["timeline:3", "timeline:2"] }) }) }));
    render(<App />);
    const c = await chips();
    await userEvent.click(await c.findByRole("button", { name: "Show timeline:3 in the timeline" }));
    const action = await timelineItem("Action requested");
    expect(action).toHaveAttribute("data-hit", "true");
    // Focus moves to a control inside the same item: still highlighted.
    act(() => within(action).getByRole("button", { name: "Copy a-77" }).focus());
    expect(action).toHaveAttribute("data-hit", "true");
    // Focus moves out of it: the highlight goes.
    act(() => c.getByRole("button", { name: "Show timeline:2 in the timeline" }).focus());
    expect(action).not.toHaveAttribute("data-hit");
  });

  it("moves the highlight to the new target when the old one still has focus (a browser that does not focus a clicked button)", async () => {
    stub(backend({ recommendation: json({ recommendation: advice({ evidence_ids: ["timeline:3", "timeline:2"] }) }) }));
    render(<App />);
    const c = await chips();
    await userEvent.click(await c.findByRole("button", { name: "Show timeline:3 in the timeline" }));
    const action = await timelineItem("Action requested");
    const comment = await timelineItem("Comment added");
    expect(action).toHaveFocus();
    // fireEvent.click leaves focus where it is, as Safari does for a mouse click on a button.
    fireEvent.click(c.getByRole("button", { name: "Show timeline:2 in the timeline" }));
    expect(comment).toHaveFocus();
    expect(comment).toHaveAttribute("data-hit", "true");
    expect(action).not.toHaveAttribute("data-hit");
  });

  it("clears a payment row's highlight when focus leaves it", async () => {
    stub(backend());
    render(<App />);
    const c = await chips();
    await userEvent.click(await c.findByRole("button", { name: "Show e1 in recent payments" }));
    const row = screen.getByText("$1.50").closest("tr")!;
    expect(row).toHaveAttribute("data-hit", "true");
    act(() => c.getByRole("button", { name: "Show timeline:2 in the timeline" }).focus());
    expect(row).not.toHaveAttribute("data-hit");
  });
});

describe("shapes", () => {
  const css = readFileSync("src/styles.css", "utf8");
  const shape = (kind: string) => css.match(new RegExp(`\\.tl-node\\[data-kind="${kind}"\\]\\s*\\{([^}]*)\\}`))?.[1].trim();

  it("draws human, agent and system nodes with three different shapes", () => {
    const shapes = ["human", "agent", "system"].map(shape);
    for (const s of shapes) expect(s).toBeTruthy();
    expect(new Set(shapes).size).toBe(3);
    expect(shape("human")).toMatch(/border-radius:\s*var\(--radius-dot\)/);
    expect(shape("agent")).toMatch(/rotate:\s*45deg/);
    expect(shape("system")).toMatch(/border-radius:\s*0/);
  });
});
