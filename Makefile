# Installed by the open-source harness (oss-skills). Each test target runs one
# layer through scripts/guards/test-layers.sh, so the commands live in one place:
# harness.conf.
#
# A new developer, from a clean checkout:
#   make setup                  the git hooks and a throwaway Postgres for the tests
#   eval "$(make -s pg-env)"    point the integration tests at that Postgres
#   make check                  every layer, in order
# `make help` lists every target.

.DEFAULT_GOAL := help

.PHONY: help setup hooks check test test-static test-unit test-integration test-e2e \
	pg-up pg-down pg-env fuzz generate

# The local test Postgres the dispatchyard-testing skill names. It listens on
# the loopback address only, because its password is the well-known "test".
DOCKER   ?= docker
PG_NAME  ?= dy-pg
PG_PORT  ?= 55432
PG_IMAGE ?= postgres:18-alpine
PG_DSN    = postgres://postgres:test@127.0.0.1:$(PG_PORT)/postgres?sslmode=disable
PG_EXPORT = export DISPATCHYARD_TEST_POSTGRES_DSN='$(PG_DSN)'
PG_RUNNING = $(DOCKER) ps -q --filter 'name=^$(PG_NAME)$$'

help:             ## list the targets
	@awk -F':.*## ' '/^[a-z][a-z0-9-]*:.*## / { printf "  %-17s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

setup: hooks pg-up ## the hooks and the test Postgres: what a new clone needs

hooks:            ## install the git hooks for this clone
	@scripts/guards/install-hooks.sh

check:            ## every layer, in order, on the files on disk
	@scripts/guards/test-layers.sh --worktree

test: check       ## the same as check

test-static:      ## layer 1: gofmt, vet, tidy modules, lint, vulnerability scan
	@scripts/guards/test-layers.sh --worktree --layer static
test-unit:        ## layer 2: unit tests, with -race
	@scripts/guards/test-layers.sh --worktree --layer unit
test-integration: ## layer 3: integration tests (Postgres from DISPATCHYARD_TEST_POSTGRES_DSN)
	@scripts/guards/test-layers.sh --worktree --layer integration
test-e2e:         ## layer 4: the built binary, end to end
	@scripts/guards/test-layers.sh --worktree --layer e2e

FUZZTIME ?= 10s

fuzz:             ## fuzz every Fuzz target for FUZZTIME each (default 10s; CI nightly: 5m)
	@scripts/fuzz.sh $(FUZZTIME)

pg-up:            ## start the test Postgres in docker (container dy-pg, port 55432)
	@if [ -n "$$($(PG_RUNNING))" ]; then \
	  echo "$(PG_NAME) is already running"; \
	else \
	  $(DOCKER) run --rm -d --name $(PG_NAME) -e POSTGRES_PASSWORD=test \
	    -p 127.0.0.1:$(PG_PORT):5432 $(PG_IMAGE) >/dev/null || exit 1; \
	fi
	@i=0; until $(DOCKER) exec $(PG_NAME) pg_isready -q -h 127.0.0.1 -U postgres; do \
	  i=$$((i + 1)); \
	  if [ $$i -ge 30 ]; then echo "$(PG_NAME) is not ready after 30s; see: $(DOCKER) logs $(PG_NAME)" >&2; exit 1; fi; \
	  sleep 1; \
	done
	@echo "$(PG_NAME) is ready. For the integration tests, run in your shell:"
	@echo "  $(PG_EXPORT)"

pg-down:          ## stop the test Postgres; the container and its data go
	@if [ -n "$$($(PG_RUNNING))" ]; then \
	  $(DOCKER) stop $(PG_NAME) >/dev/null && echo "$(PG_NAME) stopped"; \
	else \
	  echo "$(PG_NAME) is not running"; \
	fi

pg-env:           ## print the export line for the test Postgres, for eval
	@echo "$(PG_EXPORT)"

PROTOS = $(shell find api -name '*.proto')

# The admin API's HTTP routes, for the JSON gateway and the OpenAPI file.
ADMIN_PROTO = api/dispatchyard/admin/v1/admin.proto
ADMIN_HTTP  = api/dispatchyard/admin/v1/admin_http.yaml

generate:         ## regenerate the code and OpenAPI file for api/ (protoc and its Go, gRPC, gateway, openapiv2 plugins)
	protoc -I api --go_out=api --go_opt=paths=source_relative \
	  --go-grpc_out=api --go-grpc_opt=paths=source_relative $(PROTOS)
	protoc -I api \
	  --grpc-gateway_out=api \
	  --grpc-gateway_opt=paths=source_relative,grpc_api_configuration=$(ADMIN_HTTP) \
	  --openapiv2_out=api --openapiv2_opt=grpc_api_configuration=$(ADMIN_HTTP) \
	  $(ADMIN_PROTO)
