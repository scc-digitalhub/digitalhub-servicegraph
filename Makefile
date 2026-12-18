# SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

IMAGE_NAME   ?= ghcr.io/scc-digitalhub/digitalhub-servicegraph
IMAGE_TAG    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
PLATFORMS    ?= linux/amd64,linux/arm64
BUILDER_NAME ?= servicegraph-builder
# Build tags of the media variant: H.264 decoding in the RTSP source and
# libjpeg-turbo for JPEG frames. Both need their C library and cgo.
MEDIA_TAGS   ?= openh264 libjpegturbo
# The version the binary reports (servicegraph --version): the release tag in
# the release workflow, otherwise what git describes.
VERSION      ?= $(IMAGE_TAG)
LDFLAGS      := -s -w -X main.version=$(VERSION)

.PHONY: help build test build-media test-media dist docker-build docker-buildx docker-push docker-buildx-push \
	docker-build-media docker-buildx-push-media setup-buildx docs-install docs-serve docs-build clean

help: ## Show this help message
	@echo 'Usage: make [target]'
	@echo ''
	@echo 'Available targets:'
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-20s %s\n", $$1, $$2}'

# ─── Go targets ───────────────────────────────────────────────────────────────

build: ## Build the servicegraph binary for the current platform
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o servicegraph .

test: ## Run all Go tests
	go test ./...

build-media: ## Build the binary with H.264 and libjpeg-turbo support (needs libopenh264, libturbojpeg and a C compiler)
	CGO_ENABLED=1 go build -trimpath -tags "$(MEDIA_TAGS)" -ldflags="$(LDFLAGS)" -o servicegraph .

dist: ## Build the release archives of the default binary for every platform into dist/, with checksums
	scripts/dist.sh "$(VERSION)" dist

test-media: ## Run all Go tests with the media build tags
	CGO_ENABLED=1 go test -tags "$(MEDIA_TAGS)" ./...

# ─── Single-platform Docker targets ──────────────────────────────────────────

docker-build: ## Build a single-arch Docker image for the current platform
	podman build --build-arg VERSION=$(VERSION) --tag $(IMAGE_NAME):$(IMAGE_TAG)  --tag $(IMAGE_NAME):latest  .

docker-build-media: ## Build a single-arch Docker image of the media variant (H.264, libjpeg-turbo)
	podman build --build-arg VERSION=$(VERSION) --file Dockerfile.media --tag $(IMAGE_NAME):$(IMAGE_TAG)-media  --tag $(IMAGE_NAME):latest-media  .

docker-push: ## Push the single-arch image to the registry
	docker push $(IMAGE_NAME):$(IMAGE_TAG)
	docker push $(IMAGE_NAME):latest

# ─── Multi-arch Docker targets (requires buildx) ─────────────────────────────

setup-buildx: ## Create (or reuse) a multi-arch buildx builder instance
	@if ! docker buildx inspect $(BUILDER_NAME) > /dev/null 2>&1; then \
		docker buildx create \
			--name $(BUILDER_NAME) \
			--driver docker-container \
			--bootstrap; \
	fi
	docker buildx use $(BUILDER_NAME)

## Build multi-arch image and load it into the local Docker daemon (single platform only).
## Use docker-buildx-push to build & push all platforms at once.
docker-buildx: setup-buildx ## Build multi-arch image (local load, single arch only)
	docker buildx build \
		--builder $(BUILDER_NAME) \
		--build-arg VERSION=$(VERSION) \
		--platform linux/$(shell go env GOARCH) \
		--tag $(IMAGE_NAME):$(IMAGE_TAG) \
		--tag $(IMAGE_NAME):latest \
		--load \
		.

docker-buildx-push: setup-buildx ## Build multi-arch image and push to registry ($(PLATFORMS))
	docker buildx build \
		--builder $(BUILDER_NAME) \
		--build-arg VERSION=$(VERSION) \
		--platform $(PLATFORMS) \
		--tag $(IMAGE_NAME):$(IMAGE_TAG) \
		--tag $(IMAGE_NAME):latest \
		--push \
		.

docker-buildx-push-media: setup-buildx ## Build the multi-arch media image and push to registry ($(PLATFORMS))
	docker buildx build \
		--builder $(BUILDER_NAME) \
		--build-arg VERSION=$(VERSION) \
		--file Dockerfile.media \
		--platform $(PLATFORMS) \
		--tag $(IMAGE_NAME):$(IMAGE_TAG)-media \
		--tag $(IMAGE_NAME):latest-media \
		--push \
		.

# ─── Documentation site ──────────────────────────────────────────────────────
# Built from README.md and examples/*/README.md (see docs/mkdocs.yml), in a virtual
# environment of its own.

DOCS_VENV ?= .venv-docs

docs-install: ## Install the tools of the documentation site in $(DOCS_VENV)
	python3 -m venv $(DOCS_VENV)
	$(DOCS_VENV)/bin/pip install -q -r docs/requirements.txt

docs-serve: docs-install ## Preview the documentation site at http://127.0.0.1:8000, reloading on changes
	NO_MKDOCS_2_WARNING=1 $(DOCS_VENV)/bin/mkdocs serve -f docs/mkdocs.yml

docs-build: docs-install ## Build the documentation site into site/, failing on broken links
	NO_MKDOCS_2_WARNING=1 $(DOCS_VENV)/bin/mkdocs build --strict -f docs/mkdocs.yml

# ─── Cleanup ─────────────────────────────────────────────────────────────────

clean: ## Remove the local binary and Docker builder
	rm -f servicegraph
	rm -rf site dist
	-docker buildx rm $(BUILDER_NAME) 2>/dev/null || true
