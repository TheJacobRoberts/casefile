import { useState } from "react";
import { DEV_USERS } from "./auth";
import { formatTime, ruleLabel } from "./format";
import type { Case } from "./types";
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

export function Queue({ onOpen }: { onOpen: (id: string) => void }) {
  const [status, setStatus] = useState("open");
  const [rule, setRule] = useState("");
  const [assignee, setAssignee] = useState("");

  const params = new URLSearchParams();
  params.set("status", status); // empty means every status
  if (rule) params.set("rule", rule);
  if (assignee) params.set("assignee", assignee);
  const result = useApi<{ cases: Case[] }>(`/v1/cases?${params}`);

  return (
    <section>
      <h2>Case queue</h2>
      <form className="filters" onSubmit={(e) => e.preventDefault()}>
        <label>
          Status{" "}
          <select value={status} onChange={(e) => setStatus(e.target.value)}>
            {STATUSES.map((s) => (
              <option key={s.label} value={s.value}>
                {s.label}
              </option>
            ))}
          </select>
        </label>
        <label>
          Rule{" "}
          <select value={rule} onChange={(e) => setRule(e.target.value)}>
            <option value="">Any</option>
            {RULES.map((r) => (
              <option key={r} value={r}>
                {ruleLabel(r)}
              </option>
            ))}
          </select>
        </label>
        <label>
          Assignee{" "}
          <select value={assignee} onChange={(e) => setAssignee(e.target.value)}>
            <option value="">Anyone</option>
            <option value="unassigned">Unassigned</option>
            {/* Hardcoded dev users: there is no users endpoint. Source of truth is
                internal/platform/devusers. */}
            {DEV_USERS.map((u) => (
              <option key={u.id} value={u.id}>
                {u.id}
              </option>
            ))}
          </select>
        </label>
      </form>
      <p className="hint">Sorted by score (highest first), then age.</p>

      {result.state === "loading" && <p role="status">Loading cases…</p>}
      {result.state === "error" && <p role="alert">Could not load cases: {result.message}</p>}
      {result.state === "ok" &&
        (result.data.cases.length === 0 ? (
          <p>No cases match these filters.</p>
        ) : (
          <table>
            <thead>
              <tr>
                <th scope="col">Rule</th>
                <th scope="col">Score</th>
                <th scope="col">Status</th>
                <th scope="col">Assignee</th>
                <th scope="col">Account</th>
                <th scope="col">Created</th>
              </tr>
            </thead>
            <tbody>
              {result.data.cases.map((c) => (
                <tr key={c.id}>
                  <td>
                    <a
                      href={`#/cases/${c.id}`}
                      onClick={(e) => {
                        e.preventDefault();
                        onOpen(c.id);
                      }}
                    >
                      {ruleLabel(c.rule)}
                    </a>
                  </td>
                  <td>{c.score}</td>
                  <td>
                    {c.status}
                    {c.resolution ? ` (${c.resolution})` : ""}
                  </td>
                  <td>{c.assignee ?? "unassigned"}</td>
                  <td>{c.account_id}</td>
                  <td>{formatTime(c.created_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        ))}
    </section>
  );
}
