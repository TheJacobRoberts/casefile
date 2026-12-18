import { CaseControls } from "./CaseControls";
import { useEffect, useRef, useState } from "react";
import { useMe } from "./me";
import { formatAmount, formatTime, ruleLabel, statusLabel } from "./format";
import type { AccountContext, Case, CaseAction, CaseEvent, Recommendation } from "./types";
import { Badge, STATUS_TONE } from "./ui/Badge";
import { RelativeTime } from "./ui/RelativeTime";
import { ScoreMeter } from "./ui/ScoreMeter";
import { useApi, type Remote } from "./useApi";

const EVENT_LABELS: Record<string, string> = {
  created: "Case opened",
  rule_hit: "Rule hit",
  assigned: "Assigned",
  reassigned: "Reassigned",
  commented: "Comment added",
  closed: "Case closed",
  reopened: "Case reopened",
  action_requested: "Action requested",
  action_approved: "Action approved",
  action_rejected: "Action rejected",
  action_executed: "Action executed",
  recommendation: "AI recommendation (advice only)",
};

const VERDICT_LABELS: Record<string, string> = {
  fraud: "Likely fraud",
  legitimate: "Likely legitimate",
  needs_manual_triage: "Needs manual triage",
};

// One placeholder per field of the status line below, so the skeleton wraps like it.
const STATUSLINE_FIELDS = ["rule", "score", "status", "assignee", "account", "opened"];

export function eventLabel(type: string): string {
  return EVENT_LABELS[type] ?? type.replace(/_/g, " ");
}

function Section<T>({
  title,
  remote,
  isEmpty,
  emptyText,
  children,
}: {
  title: string;
  remote: Remote<T>;
  isEmpty: (data: T) => boolean;
  emptyText: string;
  children: (data: T) => React.ReactNode;
}) {
  return (
    <section>
      <h3>{title}</h3>
      {remote.state === "loading" && <p role="status">Loading {title.toLowerCase()}…</p>}
      {remote.state === "error" && (
        <p role="alert">
          Could not load {title.toLowerCase()}: {remote.message}
        </p>
      )}
      {remote.state === "ok" && (isEmpty(remote.data) ? <p>{emptyText}</p> : children(remote.data))}
    </section>
  );
}

function detailValue(v: unknown): string {
  if (Array.isArray(v)) return v.map((x) => (typeof x === "object" && x !== null ? JSON.stringify(x) : String(x))).join(", ");
  return typeof v === "object" ? JSON.stringify(v) : String(v);
}

// Fields are separated by semicolons, so a list value can use commas.
function payloadDetails(payload: CaseEvent["payload"]): string {
  if (!payload) return "";
  if (typeof payload.text === "string") return payload.text;
  return Object.entries(payload)
    .filter(([, v]) => v !== null && v !== "")
    .map(([k, v]) => `${k.replace(/_/g, " ")}: ${detailValue(v)}`)
    .join("; ");
}

