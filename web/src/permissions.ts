import type { Me } from "./types";

// The UI only hides controls; the server enforces every permission. These
// rules mirror internal/platform/authz (minRole and the assign and approve
// cases of Check), the source of truth: change them together.
const RANK: Record<string, number> = { analyst: 1, lead: 2, admin: 3 };

const MIN_ROLE = {
  assign: "analyst",
  comment: "analyst",
  close: "analyst",
  reopen: "analyst",
  request_action: "analyst",
  reassign: "lead",
  approve: "lead",
  reject: "lead",
} as const;

export type Op = keyof typeof MIN_ROLE;

export interface Target {
  caseAssignee?: string | null;
  requestedBy?: string;
}

export function can(me: Me | undefined, op: Op, target: Target = {}): boolean {
  if (!me || me.kind !== "human") return false;
  if ((RANK[me.role] ?? 0) < RANK[MIN_ROLE[op]]) return false;
  if (op === "assign") {
    // Assigning is to oneself; taking a case someone else holds needs a lead.
    const holder = target.caseAssignee;
    if (holder && holder !== me.id && (RANK[me.role] ?? 0) < RANK.lead) return false;
  }
  if (op === "approve" || op === "reject") {
    if (!target.requestedBy) return false;
    if (op === "approve" && target.requestedBy === me.id) return false;
  }
  return true;
}
