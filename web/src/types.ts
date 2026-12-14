export interface Case {
  id: string;
  tenant_id: string;
  account_id: string;
  rule: string;
  score: number;
  status: string;
  resolution: string | null;
  assignee: string | null;
  created_at: string;
  updated_at: string;
}

export interface CaseEvent {
  id: number;
  type: string;
  actor: string;
  payload: Record<string, unknown> | null;
  at: string;
}

export interface Payment {
  event_id: string;
  amount_minor: number;
  currency: string;
  device_id: string | null;
  occurred_at: string;
  ingested_at: string;
}

export interface Device {
  device_id: string;
  first_seen: string;
  last_seen: string;
}

export interface LinkedAccount {
  account_id: string;
  shared_devices: string[];
}

export interface AccountContext {
  account_id: string;
  status: string;
  payments: Payment[];
  devices: Device[];
  linked_accounts: LinkedAccount[];
}

export interface CaseAction {
  id: string;
  case_id: string;
  account_id: string;
  kind: string;
  state: string;
  requested_by: string;
  decided_by: string | null;
  decision_reason: string | null;
  requested_at: string;
  decided_at: string | null;
  executed_at: string | null;
}

export interface Me {
  id: string;
  display_name: string;
  role: string;
  kind: string;
}

// The triage agent's advice on a case. It is advice only: it never acts.
export interface Recommendation {
  id: string;
  case_id: string;
  verdict: "fraud" | "legitimate" | "needs_manual_triage";
  confidence: number;
  reasoning: string;
  evidence_ids: string[];
  model: string;
  prompt_version: string;
  created_by: string;
  created_at: string;
}