export function CaseDetail({
  id,
  onBack,
  onChanged,
  focusHeading,
}: {
  id: string;
  // Present on the two-page layout; beside the queue there is nothing to go back to.
  onBack?: () => void;
  // Called after a mutation, so a queue shown beside the case can refetch.
  onChanged?: () => void;
  // Move focus to the heading on open (the two-page layout replaced the queue).
  focusHeading?: boolean;
}) {
  const base = `/v1/cases/${encodeURIComponent(id)}`;
  const me = useMe();
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    if (focusHeading) heading.current?.focus();
  }, [focusHeading]);
  // Bumped after every mutation so case, timeline, account and actions refetch.
  const [reload, setReload] = useState(0);
  const kase = useApi<Case>(base, reload);
  const events = useApi<{ events: CaseEvent[] }>(`${base}/events`, reload);
  const account = useApi<AccountContext>(`${base}/account`, reload);
  const actions = useApi<{ actions: CaseAction[] }>(`${base}/actions`, reload);
  const recommendation = useApi<{ recommendation: Recommendation | null }>(`${base}/recommendation`, reload);

  return (
    <article>
      {onBack && (
        <p>
          <a
            href="#/"
            onClick={(e) => {
              e.preventDefault();
              onBack();
            }}
          >
            Back to queue
          </a>
        </p>
      )}
      <h2 tabIndex={-1} ref={heading}>
        Case
      </h2>
      {kase.state === "loading" && (
        <div className="statusline statusline-loading" role="status" aria-label="Loading case…">
          {STATUSLINE_FIELDS.map((f) => (
            <div key={f} aria-hidden="true">
              <span className="skeleton skeleton-label" />
              <span className="skeleton skeleton-value" />
            </div>
          ))}
        </div>
      )}
      {kase.state === "error" && <p role="alert">Could not load case: {kase.message}</p>}
      {kase.state === "ok" && (
        <dl className="statusline">
          <div>
            <dt>Rule</dt>
            <dd>{ruleLabel(kase.data.rule)}</dd>
          </div>
          <div>
            <dt>Score</dt>
            <dd>
              <ScoreMeter score={kase.data.score} />
            </dd>
          </div>
          <div>
            <dt>Status</dt>
            <dd>
              <Badge tone={STATUS_TONE[kase.data.status] ?? "closed"}>{statusLabel(kase.data.status, kase.data.resolution)}</Badge>
            </dd>
          </div>
          <div>
            <dt>Assignee</dt>
            <dd className="mono">{kase.data.assignee ?? "unassigned"}</dd>
          </div>
          <div>
            <dt>Account</dt>
            <dd className="mono statusline-account">{kase.data.account_id}</dd>
          </div>
          <div>
            <dt>Created</dt>
            <dd>
              <RelativeTime iso={kase.data.created_at} />
            </dd>
          </div>
        </dl>
      )}

      {kase.state === "ok" && me && (
        <CaseControls
          kase={kase.data}
          me={me}
          account={account.state === "ok" ? account.data : undefined}
          actions={actions.state === "ok" ? actions.data.actions : undefined}
          onChanged={() => {
            setReload((n) => n + 1);
            onChanged?.();
          }}
        />
      )}

      <Section
        title="Recommendation"
        remote={recommendation}
        isEmpty={(d) => !d.recommendation}
        emptyText="No AI recommendation yet."
      >
        {(d) => {
          const r = d.recommendation as Recommendation;
          return (
            <>
              <p>
                <em>Advice from an AI model, not a decision. The decision is yours; it cannot act on the account.</em>
              </p>
              <p>
                <strong>{VERDICT_LABELS[r.verdict] ?? r.verdict}</strong>
                {r.verdict !== "needs_manual_triage" && <>, confidence {Math.round(r.confidence * 100)}%</>}
              </p>
              <p>{r.reasoning}</p>
              {r.evidence_ids.length > 0 && (
                <p>
                  Evidence cited: <code>{r.evidence_ids.join(", ")}</code>
                </p>
              )}
              <p>
                <small>
                  Model {r.model}, prompt {r.prompt_version}, written {formatTime(r.created_at)}
                </small>
              </p>
            </>
          );
        }}
      </Section>

      <Section
        title="Timeline"
        remote={events}
        isEmpty={(d) => d.events.length === 0}
        emptyText="No events yet."
      >
        {(d) => (
          <ol className="timeline">
            {d.events.map((e) => (
              <li key={e.id}>
                <strong>{eventLabel(e.type)}</strong> by {e.actor} <time>{formatTime(e.at)}</time>
                {payloadDetails(e.payload) && <div>{payloadDetails(e.payload)}</div>}
              </li>
            ))}
          </ol>
        )}
      </Section>

      <Section
        title="Account"
        remote={account}
        isEmpty={() => false}
        emptyText=""
      >
        {(a) => (
          <>
            <p>
              Account {a.account_id}, status: <strong>{a.status}</strong>
            </p>
            <h4>Recent payments</h4>
            {a.payments.length === 0 ? (
              <p>No payments recorded.</p>
            ) : (
              <table>
                <thead>
                  <tr>
                    <th scope="col">Time</th>
                    <th scope="col">Amount</th>
                    <th scope="col">Device</th>
                  </tr>
                </thead>
                <tbody>
                  {a.payments.map((p) => (
                    <tr key={p.event_id}>
                      <td>{formatTime(p.occurred_at)}</td>
                      <td>{formatAmount(p.amount_minor, p.currency)}</td>
                      <td>{p.device_id ?? "none"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
            <h4>Linked accounts</h4>
            {a.linked_accounts.length === 0 ? (
              <p>No linked accounts.</p>
            ) : (
              <ul>
                {a.linked_accounts.map((l) => (
                  <li key={l.account_id}>
                    {l.account_id}, shared devices: {l.shared_devices.join(", ")}
                  </li>
                ))}
              </ul>
            )}
          </>
        )}
      </Section>

      <Section
        title="Actions"
        remote={actions}
        isEmpty={(d) => d.actions.length === 0}
        emptyText="No actions on this case."
      >
        {(d) => (
          <ul>
            {d.actions.map((a) => (
              <li key={a.id}>
                {a.kind} ({a.state}), requested by {a.requested_by} {formatTime(a.requested_at)}
                {a.decided_by ? `, decided by ${a.decided_by}` : ""}
                {a.decision_reason ? `: ${a.decision_reason}` : ""}
              </li>
            ))}
          </ul>
        )}
      </Section>
    </article>
  );
}
