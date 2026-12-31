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

# systemd service installation settings (targets Raspberry Pi linux/arm64)
SERVICE_NAME ?= photo-vault
SERVICE_USER ?= photovault
SERVICE_FILE ?= deployments/photo-vault.service
SYSTEMD_DIR ?= /etc/systemd/system
INSTALL_DIR ?= /opt/photo-vault
ENV_DIR ?= /etc/photo-vault
ENV_FILE ?= $(ENV_DIR)/photo-vault.env
DATA_DIR ?= /var/lib/photo-vault
STAGING_DIR ?= /mnt/photo-staging
STAGING_TMP_DIR ?= /mnt/photo-staging-tmp
BINARY_PATH ?= $(BUILD_DIR)/$(APP_NAME)-linux-arm64

.PHONY: help run build build-arm64 build-all build-arm64-all \
	service-check-arm64 service-install service-update service-sync-env service-start service-stop service-restart \
	service-status service-logs service-uninstall \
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
	@echo ""
	@echo "systemd service targets (Raspberry Pi linux/arm64, auto-start on reboot):"
	@echo "  service-install  Install linux/arm64 binary + systemd unit and enable on boot"
	@echo "  service-update   Rebuild linux/arm64 binary, update unit file, and restart"
	@echo "  service-sync-env Copy ./.env to $(ENV_FILE) (keeps DATA_DIR) and restart"
	@echo "  service-start    Start $(SERVICE_NAME) systemd service"
	@echo "  service-stop     Stop $(SERVICE_NAME) systemd service"
	@echo "  service-restart  Restart $(SERVICE_NAME) systemd service"
	@echo "  service-status   Show $(SERVICE_NAME) systemd service status"
	@echo "  service-logs     Follow $(SERVICE_NAME) journald logs"
	@echo "  service-uninstall Disable and remove unit file (preserves data & env)"
	@echo ""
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

# systemd deployment targets (Raspberry Pi linux/arm64, auto-start on reboot + restart on failure).
# Uses CGO_ENABLED=0 GOOS=linux GOARCH=arm64 static binaries.
# Run `make build-arm64-all` first if you want the embedded React PWA included.
service-check-arm64:
	@arch=$$(uname -m); \
	if [ "$$arch" != "aarch64" ] && [ "$$arch" != "arm64" ] && [ "$(FORCE_ARCH)" != "1" ]; then \
		echo "Error: host architecture is $$arch (expected aarch64/arm64 for Raspberry Pi)."; \
		echo "Build the Pi binary here with 'make build-arm64', copy it to the Pi, and run 'make service-install' there."; \
		echo "(Set FORCE_ARCH=1 to bypass this check.)"; \
		exit 1; \
	fi

