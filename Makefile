GEN = go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.23.0
SETUP = go run sigs.k8s.io/controller-runtime/tools/setup-envtest@v0.25.3
CRDS = charts/external-nat-controller/crds

.PHONY: build generate test integration
build:
	go build -o bin/controller ./cmd/controller

generate:
	$(GEN) object crd paths=./api/... output:crd:dir=$(CRDS)

test:
	go test ./...

integration:
	@unset TEST_ASSET_KUBE_APISERVER TEST_ASSET_ETCD TEST_ASSET_KUBECTL && \
	assets="$${KUBEBUILDER_ASSETS:-$$($(SETUP) use -p path 1.37.0)}" && test -n "$$assets" && \
	KUBEBUILDER_ASSETS="$$assets" go test -count=1 -timeout=20m -tags=integration ./api/... ./internal/controller/...
