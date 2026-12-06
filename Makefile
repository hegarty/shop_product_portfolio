.PHONY: verify verify-twice build test vet lint fmt fmt-check tidy docker run-local clean-artifacts

# The one command. Provisions isolated dependencies itself — a pinned
# embedded Postgres (same major version as RDS) per test binary and the
# Chromium revision pinned by go-rod in go.mod — then runs the complete
# deterministic suite (unit, integration, browser acceptance, migration
# checks). Exits non-zero on any failure. No Docker, no network services,
# no live Shopify. First run downloads Postgres and Chromium once into
# ~/.embedded-postgres-go and ~/.cache/rod.
# CI runs the same steps explicitly (.github/workflows/ci.yml); keep the
# go test line identical (TestCI_MatchesMakeVerify).
verify: fmt-check vet build clean-artifacts
	go test ./... -race -count=1 -timeout 20m

# Runs the full suite twice from a clean state (no test cache, no
# artifacts), as required before a release; both results are printed.
verify-twice:
	go clean -testcache
	$(MAKE) verify && echo "== verify run 1: PASS"
	go clean -testcache
	$(MAKE) verify && echo "== verify run 2: PASS"

build:
	go build ./...

test: verify

vet:
	go vet ./...

lint:
	golangci-lint run ./...

fmt:
	gofmt -w .

fmt-check:
	@if [ -n "$$(gofmt -l .)" ]; then echo "Not gofmt'd:"; gofmt -l .; exit 1; fi

tidy:
	go mod tidy

clean-artifacts:
	rm -rf artifacts

docker:
	docker build --build-arg VERSION=$$(git rev-parse --short=12 HEAD) -t shop-product-portfolio:local .
