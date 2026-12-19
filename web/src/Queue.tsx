import { ChevronRight } from "lucide-react";
import { useEffect, useRef, type Dispatch, type SetStateAction } from "react";
import { DEV_USERS } from "./auth";
import { initials, ruleLabel, statusLabel } from "./format";
import type { Case } from "./types";
import { Badge, STATUS_TONE } from "./ui/Badge";
import { Chip } from "./ui/Chip";
import { Icon } from "./ui/Icon";
import { RelativeTime } from "./ui/RelativeTime";
import { ScoreMeter } from "./ui/ScoreMeter";
import { Segmented } from "./ui/Segmented";
import { useApi } from "./useApi";

// Hardcoded: the statuses GET /v1/cases accepts (validStatuses in
// internal/casework/handler.go, the Go source of truth). "" means all.
const STATUSES = [
  { value: "open", label: "Open" },
  { value: "in_review", label: "In review" },
  { value: "closed", label: "Closed" },
  { value: "", label: "All" },
];
// Hardcoded: there is no endpoint listing rules. Keep in step with the rule
// names in internal/platform/rules/rules.go (the Go source of truth).
const RULES = ["card_testing", "device_sharing", "velocity_burst"];

// Placeholder rows shown while loading; the empty and error states keep the
// same height so nothing moves when the answer arrives.
const SKELETON_ROWS = 8;

// What the analyst has chosen in the queue. It lives above Queue so it
// survives the queue unmounting on the two-page layout. The cursor is the case
// the keyboard is on.
export interface QueueView {
  status: string;
  rule: string;
  assignee: string;
  cursor: string | null;
}
export const INITIAL_VIEW: QueueView = { status: "open", rule: "", assignee: "", cursor: null };

// True when a key press belongs to the control being typed into or operated.
function typingIn(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  return target.isContentEditable || ["INPUT", "SELECT", "TEXTAREA"].includes(target.tagName);
}
function operable(target: EventTarget | null): boolean {
  return target instanceof HTMLElement && !!target.closest("a[href], button, summary, [role='button']");
}

