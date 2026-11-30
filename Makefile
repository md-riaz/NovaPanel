GO ?= go
GOFMT ?= gofmt
STATICCHECK ?= staticcheck
GOVULNCHECK ?= govulncheck
VERSION ?= dev

.PHONY: build test lint ci arch integration format-check systemd-verify package-maintenance packaging-test release-stage release-install
build:
	$(GO) build ./...
test:
	$(GO) test ./...
format-check:
	@test -z "$$($(GOFMT) -l cmd internal tools tests)" || { $(GOFMT) -l cmd internal tools tests; exit 1; }
lint: format-check
	$(GO) vet ./...
	$(STATICCHECK) ./...
arch:
	$(GO) test ./internal/rpc -run 'TestArchitecture|TestRegisteredVerbs' -count=1
	python3 tools/arch/backstop.py
release-stage:
	@test -n "$(OUT)" || { printf 'OUT staging directory is required\n'; exit 1; }
	mkdir -p "$(OUT)"
	$(GO) build -ldflags "-X novapanel/internal/version.Version=$(VERSION)" -o "$(OUT)/panel-agent" ./cmd/panel-agent
	$(GO) build -ldflags "-X novapanel/internal/version.Version=$(VERSION)" -o "$(OUT)/panel-web" ./cmd/panel-web
	$(GO) build -ldflags "-X novapanel/internal/version.Version=$(VERSION)" -o "$(OUT)/novapanelctl" ./cmd/novapanelctl
	$(MAKE) package-maintenance OUT="$(OUT)/maintenance.tar"
package-maintenance:
	python3 tools/package_maintenance.py "$(OUT)"
release-install:
	@test -n "$(OUT)" -a -n "$(VERSION)" || { printf 'OUT staging directory and VERSION are required\n'; exit 1; }
	sh packaging/install-release.sh "$(OUT)" "$(VERSION)"
packaging-test:
	$(GO) test ./tests/integration -run 'TestPackagingContracts|TestMaintenancePackage|TestReleaseStageIncludesMaintenance' -count=1
integration:
	NOVAPANEL_INTEGRATION=1 $(GO) test ./tests/integration -count=1 -v
systemd-verify:
	python3 tools/arch/systemd_verify.py
ci: build lint test arch
	python3 -m unittest discover -s tools -p test_phase4_wp_offline_lab.py -v
	$(GOVULNCHECK) ./...
	$(MAKE) systemd-verify
