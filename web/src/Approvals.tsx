import { Check, RefreshCw, X } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { send } from "./api";
import { ACCOUNT_TONE } from "./AccountPanel";
import { CopyValue } from "./CopyValue";
import { formatTime } from "./format";
import { useMe } from "./me";
import { can } from "./permissions";
import { Section } from "./Section";
import type { AccountContext, CaseAction } from "./types";
import { Badge } from "./ui/Badge";
import { Button } from "./ui/Button";
import { Field } from "./ui/Field";
import { Icon } from "./ui/Icon";
import { Skeleton } from "./ui/Skeleton";
import { useToast } from "./ui/Toast";
import { useApi, useSubmit, type Submitter } from "./useApi";

type Verb = "approve" | "reject";

// Where the account stands now, from the case's account endpoint. The word is
// always written; a failed or slow lookup says so instead of guessing, and does
// not stop the decision.
function AccountState({ caseId, reload }: { caseId: string; reload: number }) {
  const account = useApi<AccountContext>(`/v1/cases/${encodeURIComponent(caseId)}/account`, reload);
  if (account.state === "loading") return <span className="muted">checking…</span>;
  if (account.state === "error") return <span className="muted">unavailable</span>;
  return <Badge tone={ACCOUNT_TONE[account.data.status] ?? "closed"}>{account.data.status}</Badge>;
}

// One request waiting for a decision. The row holds the typed reason; the
// request itself (and the one-at-a-time rule) belongs to the page.
function ApprovalRow({
  action,
  submit,
  failure,
  reload,
  announce,
  onDecide,
}: {
  action: CaseAction;
  submit: Submitter;
  // Set when the last decision made on this row failed (the server's message is in submit.error).
  failure: { verb: Verb; n: number } | null;
  reload: number;
  announce: (msg: string) => void;
  onDecide: (verb: Verb, reason: string) => void;
}) {
  const me = useMe();
  const [reason, setReason] = useState("");
  const row = useRef<HTMLLIElement>(null);

  // After a failed decision the pressed button was disabled while the request
  // ran, so a browser dropped focus to the page: give it back unless the user
  // has moved it somewhere on purpose.
  useEffect(() => {
    if (!failure) return;
    const active = document.activeElement;
    if (active && active !== document.body) return;
    row.current?.querySelector<HTMLButtonElement>(`[data-verb="${failure.verb}"]:not(:disabled)`)?.focus();
  }, [failure]);

  const mayApprove = can(me, "approve", { requestedBy: action.requested_by });
  const mayReject = can(me, "reject", { requestedBy: action.requested_by });
  const own = me !== undefined && action.requested_by === me.id;
  const blocked = submit.pending || !reason.trim();
  // The buttons are disabled until a reason is typed, so decide only trims it.
  const decide = (verb: Verb) => onDecide(verb, reason.trim());

  return (
    <li ref={row} className="approval" data-id={action.id}>
      <div className="appr-head">
        <strong className="appr-kind">{action.kind}</strong>
        <p className="appr-who">
          requested by <span className="mono">{action.requested_by}</span> <time dateTime={action.requested_at}>{formatTime(action.requested_at)}</time>
        </p>
      </div>
      <dl className="appr-facts">
        <div>
          <dt>Account</dt>
          <dd>
            <CopyValue value={action.account_id} announce={announce} />
          </dd>
        </div>
        <div>
          <dt>Account status</dt>
          <dd>
            <AccountState caseId={action.case_id} reload={reload} />
          </dd>
        </div>
        <div>
          <dt>Case</dt>
          <dd>
            <CopyValue value={action.case_id} announce={announce} />
            <a href={`#/cases/${action.case_id}`} className="link-target">
              Open case
            </a>
          </dd>
        </div>
      </dl>
      <div className="appr-decide">
        <Field
          label="Reason"
          aria-label={`Reason for ${action.kind} on ${action.account_id}`}
          help="Required to approve or reject."
          value={reason}
          onChange={(e) => setReason(e.target.value)}
          maxLength={1000}
        />
        <div role="group" aria-label={`Decision for ${action.kind} on ${action.account_id}`} className="appr-buttons">
          {mayApprove && (
            <Button variant="primary" data-verb="approve" disabled={blocked} onClick={() => decide("approve")}>
              <Icon icon={Check} />
              Approve
            </Button>
          )}
          {mayReject && (
            <Button variant="danger" data-verb="reject" disabled={blocked} onClick={() => decide("reject")}>
              <Icon icon={X} />
              Reject
            </Button>
          )}
        </div>
      </div>
      {own && <p className="hint appr-own">You requested this, so you cannot approve it: another lead must. You can still reject it.</p>}
      {failure && submit.error && (
        <p role="alert" className="appr-error">
          {submit.error}
        </p>
      )}
    </li>
  );
}

