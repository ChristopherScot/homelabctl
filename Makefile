# Run make to list the available targets. Put extra targets in Makefile.local.
# Define help-local there to include them in the list.

SHELL := /bin/bash
.DEFAULT_GOAL := help

.PHONY: help
help:
	@echo "homelabctl"
	@echo
	@echo "  make build      compile"
	@echo "  make test       vet and tests (what CI runs)"
	@echo "  make run        run it (make run ARGS='--help')"
	@echo "  make clean      remove build output"
ifneq (,$(wildcard Makefile.local))
	@$(MAKE) --no-print-directory help-local 2>/dev/null || true
endif

# Build the main package so make run and ./homelabctl use the same entry point.
.PHONY: build
build:
	go build -o homelabctl .

# CI uses this target too. Keep the race detector on for local runs.
.PHONY: test
test:
	go mod tidy -diff
	go vet ./...
	go test -race ./...

.PHONY: run
run:
	go run . $(ARGS)

.PHONY: clean
clean:
	go clean
	rm -f homelabctl

-include Makefile.local
