.PHONY: all build test test-release clean proto gui install uninstall dev release-snapshot

VERSION ?= dev
BINARY := sqnsl
WEB_DIR := web
STATIC_DIR := internal/server/static
LDFLAGS := -s -w -X github.com/synctune-open/sql-not-so-lite/internal/server.Version=$(VERSION)

all: gui build

# Build Go binary (includes embedded GUI)
build:
	go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY) ./cmd/sqnsl/

# Run tests
test:
	go test ./... -timeout 60s -v

test-release:
	node --test scripts/release.test.mjs scripts/homebrew.test.mjs scripts/verify-release.test.mjs

# Run tests (short)
test-short:
	go test ./... -timeout 30s

# Generate protobuf code
proto:
	protoc --go_out=. --go_opt=paths=source_relative \
		--go-grpc_out=. --go-grpc_opt=paths=source_relative \
		api/proto/sqnsl.proto

# Build GUI
gui:
	bash scripts/build-gui.sh

# Dev mode: run GUI dev server (proxy to Go backend)
dev-gui:
	cd $(WEB_DIR) && npm run dev

# Dev mode: run Go backend
dev-backend:
	go run ./cmd/sqnsl/ start

# Install binary to PATH
install: all
	cp $(BINARY) /usr/local/bin/$(BINARY)
	@echo "Installed $(BINARY) to /usr/local/bin/"
	@echo "Run 'sqnsl install' to set up as a system service"

# Uninstall binary
uninstall:
	rm -f /usr/local/bin/$(BINARY)
	@echo "Uninstalled $(BINARY)"

# Clean build artifacts
clean:
	rm -f $(BINARY)
	rm -rf $(STATIC_DIR)/assets $(STATIC_DIR)/favicon.svg $(STATIC_DIR)/icons.svg
	cd $(WEB_DIR) && rm -rf node_modules dist

# Docker build
docker-build:
	docker build --build-arg VERSION=$(VERSION) -t sql-not-so-lite:$(VERSION) -f deploy/docker/Dockerfile --no-cache .

release-snapshot:
	goreleaser check
	goreleaser release --snapshot --clean --skip=sign
	node scripts/verify-release.mjs dist --docker
	bash scripts/test-packages.sh dist

# Docker run
docker-run:
	@test -n "$$SQNSL_AUTH_TOKEN" || (echo "Export a strong SQNSL_AUTH_TOKEN first" >&2; exit 1)
	docker run -d --name sqnsl \
		-p 127.0.0.1:50051:50051 -p 127.0.0.1:9147:9147 \
		-e SQNSL_AUTH_TOKEN \
		-v sqnsl-data:/data \
		sql-not-so-lite:$(VERSION)

# Docker compose
docker-up:
	docker compose -f deploy/docker/docker-compose.yml up -d --build

docker-down:
	docker compose -f deploy/docker/docker-compose.yml down

# Show help
help:
	@echo "sql-not-so-lite build targets:"
	@echo "  all          - Build GUI + Go binary (default)"
	@echo "  build        - Build Go binary"
	@echo "  test         - Run all tests"
	@echo "  test-release - Test release automation, formula generation, and GUI checks with mocks"
	@echo "  proto        - Regenerate protobuf code"
	@echo "  gui          - Build React GUI"
	@echo "  dev-gui      - Run GUI dev server"
	@echo "  dev-backend  - Run Go backend"
	@echo "  install      - Install binary to /usr/local/bin"
	@echo "  uninstall    - Remove binary from /usr/local/bin"
	@echo "  clean        - Remove build artifacts"
	@echo "  docker-build - Build Docker image"
	@echo "  docker-up    - Start with docker compose"
	@echo "  docker-down  - Stop docker compose"
	@echo "  release-snapshot - Build and verify release archives, packages, and images"
