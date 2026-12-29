BINARY  := imvault
# Release CI pins GoReleaser v2.18.2; without a local install, run that release.
GORELEASER ?= $(or $(shell command -v goreleaser 2>/dev/null),go run github.com/goreleaser/goreleaser/v2@v2.18.2)
PKG     := ./cmd/imvault
GOFLAGS ?=

# Local run knobs. Override on the command line, e.g. `make run PORT=9000`.
PORT     ?= 8080
DATA_DIR ?= ./data
ADDR     ?= :$(PORT)

# Install knobs. `make install DESTDIR=/tmp/stage PREFIX=/usr` stages a package.
PREFIX     ?= /usr/local
DESTDIR    ?=
SYSCONFDIR ?= /etc
UNITDIR    ?= $(SYSCONFDIR)/systemd/system
LOGROTATEDIR ?= $(SYSCONFDIR)/logrotate.d

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.1.0)
DIST    := dist
# What goes into a release tarball, in the layout `make install` expects.
DIST_FILES := cmd internal docs go.mod go.sum Makefile README.md LICENSE \
	contrib scripts Dockerfile docker-compose.yml .dockerignore

.DEFAULT_GOAL := help
.PHONY: help all build run demo test test-race test-js check check-fmt check-js check-complexity vet fmt tidy \
	install install-systemd install-openrc install-logrotate dist clean clean-demo docker \
	compose-up compose-down test-browser

.PHONY: release-check release-snapshot test-proxies
.PHONY: test-invitation-mutations test-web-mutations test-settings-mutations test-mutations
.PHONY: test-library-mutations test-scale

# Resolve the mutation engine from the pinned Comfylib module.
MUTATE := GOWORK=off python3 scripts/comfy.py mutate

# Every table test-mutations covers, for CI to spread over parallel jobs.
MUTATION_TABLES := $(addprefix scripts/mutations/,web.json viewer.json library.json settings.json audit.json invitation.json sandbox.json setup.json)
MUTATION_SHARD ?= 0/1

.PHONY: test-mutation-shard
test-mutation-shard: ## Run shard MUTATION_SHARD=I/N of the entries test-mutations runs
	$(MUTATE) --shard "$(MUTATION_SHARD)" $(MUTATION_TABLES)

test-web-mutations: ## Check the web regression tests against deliberate security regressions
	$(MUTATE) scripts/mutations/web.json scripts/mutations/viewer.json

test-library-mutations: ## Check trash, bulk organization and capture-date regression tests
	$(MUTATE) scripts/mutations/library.json

test-invitation-mutations: ## Check invitation tests against deliberate permission regressions
	$(MUTATE) scripts/mutations/invitation.json

test-settings-mutations: ## Check configuration, mail, rate-limit, key and service-account regressions
	$(MUTATE) scripts/mutations/settings.json scripts/mutations/audit.json

test-mutations: test-setup-mutations test-sandbox-mutations test-invitation-mutations test-web-mutations test-settings-mutations test-library-mutations ## Run every mutation table

test-proxies: ## Test nginx and Apache TLS proxy examples (needs both servers)
	go test $(GOFLAGS) -tags=proxyintegration -count=1 -timeout=60s ./contrib/proxy

# Release builds and the mutation harness must resolve go.mod alone, never a
# developer's go.work pointing at local checkouts.
release-check: test-suite-assets test-containers ## Validate the release configuration
	GOWORK=off $(GORELEASER) check

release-snapshot: release-check ## Build local binary archives and Debian packages without publishing
	GOWORK=off $(GORELEASER) release --snapshot --clean --skip=publish

