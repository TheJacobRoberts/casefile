import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "./App";
import { setToken } from "./auth";
import { json, kase, requested, session, stub, USERS, type Handler } from "./test-helpers";

const cases = [
  { ...kase, id: "c1", account_id: "acct-1", rule: "card_testing", score: 90 },
  { ...kase, id: "c2", account_id: "acct-2", rule: "device_sharing", score: 75 },
  { ...kase, id: "c3", account_id: "acct-3", rule: "velocity_burst", score: 60 },
];

// A queue of three cases and a readable page for each; PUT assignee changes a case.
function backend(): Handler {
  const state = structuredClone(cases);
  return async (url, init) => {
    const p = url.pathname;
    if (init?.method === "PUT") {
      const c = state.find((x) => p.startsWith(`/v1/cases/${x.id}/`))!;
      c.assignee = JSON.parse(String(init.body)).assignee;
      return json(c);
    }
    if (p === "/v1/cases") return json({ cases: state.filter((c) => !url.searchParams.get("rule") || c.rule === url.searchParams.get("rule")) });
    const m = /^\/v1\/cases\/(c\d)(\/\w+)?$/.exec(p);
    if (!m) return json({ error: "not found" }, 404);
    const c = state.find((x) => x.id === m[1])!;
    switch (m[2]) {
      case undefined:
        return json(c);
      case "/events":
        return json({ events: [] });
      case "/actions":
        return json({ actions: [] });
      case "/recommendation":
        return json({ recommendation: null });
      case "/account":
        return json({ account_id: c.account_id, status: "active", payments: [], devices: [], linked_accounts: [] });
    }
    return json({ error: "not found" }, 404);
  };
}

function setWide(wide: boolean) {
  vi.stubGlobal(
    "matchMedia",
    vi.fn((query: string) => ({ matches: wide, media: query, addEventListener() {}, removeEventListener() {} })),
  );
}

async function queueLoaded() {
  await screen.findByRole("link", { name: "card testing" });
}
const link = (name: string) => screen.getByRole("link", { name });

beforeEach(() => {
  setToken("dev-token-analyst-1");
  session.me = USERS.analyst;
  window.location.hash = "";
  setWide(false);
});
afterEach(() => vi.unstubAllGlobals());

