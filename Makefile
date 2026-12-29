APP_NAME := photo-vault
CMD_PATH := ./cmd/server
BUILD_DIR := ./bin
APP_VERSION ?= 1.0.0
LDFLAGS := -s -w -X main.AppVersion=$(APP_VERSION)
FRONTEND_DIR := ./frontend
PNPM ?= pnpm
ANDROID_NATIVE_DIR := ./android-native
ANDROID_JAVA_HOME ?= $(if $(JAVA_HOME),$(JAVA_HOME),/usr/lib/jvm/java-21-openjdk-amd64)
ANDROID_HOME ?= $(HOME)/Android/Sdk

.PHONY: help run build build-arm64 build-all build-arm64-all \
	frontend-dev frontend-build frontend-test frontend-typecheck \
	cap-sync cap-android cap-ios \
	android-debug android-release android-test android-check android-install \
	hash-password fmt vet test test-race clean

help:
	@echo "Backend targets:"
	@echo "  run              Run the Go backend locally"
	@echo "  build            Build backend-only static binary for the current platform"
	@echo "  build-arm64      Cross-compile backend-only static binary for linux/arm64"
	@echo "  hash-password    Generate an admin password hash (Argon2id)"
	@echo "  fmt              Format Go source files"
	@echo "  vet              Run go vet"
	@echo "  test             Run Go unit and integration tests"
	@echo "  test-race        Run Go tests with race detector"
	@echo ""
	@echo "Frontend & combined targets (requires pnpm):"
	@echo "  frontend-dev     Start Vite dev server (proxies /api to localhost:8080)"
	@echo "  frontend-build   Build React PWA static assets into frontend/dist"
	@echo "  frontend-typecheck Run strict TypeScript check"
	@echo "  frontend-test    Run Vitest frontend test suite"
	@echo "  build-all        Build single binary with embedded React PWA (current platform)"
	@echo "  build-arm64-all  Cross-compile single linux/arm64 binary with embedded React PWA"
	@echo "  cap-sync         Build frontend and sync assets/plugins to Android & iOS"
	@echo "  cap-android      Open Android project in Android Studio"
	@echo "  cap-ios          Open iOS project in Xcode (macOS only)"
	@echo ""
	@echo "Native Android targets (android-native/):"
	@echo "  android-debug    Assemble native Kotlin debug APK"
	@echo "  android-release  Assemble native Kotlin release APK"
	@echo "  android-test     Run native Kotlin JVM unit tests"
	@echo "  android-check    Run native Kotlin unit tests and assemble debug APK"
	@echo "  android-install  Install native Kotlin debug APK on connected device"
	@echo ""
	@echo "  clean            Remove build artifacts"

run:
	go run $(CMD_PATH)

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(APP_NAME) $(CMD_PATH)

build-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(APP_NAME)-linux-arm64 $(CMD_PATH)

frontend-dev:
	$(PNPM) --dir $(FRONTEND_DIR) dev

frontend-build:
	$(PNPM) --dir $(FRONTEND_DIR) build

frontend-typecheck:
	$(PNPM) --dir $(FRONTEND_DIR) typecheck

frontend-test:
	$(PNPM) --dir $(FRONTEND_DIR) test

build-all: frontend-build
	rm -rf web/dist
	cp -r $(FRONTEND_DIR)/dist web/dist
	CGO_ENABLED=0 go build -tags embed_frontend -trimpath -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(APP_NAME) $(CMD_PATH)

build-arm64-all: frontend-build
	rm -rf web/dist
	cp -r $(FRONTEND_DIR)/dist web/dist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags embed_frontend -trimpath -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(APP_NAME)-linux-arm64 $(CMD_PATH)

cap-sync:
	$(PNPM) --dir $(FRONTEND_DIR) cap:sync

cap-android:
	$(PNPM) --dir $(FRONTEND_DIR) cap:open:android

cap-ios:
	$(PNPM) --dir $(FRONTEND_DIR) cap:open:ios

android-debug:
	cd $(ANDROID_NATIVE_DIR) && JAVA_HOME="$(ANDROID_JAVA_HOME)" ANDROID_HOME="$(ANDROID_HOME)" ./gradlew assembleDebug --no-daemon

android-release:
	cd $(ANDROID_NATIVE_DIR) && JAVA_HOME="$(ANDROID_JAVA_HOME)" ANDROID_HOME="$(ANDROID_HOME)" ./gradlew assembleRelease --no-daemon

android-test:
	cd $(ANDROID_NATIVE_DIR) && JAVA_HOME="$(ANDROID_JAVA_HOME)" ANDROID_HOME="$(ANDROID_HOME)" ./gradlew testDebugUnitTest --no-daemon

android-check:
	cd $(ANDROID_NATIVE_DIR) && JAVA_HOME="$(ANDROID_JAVA_HOME)" ANDROID_HOME="$(ANDROID_HOME)" ./gradlew testDebugUnitTest assembleDebug --no-daemon

android-install:
	cd $(ANDROID_NATIVE_DIR) && JAVA_HOME="$(ANDROID_JAVA_HOME)" ANDROID_HOME="$(ANDROID_HOME)" ./gradlew installDebug --no-daemon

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
	rm -rf $(BUILD_DIR) web/dist $(FRONTEND_DIR)/dist