export function Queue({
  view,
  setView,
  openId,
  onOpen,
  reload,
}: {
  view: QueueView;
  setView: Dispatch<SetStateAction<QueueView>>;
  // The case open beside the queue (wide layout), if any.
  openId: string | null;
  onOpen: (id: string) => void;
  // Bumped when a case changed elsewhere on the page, so the rows follow.
  reload: number;
}) {
  const { status, rule, assignee, cursor } = view;
  const params = new URLSearchParams();
  params.set("status", status); // empty means every status
  if (rule) params.set("rule", rule);
  if (assignee) params.set("assignee", assignee);
  const result = useApi<{ cases: Case[] }>(`/v1/cases?${params}`, reload);
  const cases = result.state === "ok" ? result.data.cases : [];

  const filters = useRef<HTMLDivElement>(null);
  const links = useRef(new Map<string, HTMLAnchorElement>());

  const setCursor = (id: string) => setView((v) => ({ ...v, cursor: id }));
  const open = (id: string) => {
    setCursor(id);
    onOpen(id);
  };

  // Coming back to the queue (it was unmounted behind a case page), put focus
  // on the row that was open, once the rows are there.
  const restored = useRef(false);
  useEffect(() => {
    if (restored.current || result.state !== "ok") return;
    restored.current = true;
    if (cursor) links.current.get(cursor)?.focus();
  }, [result.state, cursor]);

  // j and k move the cursor (and focus) through the rows, Enter opens it and /
  // jumps to the filters. Nothing fires while typing, with a modifier held, or
  // behind a dialog.
  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      if (e.ctrlKey || e.metaKey || e.altKey || e.isComposing) return;
      if (typingIn(e.target) || document.querySelector("dialog[open]")) return;
      if (e.key === "j" || e.key === "k") {
        if (cases.length === 0) return;
        const at = cases.findIndex((c) => c.id === cursor);
        const next = at < 0 ? 0 : Math.min(Math.max(at + (e.key === "j" ? 1 : -1), 0), cases.length - 1);
        e.preventDefault();
        setCursor(cases[next].id);
        links.current.get(cases[next].id)?.focus();
      } else if (e.key === "Enter") {
        // On a link or button, Enter already does its own thing.
        if (!cursor || operable(e.target) || !cases.some((c) => c.id === cursor)) return;
        e.preventDefault();
        open(cursor);
      } else if (e.key === "/") {
        e.preventDefault();
        filters.current?.querySelector<HTMLElement>("[aria-pressed='true']")?.focus();
      }
    }
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });

  const toggle = (key: "rule" | "assignee", value: string) =>
    setView((v) => ({ ...v, [key]: v[key] === value ? "" : value }));

  return (
    <section className="queue">
      <h2>Case queue</h2>
      <div className="filters" ref={filters}>
        <div className="filter-row">
          <span className="filter-label" aria-hidden="true">
            Status
          </span>
          <Segmented label="Status" options={STATUSES} value={status} onChange={(s) => setView((v) => ({ ...v, status: s }))} />
        </div>
        <div className="filter-row">
          <span className="filter-label" aria-hidden="true">
            Rule
          </span>
          <div role="group" aria-label="Rule" className="chips">
            {RULES.map((r) => (
              <Chip key={r} pressed={rule === r} onClick={() => toggle("rule", r)}>
                {ruleLabel(r)}
              </Chip>
            ))}
          </div>
        </div>
        <div className="filter-row">
          <span className="filter-label" aria-hidden="true">
            Assignee
          </span>
          <div role="group" aria-label="Assignee" className="chips">
            <Chip pressed={assignee === "unassigned"} onClick={() => toggle("assignee", "unassigned")}>
              Unassigned
            </Chip>
            {/* Hardcoded dev users: there is no users endpoint. Source of truth is
                internal/platform/devusers. */}
            {DEV_USERS.map((u) => (
              <Chip key={u.id} pressed={assignee === u.id} onClick={() => toggle("assignee", u.id)}>
                {u.id}
              </Chip>
            ))}
          </div>
        </div>
      </div>
      <p className="hint">
        Sorted by score (highest first), then age. Keys: <kbd>j</kbd> <kbd>k</kbd> move, <kbd>Enter</kbd> opens, <kbd>/</kbd> filters.
      </p>

      {/* A narrow screen scrolls the table inside its box, never the page (WCAG 1.4.10). With
          rows, their links are focusable and bring the box with them; without (loading, empty,
          failed) the box itself must be reachable by keyboard to be scrolled. */}
      <div
        className="table-scroll"
        {...(cases.length === 0 && { role: "region", "aria-label": "Case list", tabIndex: 0 })}
      >
        <table className="queue-table" aria-busy={result.state === "loading"}>
          <colgroup>
            <col className="col-rule" />
            <col className="col-score" />
            <col className="col-status" />
            <col className="col-assignee" />
            <col className="col-account" />
            <col className="col-age" />
          </colgroup>
          <thead>
            <tr>
              <th scope="col">Rule</th>
              <th scope="col">Score</th>
              <th scope="col">Status</th>
              <th scope="col">Assignee</th>
              <th scope="col" className="col-account">
                Account
              </th>
              <th scope="col">Created</th>
            </tr>
          </thead>
          <tbody>
            {result.state === "loading" &&
              Array.from({ length: SKELETON_ROWS }, (_, i) => (
                <tr key={i} className="row-skeleton" aria-hidden="true">
                  {[0, 1, 2, 3, 4, 5].map((c) => (
                    <td key={c} className={c === 4 ? "col-account" : undefined}>
                      <span className="skeleton" />
                    </td>
                  ))}
                </tr>
              ))}
            {result.state === "error" && (
              <tr className="row-state">
                <td colSpan={6}>
                  <p role="alert">Could not load cases: {result.message}</p>
                </td>
              </tr>
            )}
            {result.state === "ok" && cases.length === 0 && (
              <tr className="row-state">
                <td colSpan={6}>
                  <EmptyState status={status} rule={rule} assignee={assignee} />
                </td>
              </tr>
            )}
            {cases.map((c) => (
              <tr
                key={c.id}
                data-cursor={c.id === cursor}
                aria-current={c.id === openId ? "true" : undefined}
                className={c.id === openId ? "row-open" : undefined}
              >
                <td>
                  <a
                    href={`#/cases/${c.id}`}
                    ref={(el) => {
                      if (el) links.current.set(c.id, el);
                      else links.current.delete(c.id);
                    }}
                    onFocus={() => setCursor(c.id)}
                    onClick={(e) => {
                      e.preventDefault();
                      open(c.id);
                    }}
                  >
                    {c.id === openId && <Icon icon={ChevronRight} />}
                    {ruleLabel(c.rule)}
                  </a>
                </td>
                <td>
                  <ScoreMeter score={c.score} />
                </td>
                <td>
                  <Badge tone={STATUS_TONE[c.status] ?? "closed"}>{statusLabel(c.status, c.resolution)}</Badge>
                </td>
                <td>
                  {c.assignee ? (
                    <span className="initials mono" title={c.assignee}>
                      <span aria-hidden="true">{initials(c.assignee)}</span>
                      <span className="sr-only">{c.assignee}</span>
                    </span>
                  ) : (
                    <span className="initials initials-none">
                      <span aria-hidden="true">&ndash;</span>
                      <span className="sr-only">unassigned</span>
                    </span>
                  )}
                </td>
                <td className="col-account mono" title={c.account_id}>
                  {c.account_id}
                </td>
                <td className="muted">
                  <RelativeTime iso={c.created_at} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {result.state === "loading" && <p role="status" className="sr-only">Loading cases…</p>}
    </section>
  );
}

// Says which filters left nothing, so an empty list reads as "filtered", not
// "all clear".
function EmptyState({ status, rule, assignee }: { status: string; rule: string; assignee: string }) {
  const parts = [
    status ? `status ${STATUSES.find((s) => s.value === status)?.label.toLowerCase() ?? status}` : "",
    rule ? `rule ${ruleLabel(rule)}` : "",
    assignee ? `assignee ${assignee}` : "",
  ].filter(Boolean);
  return (
    <>
      <p className="empty-title">{parts.length ? "No cases match these filters." : "The queue is clear."}</p>
      <p className="muted">{parts.length ? `Filtered by ${parts.join(", ")}.` : "No filters are set."}</p>
    </>
  );
}
