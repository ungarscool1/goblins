GOLANGCI_VERSION ?= v2.15.0
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/ungarscool1/goblins/internal/app.Version=$(VERSION)

.PHONY: all build test race integration lint fmt image mock tidy

all: lint test build

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/goblins ./cmd/goblins

test:
	go test ./...

race:
	go test -race ./...

integration:
	go test -tags integration ./test/integration/...

lint:
	go vet ./...
	cd examples/external-provider && go vet ./...
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION) run ./...

fmt:
	gofmt -w .

tidy:
	go mod tidy

image:
	docker build --build-arg VERSION=$(VERSION) -t goblins:$(VERSION) -t goblins:dev .

mock: build
	./bin/goblins serve --mock

.PHONY: provider-test
provider-test:
	cd examples/external-provider && go mod tidy -diff && go build -o /dev/null .
	go test -race -count=1 ./sdk/... ./internal/providers/external/...

.PHONY: helm-test
helm-test:
	helm lint deploy/helm/goblins
	go test -count=1 ./test/helm/...

.PHONY: docker-test
docker-test:
	go test -tags docker -count=1 ./test/integration/... ./test/e2e/...

# The pinned OpenCode in its image, with the real model gateway and a fake provider. Building the
# image downloads about 130 MB.
.PHONY: opencode-test
opencode-test:
	docker build -q -t goblins-agent-opencode:test -f deploy/images/agent-opencode/Dockerfile .
	GOBLINS_TEST_OPENCODE_IMAGE=goblins-agent-opencode:test \
	  go test -tags docker -count=1 -v -run '^TestOpenCode$$' ./test/integration/

.PHONY: compose-smoke
compose-smoke:
	./test/compose/smoke.sh

# Needs Docker, helm and kubectl. It makes its own clusters and removes them.
.PHONY: k3s-test
k3s-test:
	./test/k3s/run.sh
