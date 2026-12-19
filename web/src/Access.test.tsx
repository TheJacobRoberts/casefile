import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import axe from "axe-core";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "./App";
import { setToken } from "./auth";
import { json, kase, session, stub, USERS, type Handler } from "./test-helpers";

beforeEach(() => {
  setToken("dev-token-analyst-1");
  session.me = USERS.analyst;
  window.location.hash = "";
});
afterEach(() => vi.unstubAllGlobals());
// axe probes canvas for icon fonts; jsdom has none and logs "not implemented" for each probe.
beforeEach(() => {
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(null);
});
afterEach(() => vi.restoreAllMocks());

const advice = {
  id: "r1", case_id: "c1", verdict: "fraud", confidence: 0.9, reasoning: "Three payments in a minute.",
  evidence_ids: ["timeline:1", "e1", "acct-9"], model: "m", prompt_version: "v1", created_by: "triage-agent", created_at: "2026-01-02T10:05:00Z",
};
const requestedAction = {
  id: "a1", case_id: "c1", account_id: "acct-9", kind: "freeze", state: "requested", requested_by: "analyst-1",
  decided_by: null, decision_reason: null, requested_at: "2026-01-02T10:06:00Z", decided_at: null, executed_at: null,
};

// Every endpoint the queue, a case and approvals read, with something in each.
function backend({ cases = [kase] as unknown[], recommendation = advice as unknown, actions = [requestedAction] as unknown[] } = {}): Handler {
  return (url) => {
    switch (url.pathname) {
      case "/v1/cases":
        return json({ cases });
      case "/v1/actions":
        return json({ actions });
      case "/v1/cases/c1":
        return json(kase);
      case "/v1/cases/c1/events":
        return json({ events: [{ id: 1, type: "created", actor: "scorer", payload: { rule: "card_testing", account_id: "acct-9" }, at: "2026-01-02T10:00:00Z" }] });
      case "/v1/cases/c1/account":
        return json({
          account_id: "acct-9", status: "active", devices: [],
          payments: [{ event_id: "e1", amount_minor: 100, currency: "EUR", device_id: "dev-1", occurred_at: "2026-01-02T09:59:00Z", ingested_at: "2026-01-02T09:59:00Z" }],
          linked_accounts: [{ account_id: "acct-10", shared_devices: ["dev-1"] }],
        });
      case "/v1/cases/c1/actions":
        return json({ actions });
      case "/v1/cases/c1/recommendation":
        return json({ recommendation });
    }
    return json({ error: "not found" }, 404);
  };
}

describe("page structure", () => {
  it("has one banner, a named navigation, a named session region, one main and one h1", async () => {
    stub(backend());
    render(<App />);
    await screen.findByRole("link", { name: "card testing" });
    expect(screen.getAllByRole("banner")).toHaveLength(1);
    expect(screen.getAllByRole("navigation")).toEqual([screen.getByRole("navigation", { name: "Main" })]);
    expect(screen.getByRole("region", { name: "Session" })).toBeInTheDocument();
    expect(screen.getAllByRole("main")).toHaveLength(1);
    expect(screen.getAllByRole("heading", { level: 1 }).map((h) => h.textContent)).toEqual(["Casefile"]);
  });

  it("has one main and one h1 on sign-in too", () => {
    setToken(null);
    render(<App />);
    expect(screen.getAllByRole("main")).toHaveLength(1);
    expect(screen.getAllByRole("heading", { level: 1 }).map((h) => h.textContent)).toEqual(["Casefile"]);
  });

  it("titles the tab for sign-in, the queue, a case and approvals", async () => {
    setToken(null);
    stub(backend());
    session.me = USERS.lead;
    const { unmount } = render(<App />);
    expect(document.title).toBe("Sign in - Casefile");
    unmount();

    setToken("dev-token-lead-1");
    render(<App />);
    await waitFor(() => expect(document.title).toBe("Case queue - Casefile"));
    window.location.hash = "#/cases/c1";
    await waitFor(() => expect(document.title).toBe("Case c1 - Casefile"));
    window.location.hash = "#/approvals";
    await waitFor(() => expect(document.title).toBe("Approvals - Casefile"));
  });
});

