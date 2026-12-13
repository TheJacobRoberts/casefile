import { useState } from "react";
import { send } from "./api";
import { DEV_USERS } from "./auth";
import { can } from "./permissions";
import type { AccountContext, Case, CaseAction, Me } from "./types";
import { useSubmit } from "./useApi";

// The controls an analyst or lead has on one case. Hidden controls are only a
// convenience: the server answers 403 for anything the role may not do, and
// that message is shown here.
export function CaseControls({
  kase,
  me,
  account,
  actions,
  onChanged,
}: {
  kase: Case;
  me: Me;
  account: AccountContext | undefined;
  actions: CaseAction[] | undefined;
  onChanged: () => void;
}) {
  const submit = useSubmit();
  const [comment, setComment] = useState("");
  const [resolution, setResolution] = useState("");
  const [assignee, setAssignee] = useState("");

  const base = `/v1/cases/${encodeURIComponent(kase.id)}`;
  const closed = kase.status === "closed";

  // Runs a mutation, then refreshes case, timeline, account and actions. A 409
  // means the page was out of date, so it refreshes then too.
  async function act(fn: () => Promise<unknown>, after?: () => void) {
    const ok = await submit.run(async () => {
      try {
        await fn();
      } catch (err) {
        if (err instanceof Error && "status" in err && err.status === 409) onChanged();
        throw err;
      }
    });
    if (ok) {
      after?.();
      onChanged();
    }
  }

  const status = account?.status;
  // Kinds are KindFreeze and KindUnfreeze in internal/casework/workflow.go.
  const kind = status === "active" ? "freeze" : status === "frozen" ? "unfreeze" : null;
  const pending = actions?.some((a) => a.state === "requested" && a.kind === kind);

  const assignable = DEV_USERS.filter((u) => u.id !== kase.assignee);

  return (
    <section aria-label="Case controls" className="controls">
      <h3>Actions you can take</h3>
      {submit.error && <p role="alert">{submit.error}</p>}

      {!closed && can(me, "assign", { caseAssignee: kase.assignee }) && kase.assignee !== me.id && (
        <p>
          <button type="button" disabled={submit.pending} onClick={() => act(() => send("PUT", `${base}/assignee`, { assignee: me.id }))}>
            Assign to me
          </button>
        </p>
      )}

      {!closed && can(me, "reassign") && (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (assignee) void act(() => send("PUT", `${base}/assignee`, { assignee }), () => setAssignee(""));
          }}
        >
          <label>
            Reassign to{" "}
            <select value={assignee} onChange={(e) => setAssignee(e.target.value)}>
              <option value="">Choose a user</option>
              {assignable.map((u) => (
                <option key={u.id} value={u.id}>
                  {u.id}
                </option>
              ))}
            </select>
          </label>{" "}
          <button type="submit" disabled={submit.pending || !assignee}>
            Reassign
          </button>
        </form>
      )}

      {can(me, "comment") && (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (comment.trim()) void act(() => send("POST", `${base}/comments`, { text: comment.trim() }), () => setComment(""));
          }}
        >
          <label>
            Comment
            <br />
            <textarea value={comment} onChange={(e) => setComment(e.target.value)} rows={3} cols={50} />
          </label>
          <br />
          <button type="submit" disabled={submit.pending || !comment.trim()}>
            Add comment
          </button>
        </form>
      )}

      {!closed && can(me, "close") && (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (resolution) void act(() => send("POST", `${base}/close`, { resolution }), () => setResolution(""));
          }}
        >
          {/* Source of truth: the resolution check in internal/casework/actions.go. */}
          <label>
            Resolution{" "}
            <select value={resolution} onChange={(e) => setResolution(e.target.value)}>
              <option value="">Choose a resolution</option>
              <option value="fraud">Fraud</option>
              <option value="legitimate">Legitimate</option>
            </select>
          </label>{" "}
          <button type="submit" disabled={submit.pending || !resolution}>
            Close case
          </button>
        </form>
      )}

      {closed && can(me, "reopen") && (
        <p>
          <button type="button" disabled={submit.pending} onClick={() => act(() => send("POST", `${base}/reopen`, {}))}>
            Reopen case
          </button>
        </p>
      )}

      {!closed && kind && can(me, "request_action") && (
        <p>
          {pending ? (
            <>A {kind} request is already waiting for a lead to decide.</>
          ) : (
            <button type="button" disabled={submit.pending} onClick={() => act(() => send("POST", `${base}/actions`, { kind }))}>
              {kind === "freeze" ? "Request freeze" : "Request unfreeze"}
            </button>
          )}
        </p>
      )}
    </section>
  );
}
