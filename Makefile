BIN_DIR := target/bin
REPORTS_DIR := target/reports
NEURAL_PROXY_API_REF := 9f79d4f6486f28be4ebfb60ea3f300bcdd2397f2

.PHONY: build test/go lint/go lint/proto proto/local proto/neural-proxy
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

# Pass NEURAL_PROXY_API_REPO pointing to a clone of the shared API repository.
proto/neural-proxy:
	@test -n "$(NEURAL_PROXY_API_REPO)" || { echo "Set NEURAL_PROXY_API_REPO to the shared API checkout" >&2; exit 1; }
	git -C "$(NEURAL_PROXY_API_REPO)" archive "$(NEURAL_PROXY_API_REF)" | \
		buf generate '-#format=tar' --path proxy/v1 --template buf.gen.neural-proxy.yaml
