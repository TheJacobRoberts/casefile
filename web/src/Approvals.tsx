import { useState } from "react";
import { send } from "./api";
import { formatTime } from "./format";
import { useMe } from "./me";
import { can } from "./permissions";
import type { CaseAction } from "./types";
import { useApi, useSubmit } from "./useApi";

function ApprovalRow({ action, onDecided }: { action: CaseAction; onDecided: () => void }) {
  const me = useMe();
  const submit = useSubmit();
  const [reason, setReason] = useState("");

  const decide = async (verb: "approve" | "reject") => {
    if (!reason.trim()) return;
    const ok = await submit.run(() => send("POST", `/v1/actions/${encodeURIComponent(action.id)}/${verb}`, { reason: reason.trim() }));
    // On failure the row stays with the server's message (a 409 means someone
    // else got there first; Refresh updates the list).
    if (ok === "ok") onDecided();
  };

  const mayApprove = can(me, "approve", { requestedBy: action.requested_by });
  const mayReject = can(me, "reject", { requestedBy: action.requested_by });
  const own = me !== undefined && action.requested_by === me.id;

  return (
    <li>
      <p>
        <strong>{action.kind}</strong> account {action.account_id}, requested by {action.requested_by}{" "}
        {formatTime(action.requested_at)}.{" "}
        <a href={`#/cases/${action.case_id}`}>Open case</a>
      </p>
      <label>
        Reason{" "}
        <input
          aria-label={`Reason for ${action.kind} on ${action.account_id}`}
          value={reason}
          onChange={(e) => setReason(e.target.value)}
          maxLength={1000}
        />
      </label>{" "}
      {mayApprove && (
        <button type="button" disabled={submit.pending || !reason.trim()} onClick={() => decide("approve")}>
          Approve
        </button>
      )}{" "}
      {mayReject && (
        <button type="button" disabled={submit.pending || !reason.trim()} onClick={() => decide("reject")}>
          Reject
        </button>
      )}
      {own && <p className="hint">You requested this, so you cannot approve it: another lead must. You can still reject it.</p>}
      {submit.error && <p role="alert">{submit.error}</p>}
    </li>
  );
}

export function Approvals() {
  const me = useMe();
  const [reload, setReload] = useState(0);
  const isLead = can(me, "approve", { requestedBy: "someone" });
  // Fetch only once we know the user is a lead; the server would answer for an
  // analyst too, but the page is not theirs.
  const list = useApi<{ actions: CaseAction[] }>(isLead ? "/v1/actions?state=requested" : null, reload);

  if (!me) return <p role="status">Loading approvals…</p>;
  if (!isLead) {
    return (
      <section>
        <h2>Approvals</h2>
        <p>Approvals are for leads.</p>
      </section>
    );
  }

  return (
    <section>
      <h2>Approvals</h2>
      <p className="hint">Pending freeze and unfreeze requests, oldest first. A reason is required to approve or reject.</p>
      <p>
        <button type="button" onClick={() => setReload((n) => n + 1)}>
          Refresh
        </button>
      </p>
      {list.state === "loading" && <p role="status">Loading approvals…</p>}
      {list.state === "error" && <p role="alert">Could not load approvals: {list.message}</p>}
      {list.state === "ok" &&
        (list.data.actions.length === 0 ? (
          <p>No pending approvals.</p>
        ) : (
          <ul className="plain">
            {list.data.actions.map((a) => (
              <ApprovalRow key={a.id} action={a} onDecided={() => setReload((n) => n + 1)} />
            ))}
          </ul>
        ))}
    </section>
  );
}
