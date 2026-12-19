import { vi } from "vitest";

export type Handler = (url: URL, init?: RequestInit) => Response | Promise<Response>;

export const kase = {
  id: "c1",
  tenant_id: "t",
  account_id: "acct-9",
  rule: "card_testing",
  score: 80,
  status: "open",
  resolution: null as string | null,
  assignee: null as string | null,
  created_at: "2026-01-02T10:00:00Z",
  updated_at: "2026-01-02T10:00:00Z",
};

export const USERS = {
  analyst: { id: "analyst-1", display_name: "Test Analyst One", role: "analyst", kind: "human" },
  lead: { id: "lead-1", display_name: "Test Lead One", role: "lead", kind: "human" },
};

export function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status });
}

// Live binding: tests read the current stub's calls through it.
export let fetchMock: ReturnType<typeof vi.fn>;

// The signed-in user GET /v1/me reports; tests change it per test.
export const session = { me: USERS.analyst as unknown };

export function stub(handler: Handler) {
  fetchMock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://localhost");
    if (url.pathname === "/v1/me") return Promise.resolve(json(session.me));
    return Promise.resolve(handler(url, init));
  });
  vi.stubGlobal("fetch", fetchMock);
}

export function requested(): URL[] {
  return fetchMock.mock.calls
    .map((c) => new URL(String(c[0]), "http://localhost"))
    .filter((u) => u.pathname !== "/v1/me");
}

// Calls that are not reads, as "METHOD /path" plus the parsed JSON body.
export function writes(): { call: string; body: unknown }[] {
  return fetchMock.mock.calls
    .filter((c) => (c[1] as RequestInit | undefined)?.method)
    .map((c) => {
      const init = c[1] as RequestInit;
      return {
        call: `${init.method} ${new URL(String(c[0]), "http://localhost").pathname}`,
        body: init.body ? JSON.parse(String(init.body)) : undefined,
      };
    });
}

// The labelled pairs of a timeline item (or any dl) as name -> value text.
export function pairsOf(el: HTMLElement): Record<string, string> {
  const out: Record<string, string> = {};
  for (const dt of el.querySelectorAll("dt")) out[dt.textContent ?? ""] = dt.nextElementSibling?.textContent ?? "";
  return out;
}
