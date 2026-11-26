BIN_DIR := target/bin
REPORTS_DIR := target/reports

.PHONY: build test/go lint/go lint/proto proto/local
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
