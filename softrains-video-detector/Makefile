DISCOVER_BIN     := bin/discover
IMAGESCANNER_BIN := bin/imagescanner
BIN_DIR          := bin
GO               := go
BUILD_FLAGS      := -ldflags="-s -w"
AI_CLIENT_DIR    := ../softrains-detector-ai-client
ARGS             ?=

.PHONY: all build build-discover build-imagescanner clean test test-race fmt vet tidy check run run-discover run-imagescanner discover-images help

all: clean test build

build: build-discover build-imagescanner

build-discover:
	@mkdir -p $(BIN_DIR)
	$(GO) build $(BUILD_FLAGS) -o $(DISCOVER_BIN) ./cmd/discover

build-imagescanner:
	@mkdir -p $(BIN_DIR)
	$(GO) build $(BUILD_FLAGS) -o $(IMAGESCANNER_BIN) ./cmd/imagescanner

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
	cd $(AI_CLIENT_DIR) && $(GO) vet ./...

tidy:
	$(GO) mod tidy
	cd $(AI_CLIENT_DIR) && $(GO) mod tidy

check: fmt vet test

clean:
	$(GO) clean
	rm -rf $(BIN_DIR) ./discover ./imagescanner

run: run-discover

run-discover: build-discover
	./$(DISCOVER_BIN) $(ARGS)

run-imagescanner: build-imagescanner
	./$(IMAGESCANNER_BIN) $(ARGS)

discover-images: build-discover
	./$(DISCOVER_BIN) -save-images $(ARGS)

help:
	@echo "Available targets:"
	@echo "  make all                 Clean, run tests, and build all services"
	@echo "  make build               Build both bin/discover and bin/imagescanner"
	@echo "  make build-discover      Build standalone camera discovery utility (bin/discover)"
	@echo "  make build-imagescanner  Build standalone image scanning service (bin/imagescanner)"
	@echo "  make test                Run unit tests (this repo + softrains-detector-ai-client)"
	@echo "  make test-race           Run unit tests with race detector"
	@echo "  make check               Run fmt, vet, and test"
	@echo "  make fmt / vet / tidy    Format, vet, and tidy Go modules"
	@echo "  make clean               Remove build artifacts"
	@echo "  make run-discover        Build and run bin/discover (pass flags via ARGS='...')"
	@echo "  make run-imagescanner    Build and run bin/imagescanner (pass flags via ARGS='...')"
	@echo "  make discover-images     Build and run bin/discover -save-images"
