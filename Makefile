# KWOI - Kubernetes Without Infrastructure
GO        ?= go
BIN       ?= bin/kwoi
IMAGE     ?= kwoi:dev
VERSION   ?= $(shell git describe --always --dirty 2>/dev/null || echo dev)
LDFLAGS   := -s -w -X main.version=$(VERSION)

.PHONY: all build build-etcd test test-race test-unit test-integration test-compatibility test-e2e \
        fmt vet lint benchmark benchmark-go benchmark-scale docker-build release-snapshot hooks demos clean

all: fmt vet build test

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/kwoi

# Binary with the etcd storage profile (task 23; adds the etcd/gRPC client).
build-etcd:
	CGO_ENABLED=0 $(GO) build -tags etcd -trimpath -ldflags '$(LDFLAGS)' -o bin/kwoi-etcd ./cmd/kwoi

fmt:
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

vet:
	$(GO) vet ./...

lint: fmt vet

# Installs the git hooks from .pre-commit-config.yaml (pre-commit and pre-push).
hooks:
	pre-commit install

test:
	$(GO) test ./...

test-unit:
	$(GO) test ./internal/...

test-race:
	$(GO) test -race ./...

test-integration:
	$(GO) test -count=1 -v ./tests/integration/

# Compares KWOI with a real cluster. Creates kind cluster "kwoi-ref" if needed.
# Reference Kubernetes version (no kindest/node v1.38 image is published yet: built locally from
# the official release binaries). The cluster gets its own kubeconfig, the current context of
# ~/.kube/config is not changed.
REF_K8S ?= v1.38.0
test-compatibility:
	@docker image inspect kindest/node:$(REF_K8S) >/dev/null 2>&1 || \
		kind build node-image --type release $(REF_K8S) --image kindest/node:$(REF_K8S)
	@kind get clusters | grep -qx kwoi-ref || KUBECONFIG=$(CURDIR)/.kwoi-ref.kubeconfig \
		kind create cluster --name kwoi-ref --image kindest/node:$(REF_K8S) --wait 120s
	kind get kubeconfig --name kwoi-ref > .kwoi-ref.kubeconfig
	KWOI_REFERENCE_KUBECONFIG=$(CURDIR)/.kwoi-ref.kubeconfig $(GO) test -count=1 -v ./tests/compatibility/

# Real Argo CD on kind against simulated clusters (see examples/argocd).
test-e2e: build docker-build
	scripts/e2e.sh

benchmark-go:
	$(GO) test -run '^$$' -bench . -benchmem ./internal/...

# Simulator-only benchmark scenarios (results in docs/benchmarks/).
benchmark: build
	scripts/benchmark.sh smoke small baseline medium initial

benchmark-scale: build
	scripts/benchmark.sh large extended primary

# README demo GIFs (VHS, https://github.com/charmbracelet/vhs) with the kwoi on PATH.
# quickstart needs port 6443 free; gitops needs the e2e environment (scripts/e2e.sh setup).
demos:
	vhs docs/demo/quickstart.tape
	vhs docs/demo/gitops.tape

docker-build:
	docker build -t $(IMAGE) --build-arg VERSION=$(VERSION) .

# Local dry run of the tag-triggered release (.goreleaser.yaml); artifacts in dist/.
release-snapshot:
	goreleaser release --snapshot --clean

clean:
	rm -rf $(BIN) .kwoi-ref.kubeconfig dist
