BIN     := router
PREFIX  ?= $(HOME)/.local

.PHONY: build install check update eval

build:
	go build -o $(BIN) ./cmd/router

# Symlinks to the build in this checkout, so a rebuild updates the installed command.
install: build
	mkdir -p $(PREFIX)/bin
	ln -sf $(CURDIR)/$(BIN) $(PREFIX)/bin/$(BIN)

check:
	go vet ./... && test -z "$$(gofmt -l .)" && go test ./...

# Print a paste-ready prompt for Claude to refresh the benchmark table in REFERENCES.md.
# LLM-assisted on purpose: the leaderboards are JS-rendered with no stable data API, so an interactive Claude (WebFetch + Edit) does the fetch and rewrites only the marked block.
# Header goes to stderr so a plain `make update | pbcopy` copies just the prompt.
update:
	@echo "Paste into Claude (interactive, opened in this repo). Copy just the prompt with: make update | pbcopy" >&2
	@cat scripts/update-benchmarks.md

# Measurement harness (eval/README.md). SPENDS REAL MONEY through the real claude CLI,
# so it is opt-in and deliberately NOT part of `check`: pass -run inside ARGS to execute.
#   make eval ARGS='-mode triage -workload router-12 -arms shipped,baseline -k 5 -run'
#   make eval ARGS='-mode walk -workload tinygo -arms routed,under-escalate -k 1 -run'
eval:
	go run ./eval $(ARGS)
