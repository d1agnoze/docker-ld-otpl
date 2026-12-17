PLUGIN  ?= vdac/docker-ld-otpl
TAG     ?= dev
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/d1agnoze/docker-ld-otpl/internal/core.Version=$(VERSION)

.PHONY: build test bench lint rootfs plugin enable push e2e clean

build: ## build the plugin binary into bin/
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/docker-ld-otpl ./cmd/docker-ld-otpl

test: ## unit and integration tests
	go test -race ./...

bench: ## in-process benchmarks (parser and whole plugin)
	go test -run '^$$' -bench . -benchmem ./...

lint:
	go vet ./...
	@command -v golangci-lint >/dev/null && golangci-lint run || echo "golangci-lint not installed: skipped"

rootfs: ## build the plugin root filesystem into build/plugin
	docker build --build-arg VERSION=$(VERSION) -t docker-ld-otpl-rootfs:$(TAG) .
	rm -rf build/plugin && mkdir -p build/plugin/rootfs
	id=$$(docker create docker-ld-otpl-rootfs:$(TAG)) && \
	  docker export $$id | tar -x -C build/plugin/rootfs && docker rm $$id >/dev/null
	cp plugin/config.json build/plugin/

plugin: rootfs ## (re)create the plugin $(PLUGIN):$(TAG) locally, disabled
	docker plugin rm -f $(PLUGIN):$(TAG) 2>/dev/null || true
	docker plugin create $(PLUGIN):$(TAG) build/plugin

enable: plugin ## create and enable the plugin locally
	docker plugin enable $(PLUGIN):$(TAG)

push: plugin ## push $(PLUGIN):$(TAG) to the registry
	docker plugin push $(PLUGIN):$(TAG)

e2e: ## E2E test and benchmark against a real Docker daemon
	./test/e2e/run.sh

clean:
	rm -rf bin build
