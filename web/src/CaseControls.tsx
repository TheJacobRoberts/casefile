import { useEffect, useId, useRef, useState } from "react";
import { send } from "./api";
import { DEV_USERS } from "./auth";
import { can } from "./permissions";
import type { AccountContext, Case, CaseAction, Me } from "./types";
import { Button } from "./ui/Button";
import { Dialog } from "./ui/Dialog";
import { useToast } from "./ui/Toast";
import { useSubmit } from "./useApi";

type DialogKind = "close" | "request";
// Where focus goes after a request settled, if the user has not moved it: the
// bar (its buttons may have been replaced by the change), the comment box (to
// keep writing) or, when a request from inside a dialog failed, its confirm
// button (disabled while the request ran, so a browser drops focus to the page;
// the alert is not focused, it announces itself).
type FocusTarget = "bar" | "comment" | "confirm";

// The action bar an analyst or lead has on one case. Hidden controls are only a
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
  const toast = useToast();
  const [comment, setComment] = useState("");
  const [resolution, setResolution] = useState("");
  const [assignee, setAssignee] = useState("");
  const [dialog, setDialog] = useState<DialogKind | null>(null);
  const resolutionId = useId();

  const bar = useRef<HTMLElement>(null);
  const commentBox = useRef<HTMLTextAreaElement>(null);
  const confirmBtn = useRef<HTMLButtonElement>(null);
  // The open dialog, readable from an async function that outlives a render.
  const openDialogRef = useRef<DialogKind | null>(null);
  // The button that opened the dialog: Dialog returns focus to it on close.
  const dialogOpener = useRef<Element | null>(null);
  // Set when a request settles; the effect below applies it after the render.
  const refocus = useRef<{ target: FocusTarget; startedFrom: Element | null } | null>(null);
  const [settled, setSettled] = useState(0);
  useEffect(() => {
    const pending = refocus.current;
    if (!pending) return;
    refocus.current = null;
    const opener = dialogOpener.current;
    if (!openDialogRef.current) dialogOpener.current = null;
    // Leave focus alone if the user moved it somewhere else while the request
    // ran. It counts as "not moved" on the page (browsers drop focus from a
    // button that becomes disabled), on the control that started the request,
    // or on the button the closing dialog gave it back to.
    const now = document.activeElement;
    const unmoved = !now || now === document.body || now === pending.startedFrom || now === opener;
    if (!unmoved) return;
    // The confirm button is gone if the dialog was closed meanwhile (Escape).
    const el = pending.target === "confirm" ? confirmBtn.current : { bar, comment: commentBox }[pending.target].current;
    (el ?? bar.current)?.focus();
  }, [settled]);

  function setDialogKind(kind: DialogKind | null) {
    openDialogRef.current = kind;
    setDialog(kind);
  }

  const base = `/v1/cases/${encodeURIComponent(kase.id)}`;
  const closed = kase.status === "closed";

  // Runs a mutation, then refreshes case, timeline, account and actions and
  // confirms with one toast, saying what the server accepted. A 409 means the
  // page was out of date, so it refreshes then too; a failure toasts nothing
  // (its alert stays where it was), and neither does a submit that was ignored.
  async function act(fn: () => Promise<unknown>, confirmation: string, after?: () => void, focus: FocusTarget = "bar") {
    const startedFrom = document.activeElement;
    const result = await submit.run(async () => {
      try {
        await fn();
      } catch (err) {
        if (err instanceof Error && "status" in err && err.status === 409) onChanged();
        throw err;
      }
    });
    // A second submit while one is in flight did nothing; it must not move focus.
    if (result === "ignored") return;
    if (result === "ok") {
      after?.();
      toast(confirmation);
      onChanged();
      refocus.current = { target: focus, startedFrom };
    } else {
      // The control that was pressed was disabled while the request ran. The
      // dialog is read now, not when the action started: Escape may have closed it.
      refocus.current = { target: openDialogRef.current ? "confirm" : focus, startedFrom };
    }
    setSettled((n) => n + 1);
  }

  function openDialog(kind: DialogKind) {
    submit.dismiss();
    dialogOpener.current = document.activeElement;
    setDialogKind(kind);
  }
  // Cancel, Escape or a click outside. A request already sent keeps going and
  // reports in the bar if it fails.
  function closeDialog() {
    setDialogKind(null);
    setResolution("");
    if (!submit.pending) submit.dismiss();
  }

  const status = account?.status;
  // Kinds are KindFreeze and KindUnfreeze in internal/casework/workflow.go.
  const kind = status === "active" ? "freeze" : status === "frozen" ? "unfreeze" : null;
  const pending = actions?.some((a) => a.state === "requested" && a.kind === kind);

  const assignable = DEV_USERS.filter((u) => u.id !== kase.assignee);

  // One alert at a time: inside the dialog while it is open (the page behind
  // a modal is out of reach), in the bar otherwise.
  const failure = submit.error && (
    <p role="alert">
      {submit.error}
    </p>
  );

  return (
    <section aria-label="Case controls" className="actionbar" tabIndex={-1} ref={bar}>
      <div className="actionbar-row">
        {!closed && can(me, "assign", { caseAssignee: kase.assignee }) && kase.assignee !== me.id && (
          <Button disabled={submit.pending} onClick={() => act(() => send("PUT", `${base}/assignee`, { assignee: me.id }), "Assigned to you")}>
            Assign to me
          </Button>
        )}

        {!closed && can(me, "reassign") && (
          <form
            className="actionbar-reassign"
            onSubmit={(e) => {
              e.preventDefault();
              if (assignee) void act(() => send("PUT", `${base}/assignee`, { assignee }), `Reassigned to ${assignee}`, () => setAssignee(""));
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
            </label>
            <Button type="submit" disabled={submit.pending || !assignee}>
              Reassign
            </Button>
          </form>
        )}

        {!closed && can(me, "close") && (
          <Button disabled={submit.pending} onClick={() => openDialog("close")}>
            Close case
          </Button>
        )}

        {closed && can(me, "reopen") && (
          <Button disabled={submit.pending} onClick={() => act(() => send("POST", `${base}/reopen`, {}), "Case reopened")}>
            Reopen case
          </Button>
        )}

        {!closed &&
          kind &&
          can(me, "request_action") &&
          (pending ? (
            <span className="muted">A {kind} request is already waiting for a lead to decide.</span>
          ) : (
            <Button disabled={submit.pending} onClick={() => openDialog("request")}>
              {kind === "freeze" ? "Request freeze" : "Request unfreeze"}
            </Button>
          ))}
      </div>

      {!dialog && failure}

      {can(me, "comment") && (
        <form
          className="actionbar-comment"
          onSubmit={(e) => {
            e.preventDefault();
            if (comment.trim())
              void act(() => send("POST", `${base}/comments`, { text: comment.trim() }), "Comment added", () => setComment(""), "comment");
          }}
        >
          <label>
            Comment
            <textarea ref={commentBox} value={comment} onChange={(e) => setComment(e.target.value)} rows={2} />
          </label>
          <Button type="submit" disabled={submit.pending || !comment.trim()}>
            Add comment
          </Button>
        </form>
      )}

      <Dialog open={dialog === "close"} title="Close this case?" onClose={closeDialog}>
        <p>
          Closing records your resolution on the case timeline and takes the case out of the open queue. A closed case can
          be reopened later.
        </p>
        <div className="field">
          <label htmlFor={resolutionId}>Resolution</label>
          {/* Source of truth: the resolution check in internal/casework/actions.go. */}
          <select id={resolutionId} value={resolution} onChange={(e) => setResolution(e.target.value)}>
            <option value="">Choose a resolution</option>
            <option value="fraud">Fraud</option>
            <option value="legitimate">Legitimate</option>
          </select>
        </div>
        {dialog === "close" && failure}
        <div className="dialog-actions">
          <Button onClick={closeDialog}>Cancel</Button>
          <Button
            ref={confirmBtn}
            variant="primary"
            disabled={submit.pending || !resolution}
            onClick={() => void act(() => send("POST", `${base}/close`, { resolution }), `Case closed as ${resolution}`, () => { setResolution(""); setDialogKind(null); })}
          >
            Confirm close
          </Button>
        </div>
      </Dialog>

      <Dialog
        open={dialog === "request"}
        title={kind === "unfreeze" ? "Request an unfreeze?" : "Request a freeze?"}
        onClose={closeDialog}
      >
        <p>
          Approval marks account <span className="mono">{kase.account_id}</span>{" "}
          {kind === "unfreeze" ? "as active again. " : "as frozen. "}
          This only sends the request: nothing changes until a lead approves it.
        </p>
        {dialog === "request" && failure}
        <div className="dialog-actions">
          <Button onClick={closeDialog}>Cancel</Button>
          <Button
            ref={confirmBtn}
            variant="primary"
            disabled={submit.pending}
            onClick={() => {
              if (kind) void act(() => send("POST", `${base}/actions`, { kind }), kind === "freeze" ? "Freeze requested" : "Unfreeze requested", () => setDialogKind(null));
            }}
          >
            {kind === "unfreeze" ? "Send unfreeze request" : "Send freeze request"}
          </Button>
        </div>
      </Dialog>
    </section>
  );
}
