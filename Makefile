APP_NAME := photo-vault
CMD_PATH := ./cmd/server
BUILD_DIR := ./bin
LDFLAGS := -s -w

.PHONY: help run build build-arm64 hash-password fmt vet test test-race clean

help:
	@echo "Targets:"
	@echo "  run           Run the server locally"
	@echo "  build         Build static binary for the current platform"
	@echo "  build-arm64   Cross-compile static binary for linux/arm64 (Raspberry Pi)"
	@echo "  hash-password Generate an admin password hash (Argon2id)"
	@echo "  fmt           Format Go source files"
	@echo "  vet           Run go vet"
	@echo "  test          Run unit and integration tests"
	@echo "  test-race     Run tests with race detector"
	@echo "  clean         Remove build artifacts"

run:
	go run $(CMD_PATH)

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(APP_NAME) $(CMD_PATH)

build-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(APP_NAME)-linux-arm64 $(CMD_PATH)

hash-password:
	go run $(CMD_PATH) hash-password

fmt:
	go fmt ./...

vet:
	go vet ./...

test:
	go test -v ./...

test-race:
	go test -race ./...

clean:
	rm -rf $(BUILD_DIR)
