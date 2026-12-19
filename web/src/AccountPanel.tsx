import { CopyValue } from "./CopyValue";
import { paymentAnchor } from "./evidence";
import { formatAmount, formatTime } from "./format";
import type { AccountContext } from "./types";
import { Badge, type Tone } from "./ui/Badge";

// The account's state as a badge; the word is always shown, the tone only adds
// to it. Statuses come from internal/casework (active, frozen) and the
// "unknown" the account endpoint reports for an account with no state yet.
export const ACCOUNT_TONE: Record<string, Tone> = { active: "low", frozen: "danger", unknown: "closed" };

// The account context of a case: its status, recent payments and linked
// accounts. highlight is the DOM id of the payment an evidence chip just
// jumped to; each payment row carries paymentAnchor(event_id) as its id, is
// focusable by script (tabindex -1) and carries data-hit while highlighted,
// which is what evidence.ts and the chips rely on.
export function AccountPanel({
  account,
  highlight,
  onBlurRow,
  announce,
}: {
  account: AccountContext;
  highlight: string | null;
  onBlurRow: (anchor: string) => void;
  // Says a copy outcome through the page's one status line.
  announce: (msg: string) => void;
}) {
  return (
    <>
      <dl className="account-head">
        <div>
          <dt>Account ID</dt>
          <dd>
            <CopyValue value={account.account_id} announce={announce} />
          </dd>
        </div>
        <div>
          <dt>Account status</dt>
          <dd>
            <Badge tone={ACCOUNT_TONE[account.status] ?? "closed"}>{account.status}</Badge>
          </dd>
        </div>
      </dl>

      <h4>Recent payments</h4>
      {account.payments.length === 0 ? (
        <p className="section-empty">No payments recorded.</p>
      ) : (
        <table className="payments-table">
          <thead>
            <tr>
              <th scope="col">Time</th>
              <th scope="col" className="num">
                Amount
              </th>
              <th scope="col">Device</th>
            </tr>
          </thead>
          <tbody>
            {account.payments.map((p) => {
              const anchor = paymentAnchor(p.event_id);
              return (
                <tr
                  key={p.event_id}
                  id={anchor}
                  tabIndex={-1}
                  data-hit={highlight === anchor ? "true" : undefined}
                  onBlur={(ev) => {
                    // Focus moving to a copy button inside the row keeps the highlight.
                    if (!ev.currentTarget.contains(ev.relatedTarget)) onBlurRow(anchor);
                  }}
                >
                  <td>
                    <time dateTime={p.occurred_at}>{formatTime(p.occurred_at)}</time>
                  </td>
                  <td className="num mono">{formatAmount(p.amount_minor, p.currency)}</td>
                  <td>{p.device_id ? <CopyValue value={p.device_id} announce={announce} /> : <span className="muted">none</span>}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}

      <h4>Linked accounts</h4>
      {account.linked_accounts.length === 0 ? (
        <p className="section-empty">No linked accounts.</p>
      ) : (
        <ul className="linked" role="list">
          {account.linked_accounts.map((l) => (
            <li key={l.account_id}>
              <CopyValue value={l.account_id} announce={announce} />
              <div className="linked-devices">
                <span className="muted">Shared devices</span>
                <span className="idlist">
                  {l.shared_devices.map((d) => (
                    <CopyValue key={d} value={d} announce={announce} />
                  ))}
                </span>
              </div>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}
