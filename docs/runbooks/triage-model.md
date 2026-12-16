# Runbook: triage agent model errors

The triage agent (`TRIAGE_MODEL=claude`) calls the Anthropic API. Failed calls are counted in `triage_model_errors_total{kind}` on `localhost:8084/metrics`, by kind:

- `transient`: 429, 5xx, 408/409 and connection failures. The SDK retries twice, then the record is retried in place. No alert of its own; a long outage shows as consumer lag.
- `config`: 401, 402, 403, 404. Alert `TriageModelConfigErrors`.
- `rejected`: 400, 413. Alert `TriageModelRejected`.

The stub model never produces these.

## The model credential, billing or name is refused

**Symptoms.** `TriageModelConfigErrors` fires. New cases get no recommendation. The agent logs `model call refused: check the model credential, billing and model name` (with the HTTP status, the error type and the request ID, never the key) and `model config error: backing off`. Nothing is stored for the case, and it is never dead-lettered or sent to manual triage: the case is fine, the setting is not.

**What the agent does.** It retries the same record in place after 1s, 2s, 4s, and so on up to 5 minutes, and starts again at 1s after any successful model call. Each attempt still makes one model call and reads the backoffice, which writes one `agent.request` audit row, so a stuck agent adds at most about 300 rows a day, not tens of thousands.

**Check.**

```
docker compose logs triage-agent --tail 50 | grep -i 'refused\|backing off'
curl -s localhost:8084/metrics | grep triage_model_errors_total
```

Status 401: the key is wrong or revoked. 402: billing or credit. 403: the key's workspace is not allowed to use the model. 404: `CLAUDE_MODEL` names a model that does not exist or is not available to the key.

**Fix.** Correct the key (see README.md, "Running the triage agent against a real model") or `CLAUDE_MODEL`, then restart only the agent, passing the key without printing it:

```
ANTHROPIC_API_KEY="$(security find-generic-password -a "$USER" -s casefile-anthropic-api-key -w)" TRIAGE_MODEL=claude docker compose up -d triage-agent
```

The consumer resumes from its committed offset and triages the cases that waited, oldest first. To go back to the stub instead, run `TRIAGE_MODEL=stub docker compose up -d triage-agent`.

## Requests the provider rejects

**Symptoms.** `TriageModelRejected` fires. The affected cases have a `needs_manual_triage` recommendation whose reasoning says the provider rejected the request, and an `agent.guardrail.manual_triage` audit entry with `cause: model_rejected` and the status. `triage_outcomes_total{outcome="model_rejected"}` counts them (they also count under `manual_triage`).

**Decide.** One case: its conversation was probably too large (413, or 400 `prompt is too long`); an analyst triages it by hand. Several cases, or every case: the request the adapter builds is broken (a bad parameter, a model that dropped a feature). Query the audit log for the status and request ID:

```
curl -s -H 'Authorization: Bearer dev-token-lead-1' 'localhost:8081/v1/audit/log?actor=triage-agent&limit=20' | grep model_rejected
```

**Fix.** A real bug needs a code change. Because the first recommendation for a case wins, the cases already sent to manual triage keep that recommendation; they are not retried automatically.
