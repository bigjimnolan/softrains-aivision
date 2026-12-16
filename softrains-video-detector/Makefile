APP_NAME      := softrains-video-detector
CMD_DIR       := ./cmd/softrains-video-detector
BIN_DIR       := bin
BINARY        := $(BIN_DIR)/$(APP_NAME)
HEADLESS_BIN  := $(BIN_DIR)/$(APP_NAME)-headless
GO            := go
BUILD_FLAGS   := -ldflags="-s -w"
AI_CLIENT_DIR := ../softrains-detector-ai-client
ARGS          ?=

.PHONY: all build build-headless clean test test-race fmt vet tidy check discover discover-images scan scan-viewer scan-stream help

all: clean test build

build:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=1 $(GO) build $(BUILD_FLAGS) -o $(BINARY) $(CMD_DIR)

build-headless:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build -tags headless $(BUILD_FLAGS) -o $(HEADLESS_BIN) $(CMD_DIR)

test:
	$(GO) test -v ./...
	cd $(AI_CLIENT_DIR) && $(GO) test -v ./...

test-race:
	$(GO) test -race -v ./...
	cd $(AI_CLIENT_DIR) && $(GO) test -race -v ./...

fmt:
	$(GO) fmt ./...
	cd $(AI_CLIENT_DIR) && $(GO) fmt ./...

vet:
	$(GO) vet ./...
	$(GO) vet -tags headless ./...
	cd $(AI_CLIENT_DIR) && $(GO) vet ./...

tidy:
	$(GO) mod tidy
	cd $(AI_CLIENT_DIR) && $(GO) mod tidy

check: fmt vet test

clean:
	$(GO) clean
	rm -rf $(BIN_DIR) ./discover ./imagescanner ./$(APP_NAME)

discover: build
	./$(BINARY) discover $(ARGS)

discover-images: build
	./$(BINARY) discover -save-images $(ARGS)

scan: build
	./$(BINARY) scan $(ARGS)

scan-viewer: build
	./$(BINARY) scan -viewer $(ARGS)

scan-stream: build
	./$(BINARY) scan stream $(ARGS)

help:
	@echo "Available targets:"
	@echo "  make all               Clean, run tests, and build $(BINARY)"
	@echo "  make build             Build $(BINARY) (with OpenCV split-screen viewer)"
	@echo "  make build-headless    Build $(HEADLESS_BIN) (pure-Go, zero CGO/OpenCV)"
	@echo "  make test              Run unit tests (this repo + softrains-detector-ai-client)"
	@echo "  make test-race         Run unit tests with race detector"
	@echo "  make check             Run fmt, vet (desktop + headless), and test"
	@echo "  make fmt / vet / tidy  Format, vet, and tidy Go modules"
	@echo "  make clean             Remove build artifacts"
	@echo "  make discover          Run $(BINARY) discover (pass flags via ARGS='...')"
	@echo "  make discover-images   Run $(BINARY) discover -save-images"
	@echo "  make scan              Run $(BINARY) scan (pass flags via ARGS='...')"
	@echo "  make scan-viewer       Run $(BINARY) scan -viewer"
	@echo "  make scan-stream       Run $(BINARY) scan stream (host viewer output as HTTP MJPEG stream)"
