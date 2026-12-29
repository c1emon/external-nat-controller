GEN = go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.23.0
SETUP = go run sigs.k8s.io/controller-runtime/tools/setup-envtest@v0.25.4-0.20261123171039-055e78270477
CHART = charts/external-nat-controller
CRDS = $(CHART)/crds
export ARCH ?= $(shell go env GOARCH)
export IMAGE ?= ghcr.io/c1emon/external-nat-controller:dev
export NAT_NAMESPACE ?= external-nat-system
export MANIFEST_DIR ?= bin/manifests
export VALUES

.PHONY: build cli linux image manifests generate test integration envtest-assets
build:
	go build -o bin/controller ./cmd/controller

cli:
	go build -trimpath -o bin/kubectl-ext_nat ./cmd/kubectl-ext_nat

linux:
	@case "$$ARCH" in amd64|arm64) ;; *) echo "ARCH must be amd64 or arm64" >&2; exit 1;; esac
	CGO_ENABLED=0 GOOS=linux GOARCH="$$ARCH" go build -trimpath -o "bin/linux-$$ARCH/controller" ./cmd/controller

image: linux
	@bash hack/image.sh --local

manifests:
	@set -eu; \
	test -f "$$VALUES" || { echo "Pass VALUES=path/to/values.yaml for the intended deployment" >&2; exit 1; }; \
	mkdir -p "$$MANIFEST_DIR"; \
	tmp=$$(mktemp -d "$$MANIFEST_DIR/.render.XXXXXX"); \
	trap 'rm -f "$$tmp/crds.yaml" "$$tmp/resources.yaml" "$$tmp/install.yaml"; rmdir "$$tmp"' EXIT; \
	helm show crds $(CHART) > "$$tmp/crds.yaml"; \
	helm template external-nat $(CHART) -n "$$NAT_NAMESPACE" -f "$$VALUES" > "$$tmp/resources.yaml"; \
	cat "$$tmp/crds.yaml" "$$tmp/resources.yaml" > "$$tmp/install.yaml"; \
	mv "$$tmp/crds.yaml" "$$tmp/resources.yaml" "$$tmp/install.yaml" "$$MANIFEST_DIR/"

generate:
	$(GEN) object crd paths=./api/... output:crd:dir=$(CRDS)

test:
	go test ./...

integration:
	@unset TEST_ASSET_KUBE_APISERVER TEST_ASSET_ETCD TEST_ASSET_KUBECTL && \
	assets="$${KUBEBUILDER_ASSETS:-$$($(SETUP) use -p path 1.37.0)}" && test -n "$$assets" && \
	KUBEBUILDER_ASSETS="$$assets" go test -count=1 -timeout=20m -tags=integration ./api/... ./internal/controller/...

envtest-assets:
	@$(SETUP) use -p path 1.37.0