describe("keyboard triage", () => {
  it("j and k move through the rows, moving focus, and stop at the ends", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();

    await userEvent.keyboard("k"); // nothing selected yet: lands on the first row
    expect(link("card testing")).toHaveFocus();
    await userEvent.keyboard("k"); // already at the top
    expect(link("card testing")).toHaveFocus();
    await userEvent.keyboard("j");
    expect(link("device sharing")).toHaveFocus();
    await userEvent.keyboard("j");
    expect(link("velocity burst")).toHaveFocus();
    await userEvent.keyboard("j"); // already at the bottom
    expect(link("velocity burst")).toHaveFocus();
    await userEvent.keyboard("k");
    expect(link("device sharing")).toHaveFocus();
  });

  it("j starts on the first row when nothing is selected", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.keyboard("j");
    expect(link("card testing")).toHaveFocus();
  });

  it("Enter opens the row j moved to", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.keyboard("jj{Enter}");
    expect(await screen.findByRole("heading", { name: "Case" })).toBeInTheDocument();
    expect(window.location.hash).toBe("#/cases/c2");
    await waitFor(() => expect(requested().some((u) => u.pathname === "/v1/cases/c2")).toBe(true));
  });

  it("Enter opens the selected row even when focus has gone back to the page", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.keyboard("j");
    (document.activeElement as HTMLElement).blur();
    expect(document.body).toHaveFocus();
    await userEvent.keyboard("{Enter}");
    expect(await screen.findByRole("heading", { name: "Case" })).toBeInTheDocument();
    expect(window.location.hash).toBe("#/cases/c1");
  });

  it("Enter on a filter button presses it and does not open the selected row", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.keyboard("j");
    screen.getByRole("button", { name: "Closed" }).focus();
    await userEvent.keyboard("{Enter}");
    expect(screen.getByRole("button", { name: "Closed" })).toHaveAttribute("aria-pressed", "true");
    expect(window.location.hash).toBe("");
  });

  it("Enter does nothing with no row selected", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.keyboard("{Enter}");
    expect(window.location.hash).toBe("");
  });

  it("/ moves focus to the filters, without typing a slash", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.keyboard("j");
    expect(link("card testing")).toHaveFocus();
    await userEvent.keyboard("/");
    expect(screen.getByRole("button", { name: "Open" })).toHaveFocus();
    // The default action (typing the slash, or a browser's quick find) is cancelled.
    (document.activeElement as HTMLElement).blur();
    expect(fireEvent.keyDown(document.body, { key: "/" })).toBe(false);
    // From there the controls work as usual: Tab to the next, Enter presses it.
    await userEvent.keyboard("{Tab}{Enter}");
    expect(screen.getByRole("button", { name: "In review" })).toHaveAttribute("aria-pressed", "true");
  });

  it("ignores j, k, Enter and / with a modifier key held", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.keyboard("{Control>}j{/Control}{Meta>}k{/Meta}{Alt>}/{/Alt}");
    expect(document.body).toHaveFocus();
    await userEvent.keyboard("j");
    await userEvent.keyboard("{Control>}j{/Control}");
    expect(link("card testing")).toHaveFocus();
    (document.activeElement as HTMLElement).blur();
    await userEvent.keyboard("{Control>}{Enter}{/Control}");
    expect(window.location.hash).toBe("");
  });

  it("ignores the shortcuts while typing in a field", async () => {
    setWide(true);
    window.location.hash = "#/cases/c1";
    stub(backend());
    render(<App />);
    await queueLoaded();
    const comment = await screen.findByLabelText(/Comment/);
    await userEvent.click(comment);
    await userEvent.keyboard("jk/ j{Enter}");
    expect(comment).toHaveFocus();
    expect(comment).toHaveValue("jk/ j\n");
    expect(window.location.hash).toBe("#/cases/c1");
  });

  it("ignores the shortcuts behind an open dialog", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    const dialog = document.createElement("dialog");
    dialog.setAttribute("open", "");
    document.body.append(dialog);
    await userEvent.keyboard("j");
    expect(document.body).toHaveFocus();
    dialog.remove();
  });

  it("/ focuses the pressed status, whichever it is", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.click(screen.getByRole("button", { name: "Closed" }));
    await waitFor(() => expect(requested().at(-1)!.searchParams.get("status")).toBe("closed"));
    (document.activeElement as HTMLElement).blur();
    await userEvent.keyboard("/");
    expect(screen.getByRole("button", { name: "Closed" })).toHaveFocus();
  });

  it("marks the cursor row, and only that row", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    const rowOf = (name: string) => link(name).closest("tr")!;
    expect(rowOf("card testing")).toHaveAttribute("data-cursor", "false");
    await userEvent.keyboard("jj");
    expect(rowOf("device sharing")).toHaveAttribute("data-cursor", "true");
    expect(rowOf("card testing")).toHaveAttribute("data-cursor", "false");
    expect(rowOf("velocity burst")).toHaveAttribute("data-cursor", "false");
  });

  it("Enter does not open a row the filters have since removed", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.keyboard("j"); // cursor on card testing
    await userEvent.click(screen.getByRole("button", { name: "device sharing" }));
    await waitFor(() => expect(screen.queryByRole("link", { name: "card testing" })).toBeNull());
    await screen.findByRole("link", { name: "device sharing" });
    (document.activeElement as HTMLElement).blur();
    await userEvent.keyboard("{Enter}");
    expect(window.location.hash).toBe("");
  });

  it("ignores j while an input method is composing", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    expect(fireEvent.keyDown(document.body, { key: "j", isComposing: true })).toBe(true);
    expect(document.body).toHaveFocus();
    expect(link("card testing").closest("tr")).toHaveAttribute("data-cursor", "false");
  });

  it("ignores j inside an editable region", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    const editable = document.createElement("div");
    // jsdom does not implement isContentEditable.
    Object.defineProperty(editable, "isContentEditable", { value: true });
    document.body.append(editable);
    expect(fireEvent.keyDown(editable, { key: "j" })).toBe(true);
    expect(link("card testing").closest("tr")).toHaveAttribute("data-cursor", "false");
    editable.remove();
  });

  it("follows Tab: a row focused with the keyboard becomes the one j continues from", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    link("device sharing").focus();
    await userEvent.keyboard("j");
    expect(link("velocity burst")).toHaveFocus();
  });

  it("keeps the selected row when the filter changes the list", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.keyboard("j");
    await userEvent.click(screen.getByRole("button", { name: "device sharing" }));
    await screen.findByRole("link", { name: "device sharing" });
    await waitFor(() => expect(screen.queryByRole("link", { name: "card testing" })).toBeNull());
    await userEvent.keyboard("j"); // c1 is gone: starts at the first row of the new list
    expect(link("device sharing")).toHaveFocus();
  });
});

