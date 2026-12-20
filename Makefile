export CGO_ENABLED := 0
export GOMEMLIMIT ?= 384MiB

GOTEST := go test -p 2 -count=1 -timeout 10m
FAST_PKGS = $(shell go list ./... | grep -Ev '/tests/(mem|conc|crash|compat|zitadel)(/|$$)')

# need PATH WP: fail with exit 1 unless PATH exists.
need = @test -e $(1) || { echo "$(1) does not exist yet: added by $(2)" >&2; exit 1; }

.NOTPARALLEL:
.PHONY: qa-fast qa-regress regress qa-mem qa-conc qa-crash qa-compat qa-zitadel qa-all golden-record

qa-fast:
	go vet $$(go list ./... | grep -v /third_party/liustack-sqlite/internal/csqlite)
	$(GOTEST) $(FAST_PKGS)

qa-regress:
	$(call need,cmd/pqregress,WP2.11)
	@for g in $$(seq 1 29); do GOMEMLIMIT=256MiB go run ./cmd/pqregress --run first --group $$g || exit $$?; done
	GOMEMLIMIT=256MiB go run ./cmd/pqregress --run first --check-baseline

regress:
	$(call need,cmd/pqregress,WP2.11)
	@test -n "$(TEST)" || { echo "TEST is empty: make regress TEST=int4" >&2; exit 1; }
	GOMEMLIMIT=256MiB go run ./cmd/pqregress --test $(TEST)

qa-mem:
	$(call need,tests/mem,WP1.8)
	$(GOTEST) ./tests/mem/...

qa-conc:
	$(call need,tests/conc,WP1.8)
	$(GOTEST) ./tests/conc/...
	CGO_ENABLED=1 $(GOTEST) -race ./internal/sched/...

qa-crash:
	$(call need,tests/crash,WP8.1)
	$(GOTEST) ./tests/crash/...

qa-compat:
	$(call need,tests/compat,WP2.9)
	$(GOTEST) ./tests/compat/...

qa-zitadel:
	@test -s tests/results/zitadel/start-from-init.log || tests/zitadel/record.sh
	$(GOTEST) ./tests/zitadel/...

qa-all: qa-fast qa-regress qa-mem qa-conc qa-crash qa-compat

golden-record:
	$(call need,tests/golden/record.sh,WP0.3)
	tests/golden/record.sh $(AREA)
