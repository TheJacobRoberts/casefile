.DEFAULT_GOAL := help
.PHONY: help up down demo seed-card-testing seed-shared-device-ring seed-velocity-burst seed-background load load-check evals evals-live generate generate-check lint test web-install web-dev web-test web-typecheck web-build a11y screenshots mutate mutate-web secrets-scan kind-up kind-down kind-demo k8s-validate tf-fmt tf-validate tf-lint aws-bundle tf-plan tf-apply tf-destroy verify

help: ## List targets
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "%-16s %s\n", $$1, $$2}'

up: ## Start the full stack with Docker Compose (refuses if another checkout's stack is running)
	bash scripts/stack-guard.sh up
	docker compose up --build --detach --wait

down: ## Stop the Compose stack and remove its volumes (refuses if another checkout owns it)
	bash scripts/stack-guard.sh down
	docker compose down --volumes --remove-orphans

demo: ## Start the stack, play the card-testing story and the other scenarios, and print what to look at
	bash scripts/demo.sh

seed-card-testing: ## Replay the card-testing scenario against the Compose stack (make up first)
	go run ./cmd/seed -scenario card-testing

seed-shared-device-ring: ## Replay the shared-device-ring scenario against the Compose stack (make up first)
	go run ./cmd/seed -scenario shared-device-ring

seed-velocity-burst: ## Replay the velocity-burst scenario against the Compose stack (make up first)
	go run ./cmd/seed -scenario velocity-burst

seed-background: ## Send 30s of synthetic background traffic to the Compose stack (make up first)
	go run ./cmd/seed -duration 30s

K6_IMAGE ?= grafana/k6:1.5.0
COMPOSE_NETWORK ?= casefile_default
# Settings are passed to the script (load/ingest.js documents them); RATE with
# DURATION is shorthand for one step. Unset ones use the script's defaults.
K6_ENV := $(foreach v,RATES STEP RAMP SLO_P99_MS MAX_ERR_RATE ABORT ACCOUNTS SUSPECT_FRAC SUSPECT_POOL SUSPECT_DEVICES PRE_VUS MAX_VUS,$(if $($(v)),-e $(v)=$($(v))))
ifdef RATE
K6_ENV += -e RATES=$(RATE)
endif
ifdef DURATION
K6_ENV += -e STEP=$(DURATION)
endif

load: ## Load-test ingest with k6 in Docker on the Compose network; RATES=100,200 STEP=60 (or RATE=500 DURATION=120); summary in load/results (make up first, not part of verify)
	mkdir -p load/results
	docker run --rm --user "$$(id -u):$$(id -g)" --network $(COMPOSE_NETWORK) -v "$(CURDIR)/load:/load:ro" -v "$(CURDIR)/load/results:/results" $(K6_ENV) $(K6_IMAGE) run --quiet /load/ingest.js

load-check: ## Syntax-check the k6 script with k6 inspect (needs Docker, not part of verify)
	docker run --rm -v "$(CURDIR)/load:/load:ro" $(K6_IMAGE) inspect /load/ingest.js > /dev/null

evals: ## Run the triage agent evals against the stub (all cases) and the recordings; no network, no key, no Docker (part of verify)
	go run ./cmd/evals -model stub -report none
	go run ./cmd/evals -model recorded -report none

# Spends real money (about $0.70 for the 15 default cases) and rewrites evals/recordings.
# The key comes from the macOS Keychain inside $(...) and is never printed.
evals-live: ## Run the evals against the real Claude model and refresh the recordings (needs the Keychain key; see evals/README.md)
	ANTHROPIC_API_KEY="$$(security find-generic-password -a "$$USER" -s casefile-anthropic-api-key -w)" go run ./cmd/evals -model claude -record -max-cases 15

generate: ## Regenerate protobuf code with buf and query code with sqlc
	go tool -modfile=go.tool.mod buf format --write
	go tool -modfile=go.tool.mod buf generate
	cd internal/platform/db && go tool -modfile=../../../go.tool.mod sqlc generate

generate-check: ## Fail if protobuf or sqlc code is stale, or the proto files are not formatted
	bash scripts/generate-check.sh

lint: ## Run golangci-lint
	go tool -modfile=go.tool.mod golangci-lint run ./...

test: ## Run all Go tests, including testcontainers integration tests (needs Docker)
	go test -race -count=1 -p 2 ./...

web-install: ## Install web dependencies from package-lock.json (npm ci)
	cd web && npm ci

# verify and the other web targets install first if node_modules is missing, so
# Go-only workflows never need Node and a fresh checkout still works.
web/node_modules/.package-lock.json: web/package-lock.json
	cd web && npm ci

web-dev: web/node_modules/.package-lock.json ## Run the analyst UI dev server on localhost:5173, proxying /v1 to the Compose backoffice (make up first)
	cd web && npm run dev