describe("two pages (narrow)", () => {
  it("shows the case instead of the queue, focuses its heading, and returns to the row with filters kept", async () => {
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.click(screen.getByRole("button", { name: "All" }));
    await userEvent.click(link("device sharing"));

    const heading = await screen.findByRole("heading", { name: "Case" });
    expect(heading).toHaveFocus();
    expect(screen.queryByRole("heading", { name: "Case queue" })).toBeNull();

    await userEvent.click(screen.getByRole("link", { name: "Back to queue" }));
    expect(await screen.findByRole("heading", { name: "Case queue" })).toBeInTheDocument();
    // The status filter survived, and the case just left has focus again.
    expect(screen.getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "true");
    await waitFor(() => expect(link("device sharing")).toHaveFocus());
    expect(requested().at(-1)!.searchParams.get("status")).toBe("");
  });

  it("treats a different case in the address as a new page: the heading takes focus again", async () => {
    window.location.hash = "#/cases/c1";
    stub(backend());
    render(<App />);
    expect(await screen.findByRole("button", { name: "Copy acct-1" })).toBeInTheDocument();
    const heading = screen.getByRole("heading", { name: "Case" });
    await waitFor(() => expect(heading).toHaveFocus());
    heading.blur();

    window.location.hash = "#/cases/c2";
    expect(await screen.findByRole("button", { name: "Copy acct-2" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Case" })).toHaveFocus();
  });
});

describe("master-detail (wide)", () => {
  it("keeps the queue beside the open case and marks the open row", async () => {
    setWide(true);
    stub(backend());
    render(<App />);
    await queueLoaded();
    expect(screen.getByText(/Select a case to read it here/)).toBeInTheDocument();

    await userEvent.click(link("device sharing"));
    expect(await screen.findByRole("heading", { name: "Case" })).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: "Copy acct-2" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Case queue" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Back to queue" })).toBeNull();
    expect(screen.queryByText(/Select a case to read it here/)).toBeNull();
    expect(link("device sharing").closest("tr")).toHaveAttribute("aria-current", "true");
    expect(link("card testing").closest("tr")).not.toHaveAttribute("aria-current");
    // Opening a case beside the queue does not pull focus off the row.
    expect(link("device sharing")).toHaveFocus();

    // j then Enter swaps the case without losing the queue.
    await userEvent.keyboard("j{Enter}");
    await waitFor(() => expect(link("velocity burst").closest("tr")).toHaveAttribute("aria-current", "true"));
    expect(await screen.findByRole("button", { name: "Copy acct-3" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Copy acct-2" })).toBeNull();
  });

  it("refreshes the queue after a change made on the case beside it", async () => {
    setWide(true);
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.click(link("card testing"));
    const row = link("card testing").closest("tr")!;
    expect(within(row).getByText("unassigned")).toBeInTheDocument();

    await userEvent.click(await screen.findByRole("button", { name: "Assign to me" }));
    expect(await within(row).findByText("analyst-1")).toBeInTheDocument();
    expect(within(row).queryByText("unassigned")).toBeNull();
  });

  it("keeps focus where it is when the queue reloads, after a change and after a filter", async () => {
    setWide(true);
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.click(link("card testing")); // the row is now the cursor
    const row = link("card testing").closest("tr")!;
    await userEvent.click(await screen.findByRole("button", { name: "Assign to me" }));
    expect(await within(row).findByText("analyst-1")).toBeInTheDocument(); // the queue reloaded
    expect(link("card testing")).not.toHaveFocus();

    const chip = screen.getByRole("button", { name: "device sharing" });
    await userEvent.click(chip);
    await waitFor(() => expect(screen.queryByRole("link", { name: "card testing" })).toBeNull());
    await screen.findByRole("link", { name: "device sharing" });
    await userEvent.click(screen.getByRole("button", { name: "device sharing" })); // clear it again
    await screen.findByRole("link", { name: "card testing" });
    expect(link("card testing")).not.toHaveFocus();
    expect(screen.getByRole("button", { name: "device sharing" })).toHaveFocus();
  });

  it("starts the next case with empty forms, so a comment cannot go to the wrong case", async () => {
    setWide(true);
    stub(backend());
    render(<App />);
    await queueLoaded();
    await userEvent.click(link("card testing"));
    await userEvent.type(await screen.findByLabelText(/Comment/), "half written note");
    link("card testing").focus();
    await userEvent.keyboard("j{Enter}");
    expect(await screen.findByRole("button", { name: "Copy acct-2" })).toBeInTheDocument();
    expect(await screen.findByLabelText(/Comment/)).toHaveValue("");
  });

  it("opens a case straight from the address with the queue beside it", async () => {
    setWide(true);
    window.location.hash = "#/cases/c3";
    stub(backend());
    render(<App />);
    expect(await screen.findByRole("button", { name: "Copy acct-3" })).toBeInTheDocument();
    expect(await screen.findByRole("link", { name: "velocity burst" })).toBeInTheDocument();
  });
});
