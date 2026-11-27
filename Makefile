BIN_DIR := target/bin
REPORTS_DIR := target/reports
NEURAL_PROXY_API_REF := 9f79d4f6486f28be4ebfb60ea3f300bcdd2397f2
API_PROTO_REF := 8a05eeccd6e266b9579197cfeef81238a224c8b0

.PHONY: build test/go lint/go lint/proto proto/local proto proto/neural-proxy
build:
	mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/ai-forge ./cmd/ai-forge

test/go:
	mkdir -p $(REPORTS_DIR)
	gotestsum --junitfile $(REPORTS_DIR)/tests.xml -f standard-quiet -- \
		-coverpkg ./... -covermode atomic -coverprofile $(REPORTS_DIR)/cover.out ./...

lint/go:
	golangci-lint run

lint/proto:
	buf lint --config buf.yaml

proto/local:
	buf generate --template buf.gen.yaml .

# Pass API_PROTO_REPO or PROTO_INPUT pointing to a local candidate checkout.
proto:
	@test $$(printf %s "$(API_PROTO_REF)" | wc -c) -eq 40 || { echo "API_PROTO_REF must be a full SHA" >&2; exit 1; }
	@repo="$${PROTO_INPUT:-$(API_PROTO_REPO)}"; test -n "$$repo" || { echo "Set API_PROTO_REPO or PROTO_INPUT" >&2; exit 1; }; \
	git -C "$$repo" archive "$(API_PROTO_REF)" | buf generate '-#format=tar' --template buf.gen.api.yaml

# Pass NEURAL_PROXY_API_REPO pointing to a clone of the shared API repository.
proto/neural-proxy:
	@test -n "$(NEURAL_PROXY_API_REPO)" || { echo "Set NEURAL_PROXY_API_REPO to the shared API checkout" >&2; exit 1; }
	git -C "$(NEURAL_PROXY_API_REPO)" archive "$(NEURAL_PROXY_API_REF)" | \
		buf generate '-#format=tar' --path proxy/v1 --template buf.gen.neural-proxy.yaml
