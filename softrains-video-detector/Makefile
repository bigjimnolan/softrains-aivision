APP_NAME      := softrains-video-detector
CMD_DIR       := ./cmd/softrains-video-detector
BIN_DIR       := bin
BINARY        := $(BIN_DIR)/$(APP_NAME)
HEADLESS_BIN  := $(BIN_DIR)/$(APP_NAME)-headless
GO            := go
BUILD_FLAGS   := -ldflags="-s -w"
AI_CLIENT_DIR := ../softrains-detector-ai-client
ARGS          ?=

# Docker & k3s deployment settings (override via env or CLI, e.g. K3S_HOST=head2hub)
DOCKER_IMAGE              ?= softrains-video-detector:latest
DOCKERFILE                ?= docker/Dockerfile
DOCKER_CONTEXT            ?= ..
K3S_HOST                  ?= head2hub
K3S_NAMESPACE             ?= softrains
K3S_MANIFEST              ?= k3s/softrains-video-detector.yaml
K3S_CONFIG_TEMPLATE       ?= k3s/config.k3s.example.json
K3S_REMOTE_CONFIG_DIR     ?= /etc/softrains/video-detector/config
K3S_REMOTE_DETECTIONS_DIR ?= /etc/softrains/video-detector/detections

.PHONY: all build build-headless clean test test-race fmt vet tidy check \
	discover discover-images scan scan-viewer scan-stream \
	docker-build k3s-init-dirs k3s-sync-creds k3s-load k3s-apply k3s-deploy k3s-status k3s-logs help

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

docker-build:
	docker build -f $(DOCKERFILE) -t $(DOCKER_IMAGE) $(DOCKER_CONTEXT)

k3s-init-dirs:
	ssh $(K3S_HOST) "sudo mkdir -p $(K3S_REMOTE_CONFIG_DIR) $(K3S_REMOTE_DETECTIONS_DIR)"
	@if ssh $(K3S_HOST) "sudo test ! -f $(K3S_REMOTE_CONFIG_DIR)/config.json"; then \
		echo "Seeding initial $(K3S_REMOTE_CONFIG_DIR)/config.json on $(K3S_HOST) from $(K3S_CONFIG_TEMPLATE)..."; \
		cat $(K3S_CONFIG_TEMPLATE) | ssh $(K3S_HOST) "sudo tee $(K3S_REMOTE_CONFIG_DIR)/config.json >/dev/null"; \
	else \
		echo "Keeping existing $(K3S_REMOTE_CONFIG_DIR)/config.json on $(K3S_HOST)"; \
	fi

k3s-sync-creds: k3s-init-dirs
	@if [ -f credentials.json ]; then \
		echo "Copying credentials.json to $(K3S_HOST):$(K3S_REMOTE_CONFIG_DIR)/credentials.json..."; \
		cat credentials.json | ssh $(K3S_HOST) "sudo tee $(K3S_REMOTE_CONFIG_DIR)/credentials.json >/dev/null && sudo chmod 600 $(K3S_REMOTE_CONFIG_DIR)/credentials.json"; \
	else \
		echo "No local credentials.json found; skipping"; \
	fi
	@if [ -f cameras.json ]; then \
		echo "Copying cameras.json to $(K3S_HOST):$(K3S_REMOTE_CONFIG_DIR)/cameras.json..."; \
		cat cameras.json | ssh $(K3S_HOST) "sudo tee $(K3S_REMOTE_CONFIG_DIR)/cameras.json >/dev/null"; \
	fi

k3s-load: docker-build
	docker save $(DOCKER_IMAGE) | ssh $(K3S_HOST) "sudo k3s ctr images import -"

k3s-apply:
	cat $(K3S_MANIFEST) | ssh $(K3S_HOST) "sudo k3s kubectl apply -f -"

k3s-deploy: k3s-init-dirs k3s-load k3s-apply
	ssh $(K3S_HOST) "sudo k3s kubectl -n $(K3S_NAMESPACE) rollout restart deployment/$(APP_NAME) && sudo k3s kubectl -n $(K3S_NAMESPACE) rollout status deployment/$(APP_NAME) --timeout=120s"

k3s-status:
	ssh $(K3S_HOST) "sudo k3s kubectl -n $(K3S_NAMESPACE) get deployment,pods,svc -l app=$(APP_NAME) -o wide"

k3s-logs:
	ssh $(K3S_HOST) "sudo k3s kubectl -n $(K3S_NAMESPACE) logs -f deployment/$(APP_NAME)"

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
	@echo "  make docker-build      Build container image ($(DOCKER_IMAGE))"
	@echo "  make k3s-init-dirs     Create hostPath dirs and seed config.json on $(K3S_HOST)"
	@echo "  make k3s-sync-creds    Sync local credentials.json (and cameras.json) to $(K3S_HOST)"
	@echo "  make k3s-load          Build Docker image and import into $(K3S_HOST) k3s containerd"
	@echo "  make k3s-apply         Apply $(K3S_MANIFEST) on $(K3S_HOST)"
	@echo "  make k3s-deploy        Init dirs, build+import image, apply manifest, and wait for rollout"
	@echo "  make k3s-status        Show k3s deployment/pod/service status on $(K3S_HOST)"
	@echo "  make k3s-logs          Stream pod logs from $(K3S_HOST)"
