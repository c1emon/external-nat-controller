GEN = go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.23.0
SETUP = go run sigs.k8s.io/controller-runtime/tools/setup-envtest@v0.25.3
CHART = charts/external-nat-controller
CRDS = $(CHART)/crds
export ARCH ?= $(shell go env GOARCH)
export IMAGE ?= ghcr.io/c1emon/external-nat-controller:dev
export CA_BUNDLE ?= /etc/ssl/certs/ca-certificates.crt
export NAT_NAMESPACE ?= external-nat-system
export MANIFEST_DIR ?= bin/manifests
export VALUES

.PHONY: build cli linux image manifests generate test integration
build:
	go build -o bin/controller ./cmd/controller

cli:
	go build -trimpath -o bin/kubectl-ext_nat ./cmd/kubectl-ext_nat

linux:
	@case "$$ARCH" in amd64|arm64) ;; *) echo "ARCH must be amd64 or arm64" >&2; exit 1;; esac
	CGO_ENABLED=0 GOOS=linux GOARCH="$$ARCH" go build -trimpath -o "bin/linux-$$ARCH/controller" ./cmd/controller

image: linux
	@set -eu; \
	tmp=$$(mktemp -d bin/.image.XXXXXX); \
	trap 'rm -f "$$tmp/controller" "$$tmp/ca-certificates.crt"; rmdir "$$tmp"' EXIT; \
	cp "bin/linux-$$ARCH/controller" "$$tmp/controller"; \
	awk '{ sub(/\r$$/, "") } \
	     /^-----BEGIN CERTIFICATE-----$$/ { if (cert) exit 1; cert=1; print; next } \
	     /^-----END CERTIFICATE-----$$/ { if (!cert) exit 1; cert=0; print; next } \
	     /^-----/ || (cert && !/^[A-Za-z0-9+\/=]+$$/) { exit 1 } \
	     cert { print } END { if (cert) exit 1 }' "$$CA_BUNDLE" > "$$tmp/ca-certificates.crt"; \
	openssl x509 -in "$$tmp/ca-certificates.crt" -noout; \
	openssl crl2pkcs7 -nocrl -certfile "$$tmp/ca-certificates.crt" -out /dev/null; \
	chmod 0644 "$$tmp/ca-certificates.crt"; chmod 0755 "$$tmp/controller"; \
	docker build --network=none --platform "linux/$$ARCH" -t "$$IMAGE" -f Dockerfile "$$tmp"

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
