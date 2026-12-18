# Runbook: triage agent model errors

The triage agent (`TRIAGE_MODEL=claude`) calls the Anthropic API. Failed calls are counted in `triage_model_errors_total{kind}` on `localhost:8084/metrics`, by kind:

- `transient`: 429, 5xx, 408/409 and connection failures. The SDK retries twice, then the record is retried in place, with a growing delay (below). Alert `TriageModelTransientErrors`, when they last 15 minutes.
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

## The provider keeps failing or rate limiting

**Symptoms.** `TriageModelTransientErrors` fires: every 10 minute window for the last 15 minutes holds a transient error. New cases get no recommendation. The agent logs `model call failed: backing off` with `kind=transient`, the HTTP status and the delay.

**What the agent does.** It retries the same record in place and stores nothing; no case is sent to manual triage or dead-lettered. A 429 backs off from the first failure (1s, 2s, 4s, up to 5 minutes), because a rate limit can be a spend cap that lasts days. Any other transient error (5xx, 408, 409, a connection failure) is retried at once for the first two failures, so a blip costs nothing, and from the third in a row it backs off the same way. Any successful model call resets the delay. Each attempt writes one `agent.request` audit row, so a stuck agent adds at most about 300 rows a day. The alert uses a window that always holds an attempt, not a rate, because at the 5 minute ceiling an outage makes only about two errors per 10 minutes.

**Check.**

```
docker compose logs triage-agent --tail 50 | grep -i 'backing off'
curl -s localhost:8084/metrics | grep triage_model_errors_total
```

The status in the log says which it is. 429: rate limit, or a spend cap on the workspace (look at the usage and limits page of the Anthropic console). 529 and 5xx: the provider is overloaded or down (check its status page); wait, nothing here is wrong. Status 0: the agent cannot reach the API (network, proxy, DNS).

**Fix.** An outage clears by itself and the agent catches up from its committed offset, oldest first. For a spend cap, raise it or wait for the period to reset. To stop spending on a stuck agent, or to carry on without a model, `TRIAGE_MODEL=stub docker compose up -d triage-agent` (the stub's recommendations are labelled with its name). Cases triaged by the stub keep that recommendation: the first recommendation for a case wins.

## Requests the provider rejects

**Symptoms.** `TriageModelRejected` fires. The affected cases have a `needs_manual_triage` recommendation whose reasoning says the provider rejected the request, and an `agent.guardrail.manual_triage` audit entry with `cause: model_rejected` and the status. `triage_outcomes_total{outcome="model_rejected"}` counts them (they also count under `manual_triage`).

**Decide.** One case: its conversation was probably too large (413, or 400 `prompt is too long`); an analyst triages it by hand. Several cases, or every case: the request the adapter builds is broken (a bad parameter, a model that dropped a feature). Query the audit log for the status and request ID:

```
curl -s -H 'Authorization: Bearer dev-token-lead-1' 'localhost:8081/v1/audit/log?actor=triage-agent&limit=20' | grep model_rejected
```

**Fix.** A real bug needs a code change. Because the first recommendation for a case wins, the cases already sent to manual triage keep that recommendation; they are not retried automatically.
