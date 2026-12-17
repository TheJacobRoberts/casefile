## Running the triage agent against a real model (Claude)

By default the triage agent uses a deterministic stub model, with no API key and no network: that is what `make up`, `make demo`, `make kind-up`, `make verify` and CI all use. Tests and CI never call the Anthropic API.

To use Claude, give the triage agent an Anthropic API key and set `TRIAGE_MODEL=claude`. The key is read from the `ANTHROPIC_API_KEY` environment variable and goes to the triage-agent container only. It is never committed, never logged and never put in a metric.

Provide the key in one of two ways, and keep it out of the repository either way:

- From the macOS Keychain, so it never touches a file or your shell history (store it once with `security add-generic-password -a "$USER" -s casefile-anthropic-api-key -w`, which prompts for the value):

  ```
  ANTHROPIC_API_KEY="$(security find-generic-password -a "$USER" -s casefile-anthropic-api-key -w)" TRIAGE_MODEL=claude make up
  ```

- From a `.env` file next to `compose.yaml` (Compose reads it automatically). `.env` and `.env.*` are in `.gitignore` and `.dockerignore`:

  ```
  ANTHROPIC_API_KEY=...
  TRIAGE_MODEL=claude
  ```

If `TRIAGE_MODEL=claude` and the key is missing, the agent exits at startup and says which variable to set. Optional settings: `CLAUDE_MODEL` (default `claude-opus-5-5`), `CLAUDE_EFFORT` (default `medium`), `CLAUDE_FALLBACKS=off`. A real run costs a few cents per case: the model, token counts and estimated cost per case are on the triage agent's `/metrics` (`localhost:8084`) and in Grafana. Run `make down` afterwards so no container keeps the key. The kind deployment runs the stub only.

To measure the agent (verdict accuracy, schema-valid rate, invented evidence, tool calls and cost per case) over 25 golden cases, see [evals/README.md](evals/README.md): `make evals` runs them against the stub and recorded responses with no key, and is part of `make verify`.

## Running on AWS (optional)

Local is the default. To show the system on a real cloud for a few hours, [docs/aws-demo.md](docs/aws-demo.md) runs the Compose stack on one EC2 instance with Terraform, reached only through SSM port forwarding, with a budget alert and a teardown check. Nothing in `make verify` touches AWS.

## Licence

MIT. See [LICENSE](LICENSE).