web-typecheck: web/node_modules/.package-lock.json ## Typecheck the analyst UI
	cd web && npm run typecheck

web-test: web/node_modules/.package-lock.json ## Run the analyst UI tests (Vitest)
	cd web && npm test

web-build: web/node_modules/.package-lock.json ## Typecheck and build the analyst UI into web/dist
	cd web && npm run build

mutate: ## Mutation-test Go code with gremlins: PKG=./internal/platform/authz (several allowed), DIFF=HEAD for uncommitted lines only, WORKERS=2; slow on Docker-backed packages; not part of verify
	go tool -modfile=go.tool.mod gremlins unleash $(or $(PKG),./...) --workers $(or $(WORKERS),2) $(if $(DIFF),--diff $(DIFF)) -E '^gen/' -E '/sqlc/' -S lct --output-diff-statuses l

GITLEAKS_IMAGE := zricethezav/gitleaks:v8.30.1

secrets-scan: ## Scan every branch's git history for secrets with gitleaks (Docker; config in .gitleaks.toml; not part of verify)
	docker run --rm -v "$(CURDIR):/repo:ro" -e GIT_CONFIG_COUNT=1 -e GIT_CONFIG_KEY_0=safe.directory -e GIT_CONFIG_VALUE_0='*' $(GITLEAKS_IMAGE) git /repo --config /repo/.gitleaks.toml --log-opts="--all" --redact --no-banner -v

mutate-web: web/node_modules/.package-lock.json ## Mutation-test the analyst UI with Stryker, changed lines only: DIFF=HEAD (default) or another revision, FILES="src/Queue.tsx ..." for whole files; survivors are untested behaviour; not part of verify
	bash scripts/mutate-web.sh

a11y: web-build ## axe-core scan of every UI screen in both themes, plus reflow checks, in the pinned Playwright image against a mocked backoffice (Docker; no stack needed; not part of verify)
	bash scripts/a11y.sh

screenshots: web-build ## PNGs of the UI (light and dark), Grafana and the README diagram in screenshots/ (needs a running, seeded stack: make demo; not part of verify)
	bash scripts/screenshots.sh

kind-up: ## Create the kind cluster (if missing), build and load the images, deploy everything and wait (needs Docker, kubectl)
	bash scripts/kind-up.sh

kind-down: ## Delete the kind cluster
	go tool -modfile=go.tool.mod kind delete cluster --name casefile

kind-demo: ## The demo (make demo) against the kind cluster; runs kind-up first
	bash scripts/demo.sh kind

k8s-validate: ## Render the Kustomize manifests and validate them with kubeconform (no cluster, no kubectl)
	bash scripts/k8s-validate.sh

tf-fmt: ## Format the Terraform in deploy/terraform (pinned image in Docker, no AWS calls)
	bash scripts/terraform.sh fmt -recursive

tf-validate: ## Terraform fmt check, init -backend=false, validate and tflint (Docker; no AWS calls, downloads providers on first use; not part of verify, CI runs it)
	bash scripts/terraform.sh fmt -check -diff -recursive
	bash scripts/terraform.sh init -backend=false -input=false
	bash scripts/terraform.sh validate
	$(MAKE) tf-lint

tf-lint: ## tflint with the AWS ruleset (Docker; downloads the ruleset plugin from GitHub on first use)
	bash scripts/terraform.sh --tflint --init
	bash scripts/terraform.sh --tflint

aws-bundle: ## Write the source tarball (committed HEAD only) that the AWS instance builds from
	@git cat-file -e HEAD:deploy/aws/compose.aws.yaml 2>/dev/null || { echo "aws-bundle: commit deploy/aws first; the bundle is built from git HEAD" >&2; exit 1; }
	@[ -z "$$(git status --porcelain)" ] || echo "aws-bundle: warning: uncommitted changes are NOT in the bundle (it is git HEAD)" >&2
	mkdir -p deploy/terraform/build
	git archive --format=tar.gz --output=deploy/terraform/build/casefile-src.tar.gz HEAD

tf-plan: aws-bundle ## AWS: terraform plan (uses YOUR credentials from AWS_* env vars; see docs/aws-demo.md)
	bash scripts/terraform.sh init -input=false
	bash scripts/terraform.sh plan

tf-apply: aws-bundle ## AWS: terraform apply, creates billable resources (see docs/aws-demo.md)
	bash scripts/terraform.sh init -input=false
	bash scripts/terraform.sh apply

tf-destroy: ## AWS: terraform destroy, removes everything it created (see docs/aws-demo.md)
	bash scripts/terraform.sh destroy

verify: generate-check lint test k8s-validate web-typecheck web-test evals ## generate-check + lint + test + manifest validation + web typecheck and tests + agent evals (stub and recordings)
