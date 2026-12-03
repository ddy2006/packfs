# packfs CLI image. Build context is the repository root (../..).
IMAGE_NAME ?= packfs/cli
VERSION ?= 0.1.0
DOCKER ?= docker

.PHONY: build rebuild push clean shell check

build: check
	DOCKER_BUILDKIT=1 $(DOCKER) build \
		--build-arg VERSION=$(VERSION) \
		-f Dockerfile \
		-t $(IMAGE_NAME):latest \
		-t $(IMAGE_NAME):$(VERSION) \
		../..

rebuild: check
	DOCKER_BUILDKIT=1 $(DOCKER) build \
		--no-cache \
		--build-arg VERSION=$(VERSION) \
		-f Dockerfile \
		-t $(IMAGE_NAME):latest \
		-t $(IMAGE_NAME):$(VERSION) \
		../..

push: build
	$(DOCKER) push $(IMAGE_NAME):latest
	$(DOCKER) push $(IMAGE_NAME):$(VERSION)
	date

clean:
	$(DOCKER) rmi $(IMAGE_NAME):latest $(IMAGE_NAME):$(VERSION) 2>/dev/null || true

shell: build
	$(DOCKER) run --rm -it --entrypoint bash $(IMAGE_NAME):latest

check:
	@for f in scripts/*.sh; do bash -n "$$f"; done