export function Approvals() {
  const me = useMe();
  const submit = useSubmit();
  const toast = useToast();
  const [reload, setReload] = useState(0);
  const [failure, setFailure] = useState<{ id: string; verb: Verb; n: number } | null>(null);
  const [note, setNote] = useState("");
  const heading = useRef<HTMLHeadingElement>(null);
  const listBox = useRef<HTMLDivElement>(null);
  // Set when a decision succeeded: once the refreshed list arrives and the row
  // is gone, focus moves on, unless the user has put it somewhere on purpose.
  const afterDecided = useRef<{ id: string; next: string | null } | null>(null);
  const isLead = can(me, "approve", { requestedBy: "someone" });
  // Fetch only once we know the user is a lead; the server would answer for an
  // analyst too, but the page is not theirs.
  const list = useApi<{ actions: CaseAction[] }>(isLead ? "/v1/actions?state=requested" : null, reload);

  useEffect(() => {
    const pending = afterDecided.current;
    if (!pending || list.state === "loading") return;
    afterDecided.current = null;
    if (list.state === "ok" && list.data.actions.some((a) => a.id === pending.id)) return;
    const active = document.activeElement;
    if (active && active !== document.body) return; // the user moved focus: leave it
    // The decision went through but the list could not be read again: the
    // pressed row may be gone, so keep the keyboard user at the top of the page.
    if (list.state !== "ok") {
      heading.current?.focus();
      return;
    }
    const next = pending.next && listBox.current?.querySelector<HTMLElement>(`li[data-id="${CSS.escape(pending.next)}"] input`);
    (next || heading.current)?.focus();
  }, [list]);

  if (!me) return <p role="status">Loading approvals…</p>;
  if (!isLead) {
    return (
      <section>
        <h2>Approvals</h2>
        <p>Approvals are for leads.</p>
      </section>
    );
  }

  const decide = async (action: CaseAction, verb: Verb, reason: string) => {
    const result = await submit.run(() => send("POST", `/v1/actions/${encodeURIComponent(action.id)}/${verb}`, { reason }));
    // On failure the row stays with the server's message (a 409 means someone
    // else got there first; Refresh updates the list). A second click while a
    // request was in flight is ignored: no message, no reload, no focus move.
    if (result === "failed") setFailure({ id: action.id, verb, n: (failure?.n ?? 0) + 1 });
    if (result !== "ok") return;
    setFailure(null);
    // Approving executes the action in the same transaction (casework.md), so
    // "approved" is true as soon as the request succeeds.
    toast(`${action.kind[0].toUpperCase()}${action.kind.slice(1)} request ${verb === "approve" ? "approved" : "rejected"}`);
    const rows = list.state === "ok" ? list.data.actions : [];
    const i = rows.findIndex((a) => a.id === action.id);
    afterDecided.current = { id: action.id, next: (rows[i + 1] ?? rows[i - 1])?.id ?? null };
    setReload((n) => n + 1);
  };

  return (
    <div className="approvals">
      <h2 tabIndex={-1} ref={heading}>
        Approvals
      </h2>
      <div className="appr-intro">
        <p className="hint">Pending freeze and unfreeze requests, oldest first. A reason is required to approve or reject.</p>
        <Button disabled={submit.pending} onClick={() => setReload((n) => n + 1)}>
          <Icon icon={RefreshCw} />
          Refresh
        </Button>
      </div>
      <div ref={listBox}>
        <Section
          title="Pending requests"
          remote={list}
          isEmpty={(d) => d.actions.length === 0}
          emptyText="No pending approvals."
          loading={<Skeleton lines={3} label="Loading approvals…" />}
        >
          {(d) => (
            <ul className="appr-list" role="list">
              {d.actions.map((a) => (
                <ApprovalRow
                  key={a.id}
                  action={a}
                  submit={submit}
                  failure={failure?.id === a.id ? failure : null}
                  reload={reload}
                  announce={setNote}
                  onDecide={(verb, reason) => decide(a, verb, reason)}
                />
              ))}
            </ul>
          )}
        </Section>
      </div>
      <p role="status" className="sr-only">
        {note}
      </p>
    </div>
  );
}
