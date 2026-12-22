#!/usr/bin/make -f
.PHONY: build test vet fmt check sim bench

GO ?= GOTOOLCHAIN=auto go

build: ## Build loopctl + loop-runner beside loops/ (binary dir = loopctl home)
	$(GO) build -o loopctl ./cmd/loopctl
	$(GO) build -o loop-runner ./cmd/loop-runner

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

check: vet fmt test ## Full gate (CI)

sim: ## Frozen benchmark — numbers must match EXPERIMENTS.md
	$(GO) run ./cmd/loopsim

bench: ## Seam benchmarks — the CPU cost of the loopctl<->router flow (EXPERIMENTS.md, "the seam axis")
	$(GO) test ./internal/runner ./internal/loop -run XXX -bench . -benchmem -count=5