service-install: service-check-arm64
	@if [ ! -f "$(BINARY_PATH)" ]; then \
		echo "ARM64 binary $(BINARY_PATH) not found; building..."; \
		$(MAKE) build-arm64; \
	fi
	@if ! id -u "$(SERVICE_USER)" >/dev/null 2>&1; then \
		echo "Creating system user $(SERVICE_USER)..."; \
		sudo useradd --system --no-create-home --shell /usr/sbin/nologin "$(SERVICE_USER)"; \
	fi
	sudo mkdir -p "$(INSTALL_DIR)" "$(ENV_DIR)" "$(DATA_DIR)"
	sudo install -m 755 "$(BINARY_PATH)" "$(INSTALL_DIR)/$(APP_NAME)"
	sudo chown -R "$(SERVICE_USER):$(SERVICE_USER)" "$(DATA_DIR)"
	@if [ -d "$(STAGING_DIR)" ]; then sudo chown "$(SERVICE_USER):$(SERVICE_USER)" "$(STAGING_DIR)"; fi
	@if [ -d "$(STAGING_TMP_DIR)" ]; then sudo chown "$(SERVICE_USER):$(SERVICE_USER)" "$(STAGING_TMP_DIR)"; fi
	@if [ ! -f "$(ENV_FILE)" ]; then \
		if [ -f ".env" ]; then \
			echo "Creating $(ENV_FILE) from ./.env with DATA_DIR=$(DATA_DIR)..."; \
			sudo install -m 600 .env "$(ENV_FILE)"; \
		else \
			echo "Creating $(ENV_FILE) from .env.example — fill in required secrets before starting!"; \
			sudo install -m 600 .env.example "$(ENV_FILE)"; \
		fi; \
		sudo sed -i 's|^DATA_DIR=.*|DATA_DIR=$(DATA_DIR)|' "$(ENV_FILE)"; \
	else \
		echo "Keeping existing $(ENV_FILE)"; \
	fi
	sudo install -m 644 "$(SERVICE_FILE)" "$(SYSTEMD_DIR)/$(SERVICE_NAME).service"
	sudo systemctl daemon-reload
	@if [ -f ".env" ] || sudo grep -qE '^R2_ACCOUNT_ID=.+' "$(ENV_FILE)" 2>/dev/null; then \
		sudo systemctl enable --now "$(SERVICE_NAME)"; \
		echo "Service $(SERVICE_NAME) (linux/arm64) installed and enabled to start automatically on reboot."; \
		echo "Check status with: make service-status   |   Logs: make service-logs"; \
	else \
		sudo systemctl enable "$(SERVICE_NAME)"; \
		echo "Service $(SERVICE_NAME) enabled on boot, but NOT started because $(ENV_FILE) has blank required secrets."; \
		echo "Run 'make service-sync-env' (if you have ./.env) or edit $(ENV_FILE), then run 'make service-start'."; \
	fi

service-sync-env:
	@if [ ! -f ".env" ]; then \
		echo "Error: ./.env not found in current directory."; \
		exit 1; \
	fi
	sudo mkdir -p "$(ENV_DIR)"
	sudo install -m 600 .env "$(ENV_FILE)"
	@if sudo grep -q '^DATA_DIR=' "$(ENV_FILE)"; then \
		sudo sed -i 's|^DATA_DIR=.*|DATA_DIR=$(DATA_DIR)|' "$(ENV_FILE)"; \
	else \
		echo "DATA_DIR=$(DATA_DIR)" | sudo tee -a "$(ENV_FILE)" >/dev/null; \
	fi
	sudo systemctl restart "$(SERVICE_NAME)"
	@echo "Synced ./.env to $(ENV_FILE) (DATA_DIR=$(DATA_DIR)) and restarted $(SERVICE_NAME)."

service-update: service-check-arm64 build-arm64
	sudo install -m 755 "$(BINARY_PATH)" "$(INSTALL_DIR)/$(APP_NAME)"
	sudo install -m 644 "$(SERVICE_FILE)" "$(SYSTEMD_DIR)/$(SERVICE_NAME).service"
	sudo systemctl daemon-reload
	sudo systemctl restart "$(SERVICE_NAME)"
	@echo "Service $(SERVICE_NAME) (linux/arm64) updated and restarted."

service-start:
	sudo systemctl start "$(SERVICE_NAME)"

service-stop:
	sudo systemctl stop "$(SERVICE_NAME)"

service-restart:
	sudo systemctl restart "$(SERVICE_NAME)"

service-status:
	sudo systemctl status "$(SERVICE_NAME)" --no-pager

service-logs:
	sudo journalctl -u "$(SERVICE_NAME)" -f

service-uninstall:
	sudo systemctl disable --now "$(SERVICE_NAME)" || true
	sudo rm -f "$(SYSTEMD_DIR)/$(SERVICE_NAME).service"
	sudo systemctl daemon-reload
	@echo "Service $(SERVICE_NAME) disabled and unit file removed."
	@echo "Preserved $(DATA_DIR) and $(ENV_FILE)."