help: ## Show the available targets
	@printf '\nimvault\n\n'
	@grep -hE '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) \
		| sort \
		| awk 'BEGIN {FS = ":.*## "} {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'
	@printf '\nNew here? `make demo` boots a throwaway instance seeded with sample images.\n\n'

all: check build ## Format, vet, test and build

build: ## Build the server into bin/imvault
	go build $(GOFLAGS) -ldflags "-X main.version=$(VERSION)" -o bin/$(BINARY) $(PKG)

run: ## Run on :8080 using ./data (override PORT=, DATA_DIR=)
	IMVAULT_ADDR=$(ADDR) IMVAULT_DATA_DIR=$(DATA_DIR) go run $(GOFLAGS) $(PKG)

.PHONY: test-demo
test-demo: ## Run the local demo through provisioning and shared album creation
	python3 scripts/test_demo.py

demo: ## Boot a throwaway instance seeded with a representative one
	@./scripts/demo.sh

test: ## Run the Go test suite
	go test $(GOFLAGS) ./...

test-scale: ## Seed a 50,000-file library and check page query plans and timings (slow)
	go test $(GOFLAGS) -tags scale -run TestScaleLibraryPages -count=1 -timeout 30m -v ./internal/web

# RACE_SHARD=I/N runs every Nth race test, starting at test I; CI spreads
# shards 0 to N-1 over parallel jobs.
RACE_SHARD ?= 0/1
test-race: ## Run the Go test suite under the race detector
	GOWORK=off python3 scripts/comfy.py race --shard "$(RACE_SHARD)"

test-browser: ## Drive a real browser against a throwaway instance (needs node + chromium)
	@if command -v node >/dev/null 2>&1; then \
		node scripts/browser-check.mjs; \
	else echo "node is not installed; skipping the browser checks"; fi

test-js: ## Run the JavaScript tests (needs node)
	@if command -v node >/dev/null 2>&1; then \
		node --test internal/web/static/js/*.test.js; \
	else echo "node is not installed; skipping the JavaScript tests"; fi

vet: ## Run go vet
	go vet ./...

fmt: ## Format all Go source in place
	gofmt -w .

tidy: ## Tidy go.mod and go.sum
	go mod tidy

check-js: ## Check the JavaScript syntax (needs node)
	@if command -v node >/dev/null 2>&1; then \
		for f in internal/web/static/js/app.js internal/web/static/js/upload-queue.js internal/web/static/js/slideshow.js internal/web/static/js/viewer.js internal/web/static/js/*.test.js scripts/*.mjs; do \
			node --check "$$f" || exit $$?; \
			echo "  $$f: OK"; \
		done; \
	else echo "node is not installed; skipping"; fi

check-fmt: ## Verify Go formatting without changing files
	@files=$$(gofmt -l .) || exit $$?; \
		if [ -n "$$files" ]; then printf 'Run make fmt:\n%s\n' "$$files"; exit 1; fi

check-complexity: ## Keep production Go functions at cyclomatic complexity 15 or below
	go run github.com/fzipp/gocyclo/cmd/gocyclo@v0.6.0 -over 15 -ignore '_test\.go$$' cmd internal contrib

# The checks are independent, so check runs them CHECK_JOBS at a time and
# prints each one's output whole when it finishes. CHECK_JOBS=1 runs them in turn.
CHECK_JOBS ?= 4
CHECK_STEPS := test-config test-docs test-design-mutations test-cli check-fmt vet test check-js test-js check-complexity release-check

check: ## What CI should run
	@$(MAKE) --no-print-directory -j$(CHECK_JOBS) --output-sync=target $(CHECK_STEPS)

# --- installing on a server -------------------------------------------------

install: build ## Install the binary under $(PREFIX)/bin
	install -d "$(DESTDIR)$(PREFIX)/bin"
	install -m755 bin/$(BINARY) "$(DESTDIR)$(PREFIX)/bin/$(BINARY)"
	@printf '\nInstalled to %s%s/bin/%s\n' "$(DESTDIR)" "$(PREFIX)" "$(BINARY)"
	@if [ -z "$(DESTDIR)" ]; then sh scripts/check-video-tools.sh; fi

install-systemd: ## Install the systemd unit and its environment file
	install -d "$(DESTDIR)$(UNITDIR)" "$(DESTDIR)$(SYSCONFDIR)/imvault"
	sed 's|/usr/local/bin/imvault|$(PREFIX)/bin/imvault|' contrib/systemd/imvault.service \
		> "$(DESTDIR)$(UNITDIR)/imvault.service"
	chmod 644 "$(DESTDIR)$(UNITDIR)/imvault.service"
	sed 's|/usr/local/bin/imvault|$(PREFIX)/bin/imvault|' contrib/systemd/imvault-backup.service > "$(DESTDIR)$(UNITDIR)/imvault-backup.service"
	chmod 644 "$(DESTDIR)$(UNITDIR)/imvault-backup.service"
	install -m644 contrib/systemd/imvault-backup.timer "$(DESTDIR)$(UNITDIR)/imvault-backup.timer"
	@if [ -e "$(DESTDIR)$(SYSCONFDIR)/imvault/imvault.env" ] || [ -L "$(DESTDIR)$(SYSCONFDIR)/imvault/imvault.env" ]; then \
		echo "  keeping the existing $(DESTDIR)$(SYSCONFDIR)/imvault/imvault.env"; \
	else \
		install -m640 contrib/systemd/imvault.env "$(DESTDIR)$(SYSCONFDIR)/imvault/imvault.env"; \
	fi
	@printf '\nNext:\n'
	@printf '  useradd --system --home-dir /var/lib/imvault --shell /usr/sbin/nologin imvault\n'
	@printf '  %s\n' "$${EDITOR:-vi} $(SYSCONFDIR)/imvault/imvault.env"
	@printf '  systemctl daemon-reload && systemctl enable --now imvault\n'

install-logrotate: ## Install log rotation for the OpenRC log, preserving local settings
	install -d "$(DESTDIR)$(LOGROTATEDIR)"
	@if [ -e "$(DESTDIR)$(LOGROTATEDIR)/imvault" ] || [ -L "$(DESTDIR)$(LOGROTATEDIR)/imvault" ]; then \
		echo "  keeping the existing $(DESTDIR)$(LOGROTATEDIR)/imvault"; \
	else \
		install -m644 contrib/logrotate/imvault "$(DESTDIR)$(LOGROTATEDIR)/imvault"; \
	fi
	@if [ -z "$(DESTDIR)" ]; then \
		if ! command -v logrotate >/dev/null 2>&1; then \
			printf '\nWarning: logrotate is missing. On Gentoo: emerge --ask app-admin/logrotate\n'; \
		fi; \
		printf 'Ensure logrotate runs regularly via cron or a timer. See docs/operations.md.\n'; \
	fi

install-openrc: install-logrotate ## Install the OpenRC service and log rotation (Alpine, Gentoo)
	install -Dm755 contrib/openrc/imvault "$(DESTDIR)/etc/init.d/imvault"
	@if [ -e "$(DESTDIR)/etc/conf.d/imvault" ] || [ -L "$(DESTDIR)/etc/conf.d/imvault" ]; then \
		echo "  keeping the existing $(DESTDIR)/etc/conf.d/imvault"; \
	else \
		install -Dm600 contrib/openrc/imvault.confd "$(DESTDIR)/etc/conf.d/imvault"; \
	fi
	@if [ ! -L "$(DESTDIR)/etc/conf.d/imvault" ]; then chmod 600 "$(DESTDIR)/etc/conf.d/imvault"; fi
	@printf '\nNext:\n'
	@printf '  adduser -S -D -H -h /var/lib/imvault -s /sbin/nologin imvault   # Alpine\n'
	@printf '  useradd --system --home-dir /var/lib/imvault -s /sbin/nologin imvault  # Gentoo\n'
	@printf '  rc-update add imvault default && rc-service imvault start\n'
# The init script looks in /usr/bin, which is where a package puts it. An
# install that lands anywhere else needs to say so, or the service starts and
# immediately stops with nothing but "command not found" in the log.
	@if [ "$(PREFIX)" != "/usr" ]; then \
		printf '\n  The service looks for the binary at /usr/bin/%s, but this\n' "$(BINARY)"; \
		printf '  installed it under %s/bin. Either reinstall with PREFIX=/usr,\n' "$(PREFIX)"; \
		printf '  or set IMVAULT_BIN=%s/bin/%s in /etc/conf.d/imvault.\n' "$(PREFIX)" "$(BINARY)"; \
	fi

dist: ## Build a release tarball in dist/
	@rm -rf "$(DIST)/$(BINARY)-$(VERSION)"
	@mkdir -p "$(DIST)/$(BINARY)-$(VERSION)"
	@tar -c $(DIST_FILES) | tar -x -C "$(DIST)/$(BINARY)-$(VERSION)"
	@tar -czf "$(DIST)/$(BINARY)-$(VERSION).tar.gz" -C "$(DIST)" "$(BINARY)-$(VERSION)"
	@rm -rf "$(DIST)/$(BINARY)-$(VERSION)"
	@printf 'Wrote %s/%s-%s.tar.gz\n' "$(DIST)" "$(BINARY)" "$(VERSION)"

# --- containers and housekeeping --------------------------------------------

docker: ## Build the container image
	docker build -t $(BINARY) .

compose-up: ## Start the compose stack in the background
	docker compose -f docker-compose.yml -f docker-compose.build.yml up --build -d

compose-down: ## Stop the compose stack
	docker compose down

clean: ## Remove build output
	rm -rf bin dist

clean-demo: ## Remove the demo data directory
	rm -rf ./demo-data

.PHONY: test-sandbox test-sandbox-mutations
test-sandbox: ## Require real Bubblewrap boundary and lifecycle tests (Linux)
	COMFYWARE_SANDBOX_TEST=1 go test $(GOFLAGS) -race -count=1 ./internal/media ./internal/web ./cmd/imvault -run 'Sandbox|Real|MediaArgument'

test-sandbox-mutations: ## Verify sandbox regressions reject deliberate defects (needs bwrap)
	$(MUTATE) scripts/mutations/sandbox.json

.PHONY: install-backup-cron
install-backup-cron: ## Install the optional daily backup cron job (prepare the backup directory first)
	install -d "$(DESTDIR)$(SYSCONFDIR)/cron.d"
	@if [ -e "$(DESTDIR)$(SYSCONFDIR)/cron.d/imvault-backup" ] || [ -L "$(DESTDIR)$(SYSCONFDIR)/cron.d/imvault-backup" ]; then \
		echo "  keeping the existing backup cron job"; \
	else \
		sed 's|/usr/bin/imvault|$(PREFIX)/bin/imvault|' contrib/cron/imvault-backup > "$(DESTDIR)$(SYSCONFDIR)/cron.d/imvault-backup" || exit 1; \
		chmod 644 "$(DESTDIR)$(SYSCONFDIR)/cron.d/imvault-backup"; \
	fi

.PHONY: test-cli
test-cli: build ## Check hidden password prompts through an actual terminal
	python3 "$$(go list -m -f '{{.Dir}}' github.com/airencracken/comfylib)/tools/check_password_cli.py" --binary bin/imvault --command create-owner --data-env IMVAULT_DATA_DIR --prompt "Password: " --confirmation "Confirm password: "
	python3 "$$(go list -m -f '{{.Dir}}' github.com/airencracken/comfylib)/tools/check_setup.py" --binary bin/imvault --app imvault

.PHONY: test-containers test-container-lifecycle
test-containers: ## Check container release, schema, mutation and publication contracts
	python3 scripts/comfy.py test-containers

test-container-lifecycle: ## Exercise a local image (build it first; needs Docker)
	python3 scripts/comfy.py container-lifecycle --image imvault:local --version "$(VERSION)" --upgrade

.PHONY: test-container-registry
test-container-registry: ## Exercise real multi-platform publication in an isolated local registry
	python3 scripts/comfy.py container-registry

.PHONY: test-design-mutations
test-design-mutations: ## Verify invitation design regressions reject deliberate defects
	GOWORK=off go mod download
	GOWORK=off python3 scripts/comfy.py mutate scripts/mutations/design.json

.PHONY: test-setup-mutations
test-setup-mutations: ## Check atomic browser owner provisioning
	$(MUTATE) scripts/mutations/setup.json

.PHONY: test-docs
test-docs: ## Check the README and release notes agree with VERSION
	python3 scripts/comfy.py check-docs

.PHONY: test-config
test-config:
	python3 scripts/comfy.py service-config

.PHONY: test-suite-assets
test-suite-assets: ## Verify shared module integration and deployment contracts
	python3 scripts/comfy.py check
	python3 scripts/comfy.py suite-deployment
	python3 scripts/comfy.py release-dispatch

.PHONY: release-preflight test-metrics-browser
release-preflight:
	python3 scripts/comfy.py release-plan --require-clean --cold-cache --output .release/plan.json

test-metrics-browser:
	python3 scripts/comfy.py metrics-browser
