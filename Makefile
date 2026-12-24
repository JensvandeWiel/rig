# The dev shell in flake.nix sets RIG_DEV_SHELL. Outside it every tool runs
# through `nix develop`, so make, git hooks and agents all use the same versions.
ifeq ($(RIG_DEV_SHELL),)
RUN := nix develop "$(CURDIR)" --command
endif

MODULE := github.com/JensvandeWiel/rig

.PHONY: setup format format-check lint verify-config nilaway test vuln check

setup:
	git config core.hooksPath .githooks

format:
	$(RUN) golangci-lint fmt

format-check:
	$(RUN) golangci-lint fmt --diff

lint:
	$(RUN) golangci-lint run

# Needs the network: it fetches the schema of the config.
verify-config:
	$(RUN) golangci-lint config verify

nilaway:
	$(RUN) nilaway -include-pkgs=$(MODULE) ./...

# The race detector needs cgo. The binary itself is built without it.
test:
	$(RUN) env CGO_ENABLED=1 go test -race ./...

vuln:
	$(RUN) govulncheck ./...
	$(RUN) trivy fs --scanners vuln --exit-code 1 --no-progress .

check: format-check lint nilaway test
