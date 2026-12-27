.PHONY: build up down logs ps clean db-reset dump help

# ── Default target ──────────────────────────────────────────────
.DEFAULT_GOAL := help

# ── Docker Compose ──────────────────────────────────────────────
VERSIONED := sh scripts/with-version.sh
COMPOSE := docker compose
PROFILE_BACKUP := --profile backup

# ── Build ───────────────────────────────────────────────────────
PREFIX ?= /usr/local
.PHONY: cli install-cli
cli: ## Build the Linux host CLI
	mkdir -p build
	$(VERSIONED) sh -ec 'cd apps/control-plane && CGO_ENABLED=0 go build -trimpath \
		-ldflags "-X portcullis/control-plane/internal/buildinfo.Version=$$PORTCULLIS_BUILD_VERSION -X portcullis/control-plane/internal/buildinfo.Revision=$$PORTCULLIS_BUILD_REVISION" \
		-o ../../build/portcullis ./cmd/portcullis'

install-cli: cli ## Install the host CLI under PREFIX/bin
	install -Dm755 build/portcullis "$(DESTDIR)$(PREFIX)/bin/portcullis"

build: ## Build all images (Caddy + control-plane + Backup)
	# migrate shares the control_plane image. Build that tag only once.
	$(VERSIONED) $(COMPOSE) $(PROFILE_BACKUP) build caddy control_plane backup

# ── Start / Stop ─────────────────────────────────────────────────
up: ## Start the stack (no backup sidecar)
	$(VERSIONED) $(COMPOSE) up -d

up-all: ## Start with backup sidecar
	$(VERSIONED) $(COMPOSE) $(PROFILE_BACKUP) up -d

down: ## Stop all containers
	$(COMPOSE) $(PROFILE_BACKUP) down

restart: down up ## Restart the stack

# ── Logs ─────────────────────────────────────────────────────────
logs: ## Tail all container logs
	$(COMPOSE) logs -f --tail=100

logs-caddy: ## Tail Caddy logs
	$(COMPOSE) logs -f caddy

logs-control-plane: ## Tail control-plane logs
	$(COMPOSE) logs -f control_plane

logs-db: ## Tail Postgres logs
	$(COMPOSE) logs -f portcullis_db

logs-backup: ## Tail backup logs
	$(COMPOSE) $(PROFILE_BACKUP) logs -f backup

# ── Status ───────────────────────────────────────────────────────
ps: ## Show container status and health
	$(COMPOSE) $(PROFILE_BACKUP) ps
	@echo ""
	@echo "Disk usage:"
	@du -sh data/ 2>/dev/null || echo "(no data/)"

# ── Database ─────────────────────────────────────────────────────
db-reset: ## Reset database (⚠️ destroys all data)
	@echo "⚠️  This will destroy ALL databases (manager + service DBs)."
	@read -p "Type 'yes' to confirm: " answer; \
	if [ "$$answer" != "yes" ]; then echo "Aborted."; exit 1; fi
	$(COMPOSE) down
	rm -rf data/pg_data
	$(COMPOSE) up -d

# ── Dump ─────────────────────────────────────────────────────────
dump: ## Point to the dashboard dump action (no CLI/API dump endpoint)
	@echo "On-demand dumps are session-authenticated dashboard actions."
	@echo "Open the dashboard, open the provisioned service, and use the"
	@echo "dump action; at most one dump per service per five minutes."

# ── Cleanup ──────────────────────────────────────────────────────
clean: ## Remove all containers, images, volumes, and data
	@echo "⚠️  This will destroy everything: containers, images, volumes, data/."
	@read -p "Type 'yes' to confirm: " answer; \
	if [ "$$answer" != "yes" ]; then echo "Aborted."; exit 1; fi
	$(COMPOSE) $(PROFILE_BACKUP) down -v --rmi all
	rm -rf data/
	@echo "✅ Clean."

# ── Help ─────────────────────────────────────────────────────────
help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-18s\033[0m %s\n", $$1, $$2}'
