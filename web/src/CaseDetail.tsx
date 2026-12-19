import { CaseControls } from "./CaseControls";
import { useEffect, useRef, useState } from "react";
import { useMe } from "./me";
import { formatAmount, formatTime, ruleLabel, statusLabel } from "./format";
import { paymentAnchor, resolveEvidence } from "./evidence";
import { Recommendation as AdviceBox } from "./Recommendation";
import { Timeline } from "./Timeline";
import type { AccountContext, Case, CaseAction, CaseEvent, Recommendation } from "./types";
import { Badge, STATUS_TONE } from "./ui/Badge";
import { RelativeTime } from "./ui/RelativeTime";
import { ScoreMeter } from "./ui/ScoreMeter";
import { Skeleton } from "./ui/Skeleton";
import { useApi, type Remote } from "./useApi";

// One placeholder per field of the status line below, so the skeleton wraps like it.
const STATUSLINE_FIELDS = ["rule", "score", "status", "assignee", "account", "opened"];

function Section<T>({
  title,
  remote,
  isEmpty,
  emptyText,
  loading,
  ledger,
  children,
}: {
  title: string;
  remote: Remote<T>;
  isEmpty: (data: T) => boolean;
  emptyText: string;
  // Replaces the "Loading…" line, e.g. with a skeleton shaped like the content.
  loading?: React.ReactNode;
  // Draws the empty and error states as designed boxes (the timeline and the
  // recommendation); the other sections keep plain lines until they are restyled.
  ledger?: boolean;
  children: (data: T) => React.ReactNode;
}) {
  return (
    <section className={ledger ? "section-ledger" : undefined}>
      <h3>{title}</h3>
      {remote.state === "loading" && (loading ?? <p role="status">Loading {title.toLowerCase()}…</p>)}
      {remote.state === "error" && (
        <p role="alert" className="section-error">
          Could not load {title.toLowerCase()}: {remote.message}
        </p>
      )}
      {remote.state === "ok" && (isEmpty(remote.data) ? <p className="section-empty">{emptyText}</p> : children(remote.data))}
    </section>
  );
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
  // The DOM id of the payment or event an evidence chip jumped to; cleared when focus leaves it.
  const [highlight, setHighlight] = useState<string | null>(null);
  const jump = (anchor: string) => {
    const el = document.getElementById(anchor);
    if (!el) return;
    setHighlight(anchor);
    el.focus({ preventScroll: true });
    const reduced = window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
    el.scrollIntoView?.({ block: "center", behavior: reduced ? "auto" : "smooth" });
  };
  const clearHighlight = (anchor: string) => setHighlight((h) => (h === anchor ? null : h));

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
        loading={
          <div className="advice">
            <Skeleton lines={6} label="Loading recommendation…" />
          </div>
        }
        ledger
      >
        {(d) => (
          <AdviceBox
            advice={d.recommendation as Recommendation}
            resolve={(evidenceId) =>
              resolveEvidence(
                evidenceId,
                events.state === "ok" ? events.data.events : undefined,
                account.state === "ok" ? account.data.payments : undefined,
              )
            }
            onJump={jump}
          />
        )}
      </Section>

      <Section
        title="Timeline"
        remote={events}
        isEmpty={(d) => d.events.length === 0}
        emptyText="No events yet."
        loading={<Skeleton lines={5} label="Loading timeline…" />}
        ledger
      >
        {(d) => <Timeline events={d.events} highlight={highlight} onBlurItem={clearHighlight} />}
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
              <table className="payments-table">
                <thead>
                  <tr>
                    <th scope="col">Time</th>
                    <th scope="col">Amount</th>
                    <th scope="col">Device</th>
                  </tr>
                </thead>
                <tbody>
                  {a.payments.map((p) => (
                    <tr
                      key={p.event_id}
                      id={paymentAnchor(p.event_id)}
                      tabIndex={-1}
                      data-hit={highlight === paymentAnchor(p.event_id) ? "true" : undefined}
                      onBlur={() => clearHighlight(paymentAnchor(p.event_id))}
                    >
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
