# Run "make" or "make help" to see what is here.
SHELL := /bin/bash
.DEFAULT_GOAL := help

# Settings of the lab. Override them on the command line: make dev FLEET=200
PORT     ?= 8080# Web interface and API.
BIND     ?= 127.0.0.1# Use 0.0.0.0 to open the lab from other machines.
PASSWORD ?= explorethelab# For the users admin and viewer.
PREFIXES ?= 3000# Size of the simulated global table.
FLEET    ?= 24# Routers in addition to the seven that always exist.
VPNS     ?= 40# Customer VPNs.
CHURN    ?= 2# Destinations that change per second.
SETTLE   ?= 3m# Quiet time before the first staged incident.
INCIDENTS ?= 1m# Time between incidents, 0 for none.
METRICS_PORT ?= 9100
BGP_PORT ?= 179# Where a router of your own reaches the collector edge-1.
BMP_PORT ?= 11019# The same, for BMP.
export PORT BIND PASSWORD PREFIXES FLEET VPNS CHURN SETTLE INCIDENTS METRICS_PORT BGP_PORT BMP_PORT

COMPOSE := docker compose -f deploy/dev/compose.yaml
API     := http://127.0.0.1:$(PORT)
S       ?=

.PHONY: help
help: ## Show this help
	@awk 'BEGIN { FS = ":.*## " } \
	  /^##@ / { printf "\n%s\n", substr($$0, 5) } \
	  /^[a-z-]+:.*## / { printf "  %-14s %s\n", $$1, $$2 }' $(firstword $(MAKEFILE_LIST))
	@printf '\nSettings of the lab, with their defaults:\n'
	@awk 'match($$0, /^[A-Z]+ *\?= .*#/) { split($$0, a, / *\?= /); split(a[2], b, "#"); printf "  %-14s %-16s %s\n", a[1], b[1], b[2] }' $(firstword $(MAKEFILE_LIST))
	@printf '\nExample: make dev FLEET=200 VPNS=500\n'

##@ Lab: databases, server, two collectors and simulated routers, in containers

.PHONY: dev
dev: ## Build and start the lab, or apply changes to a running one
	@$(MAKE) --no-print-directory images
	$(COMPOSE) up -d --wait server
	@for u in "admin admin" "viewer viewer" "simulator operator"; do printf '%s\n' "$$PASSWORD" | $(COMPOSE) exec -T server /bgpx-server user create $$u || exit 1; done
	$(COMPOSE) up -d
	@printf '\nOpen %s and sign in as admin or viewer with the password "%s".\n' "$(API)" "$$PASSWORD"
	@printf 'Routers need about a minute to send their tables. "make check-lab" shows the progress.\n'

.PHONY: down
down: ## Stop the lab and keep its data
	$(COMPOSE) down

.PHONY: clean
clean: ## Stop the lab and delete its data and images
	$(COMPOSE) down -v --rmi local
	-docker image rm bgpx-server:dev bgpx-collector:dev bgpx-sim:dev 2>/dev/null

.PHONY: status
status: ## Show the containers of the lab
	$(COMPOSE) ps

.PHONY: logs
logs: ## Follow the logs, of one service with S=server
	$(COMPOSE) logs -f --tail=100 $(S)

.PHONY: check-lab
check-lab: ## Show sessions, routes and anomalies as Prometheus sees them
	@curl -fsS http://127.0.0.1:$(METRICS_PORT)/metrics | grep -E '^bgpx_(sessions|routes|collectors|vrfs|open_anomalies|dependency_up|history_(events|bytes))'

##@ Break the lab, to see how it copes

.PHONY: pause
pause: ## Freeze one service, as if it hung: make pause S=clickhouse
	@test -n "$(S)" || { echo 'Name a service: make pause S=clickhouse' >&2; exit 2; }
	$(COMPOSE) pause $(S)

.PHONY: unpause
unpause: ## Let a frozen service go on: make unpause S=clickhouse
	@test -n "$(S)" || { echo 'Name a service: make unpause S=clickhouse' >&2; exit 2; }
	$(COMPOSE) unpause $(S)

.PHONY: flap
flap: ## Reset every router session at once
	$(COMPOSE) restart -t 1 routers

##@ Development

.PHONY: web
web: ## Serve the web interface with hot reload, against the lab
	docker run --rm -it --network host -u "$$(id -u):$$(id -g)" -v "$(CURDIR):/repo" -w /repo/web -e HOME=/tmp \
	  -e BGPX_API=$(API) node:24-bookworm-slim npx vite --host 127.0.0.1

.PHONY: generate
generate: ## Regenerate the API description and the web client
	go run ./cmd/bgpx-server openapi > web/openapi.yaml
	scripts/node npm run gen

.PHONY: lint
lint: ## Run every linter and type checker
	golangci-lint run ./...
	scripts/schema-frozen
	scripts/node npx tsc --noEmit
	scripts/node npm run lint

.PHONY: test
test: test-go test-web ## Run every test, with the coverage limits

.PHONY: test-go
test-go: ## Run the Go tests against real databases
	scripts/test

.PHONY: test-web
test-web: ## Run the web tests
	scripts/node npm test

.PHONY: chart-test
chart-test: ## Install the Helm chart in a throwaway cluster (kind) and look up a route
	scripts/chart-test

.PHONY: compose-test
compose-test: ## Set up deploy/compose in a throwaway folder and sign in
	scripts/compose-test

.PHONY: test-clean
test-clean: ## Remove the databases that the Go tests use
	scripts/devdb down

.PHONY: images
images: ## Build the container images only
	@# One after the other. Building them together has crashed Docker 29.
	@for s in setup server collector-1; do $(COMPOSE) build $$s || exit 1; done