describe("skip link", () => {
  it("is the first tab stop and moves focus to the page without changing the address", async () => {
    stub(backend());
    render(<App />);
    await screen.findByRole("link", { name: "card testing" });
    await userEvent.tab();
    const skip = screen.getByRole("link", { name: "Skip to content" });
    expect(skip).toHaveFocus();
    const hash = window.location.hash;
    await userEvent.keyboard("{Enter}");
    expect(screen.getByRole("main")).toHaveFocus();
    expect(window.location.hash).toBe(hash);
    // The next tab stop is the first control of the page, not the rail again.
    await userEvent.tab();
    expect(within(screen.getByRole("main")).getAllByRole("button")[0]).toHaveFocus();
  });
});

describe("queue scroll region", () => {
  it("is reachable by keyboard when there are no rows to bring focus into it, and absent when there are", async () => {
    stub(backend({ cases: [] }));
    const { unmount } = render(<App />);
    const region = await screen.findByRole("region", { name: "Case list" });
    expect(region).toHaveAttribute("tabindex", "0");
    unmount();

    stub(backend());
    render(<App />);
    await screen.findByRole("link", { name: "card testing" });
    expect(screen.queryByRole("region", { name: "Case list" })).toBeNull();
  });
});

// axe in jsdom: structure, names, roles, labels, ids, ARIA. jsdom has no layout or
// painting, so colour contrast (the tokens are held to AA by contrast.test.ts and the
// real-browser scan in scripts/a11y.mjs), target size and reflow are not judged here.
async function violations(root: HTMLElement) {
  const result = await axe.run(root, {
    rules: { "color-contrast": { enabled: false }, "target-size": { enabled: false }, region: { enabled: false } },
  });
  return result.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`);
}

describe("axe (structure, in jsdom)", () => {
  it("finds nothing on sign-in", async () => {
    setToken(null);
    const { container } = render(<App />);
    expect(await violations(container)).toEqual([]);
  });

  // Seven pages in turn, each rendered and scanned: slow on a loaded machine, so it gets its own limit.
  it("finds nothing on the queue, empty and failed queues, the case page and approvals", { timeout: 30_000 }, async () => {
    session.me = USERS.lead;
    const pages: [string, Handler, () => Promise<unknown>][] = [
      ["#/", backend(), () => screen.findByRole("link", { name: "card testing" })],
      ["#/", backend({ cases: [] }), () => screen.findByText("No cases match these filters.")],
      ["#/", () => json({ error: "boom" }, 500), () => screen.findByText(/Could not load cases/)],
      ["#/cases/c1", backend(), () => screen.findByRole("button", { name: "Show e1 in recent payments" })],
      ["#/cases/c1", backend({ recommendation: null }), () => screen.findByText("No AI recommendation yet.")],
      ["#/approvals", backend(), () => screen.findByRole("button", { name: "Approve" })],
      ["#/approvals", backend({ actions: [] }), () => screen.findByText("No pending approvals.")],
    ];
    for (const [hash, handler, ready] of pages) {
      stub(handler);
      window.location.hash = hash;
      const { container, unmount } = render(<App />);
      await ready();
      // The remaining sections of the case page settle before it is judged.
      await waitFor(() => expect(container.querySelector('[role="status"][aria-label^="Loading"]')).toBeNull());
      expect(await violations(container), `${hash} (page ${pages.findIndex((p) => p[2] === ready)})`).toEqual([]);
      unmount();
    }
  });

  it("finds nothing with a dialog or the identity menu open", async () => {
    session.me = USERS.lead;
    stub(backend({ actions: [] }));
    window.location.hash = "#/cases/c1";
    const { container } = render(<App />);
    await userEvent.click(await screen.findByRole("button", { name: "Close case" }));
    expect(await violations(container)).toEqual([]);
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await userEvent.click(await screen.findByRole("button", { name: "Request freeze" }));
    expect(await violations(container)).toEqual([]);
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await userEvent.click(screen.getByRole("button", { name: /Test Lead One/ }));
    expect(screen.getByRole("group", { name: "Account" })).toBeInTheDocument();
    expect(await violations(container)).toEqual([]);
  });

  it("does find a violation, so the check above is not vacuous", async () => {
    const { container } = render(<button type="button" />);
    expect((await violations(container)).join()).toContain("button-name");
  });
});
