BIN_DIR := target/bin
REPORTS_DIR := target/reports
NEURAL_PROXY_API_REF := 9f79d4f6486f28be4ebfb60ea3f300bcdd2397f2
API_PROTO_REF := 8a05eeccd6e266b9579197cfeef81238a224c8b0
API_PROTO_REPO ?= https://git.limits.run/ksg/ai_forge/api.git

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

# The default fetches the pinned API_PROTO_REF from the remote. PROTO_INPUT can override it for a local candidate
# checkout, but must contain the same immutable revision.
proto:
	@set -euo pipefail; \
	case "$(API_PROTO_REF)" in [0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]) ;; *) echo "API_PROTO_REF must be a full lowercase SHA" >&2; exit 1;; esac; \
	if test -n "$${PROTO_INPUT:-}"; then repo="$$PROTO_INPUT"; else repo="$$(mktemp -d /home/as/.cache/codex-tmp/api-proto.XXXXXX)"; trap 'rm -rf "$$repo"' EXIT; git clone --no-checkout "$(API_PROTO_REPO)" "$$repo"; git -C "$$repo" fetch --depth=1 origin "$(API_PROTO_REF)"; fi; \
	actual="$$(git -C "$$repo" rev-parse "$(API_PROTO_REF)^{commit}")"; test "$$actual" = "$(API_PROTO_REF)" || { echo "API checkout does not contain pinned API_PROTO_REF" >&2; exit 1; }; \
	git -C "$$repo" archive "$(API_PROTO_REF)" | buf generate '-#format=tar' --template buf.gen.api.yaml

# Pass NEURAL_PROXY_API_REPO pointing to a clone of the shared API repository.
proto/neural-proxy:
	@test -n "$(NEURAL_PROXY_API_REPO)" || { echo "Set NEURAL_PROXY_API_REPO to the shared API checkout" >&2; exit 1; }
	git -C "$(NEURAL_PROXY_API_REPO)" archive "$(NEURAL_PROXY_API_REF)" | \
		buf generate '-#format=tar' --path proxy/v1 --template buf.gen.neural-proxy.yaml
