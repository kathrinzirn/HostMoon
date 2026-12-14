# Internal build rules. Use the root Makefile to select modules.
SHELL := /bin/sh
DIST_DIR := dist
LDFLAGS := -s -w -X main.Version=$(VERSION)
AGENTS := hostmoon-agent-linux-amd64 hostmoon-agent-linux-arm64 hostmoon-agent-darwin-amd64 hostmoon-agent-darwin-arm64
SERVERS := hostmoon-server hostmoon-server-linux-amd64 hostmoon-server-linux-arm64
SHA256 := $(shell if command -v sha256sum >/dev/null 2>&1; then echo sha256sum; else echo shasum -a 256; fi)
NPM_CI := npm ci --registry=https://registry.npmjs.org/ --no-audit --no-fund
EXTRA_TARGETS :=
EXTRA_FILES :=
LICENSE_FILES := $(if $(wildcard LICENSE NOTICE),LICENSE NOTICE)

.PHONY: web agents server check release

web:
	cd web && $(NPM_CI) && npm run build
	@test -s internal/server/webembed/dist/index.html || { echo "Web build is incomplete"; exit 1; }

agents:
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux  GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/hostmoon-agent-linux-amd64  ./cmd/hostmoon-agent
	CGO_ENABLED=0 GOOS=linux  GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/hostmoon-agent-linux-arm64  ./cmd/hostmoon-agent
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/hostmoon-agent-darwin-amd64 ./cmd/hostmoon-agent
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/hostmoon-agent-darwin-arm64 ./cmd/hostmoon-agent
	@cd $(DIST_DIR) && $(SHA256) $(AGENTS) > SHA256SUMS
	@cd $(DIST_DIR) && { printf '%s\n%s\n' "$(VERSION)" "$(AGENT_MODULES)"; $(SHA256) SHA256SUMS | cut -d' ' -f1; } > AGENT_MODULES


server: web $(EXTRA_TARGETS)
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/hostmoon-server ./cmd/hostmoon-server
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/hostmoon-server-linux-amd64 ./cmd/hostmoon-server
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/hostmoon-server-linux-arm64 ./cmd/hostmoon-server


check: web $(EXTRA_TARGETS)
	go mod verify
	go vet ./...
	go build ./...

release: agents server
	go mod verify
	node deploy/notices/generate.mjs "$(DIST_DIR)"
ifneq ($(LICENSE_FILES),)
	cp $(LICENSE_FILES) "$(DIST_DIR)/"
endif
	@{ printf 'HostMoon %s\n%s\n' "$(VERSION)" "$(REVISION)"; go version; node --version; npm --version; \
	   printf 'server_modules=%s\nagent_modules=%s\n' "$(SERVER_MODULES)" "$(AGENT_MODULES)"; } > $(DIST_DIR)/BUILD.txt
	@cd $(DIST_DIR) && $(SHA256) $(AGENTS) $(SERVERS) $(EXTRA_FILES) $(LICENSE_FILES) AGENT_MODULES SHA256SUMS THIRD-PARTY-NOTICES.txt BUILD.txt > FILES.sha256 && $(SHA256) -c FILES.sha256
