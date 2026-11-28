BIN_DIR := target/bin
REPORTS_DIR := target/reports
NEURAL_PROXY_API_REF := 9f79d4f6486f28be4ebfb60ea3f300bcdd2397f2
API_PROTO_REF := bb846c9985e4c2422fc1eb17287d504119d79657
API_PROTO_REPO ?= https://git.limits.run/ksg/ai_forge/api.git
BUF_VERSION := 1.68.1
API_PROTO_SCRIPT := scripts/proto_api.sh

.PHONY: build test/go lint/go lint/proto proto/local proto proto/check-tools proto/neural-proxy
build:
	mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/ai-forge ./cmd/ai-forge

test/go:
	mkdir -p $(REPORTS_DIR)
	gotestsum --junitfile $(REPORTS_DIR)/tests.xml -f standard-quiet -- \
		-coverpkg ./... -covermode atomic -coverprofile $(REPORTS_DIR)/cover.out ./...

lint/go:
	golangci-lint run

lint/proto: proto/check-tools
	@API_PROTO_REF="$(API_PROTO_REF)" API_PROTO_REPO="$(API_PROTO_REPO)" PROTO_INPUT="$(PROTO_INPUT)" \
		bash "$(API_PROTO_SCRIPT)" lint

proto/local:
	buf generate --template buf.gen.yaml .

# The default fetches the pinned API_PROTO_REF from the remote. PROTO_INPUT can override it for a local candidate
# checkout, but must contain the same immutable revision.
proto: proto/check-tools
	@API_PROTO_REF="$(API_PROTO_REF)" API_PROTO_REPO="$(API_PROTO_REPO)" PROTO_INPUT="$(PROTO_INPUT)" \
		bash "$(API_PROTO_SCRIPT)" generate

proto/check-tools:
	@test "$$(buf --version)" = "$(BUF_VERSION)" || { echo "buf $(BUF_VERSION) is required" >&2; exit 1; }

# Pass NEURAL_PROXY_API_REPO pointing to a clone of the shared API repository.
proto/neural-proxy:
	@test -n "$(NEURAL_PROXY_API_REPO)" || { echo "Set NEURAL_PROXY_API_REPO to the shared API checkout" >&2; exit 1; }
	git -C "$(NEURAL_PROXY_API_REPO)" archive "$(NEURAL_PROXY_API_REF)" | \
		buf generate '-#format=tar' --path proxy/v1 --template buf.gen.neural-proxy.yaml
