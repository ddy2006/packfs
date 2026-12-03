# astro example image. The CLI image is built from build/cli first.
IMAGE_NAME ?= packfs/astro
VERSION ?= 0.1.0
CLI_IMAGE ?= packfs/cli:latest
DOCKER ?= docker

.PHONY: cli build rebuild run run-ec test shell clean

cli:
	$(MAKE) -C ../../build/cli build

build: cli
	DOCKER_BUILDKIT=1 $(DOCKER) build \
		--build-arg CLI_IMAGE=$(CLI_IMAGE) \
		--build-arg VERSION=$(VERSION) \
		-f Dockerfile \
		-t $(IMAGE_NAME):latest \
		-t $(IMAGE_NAME):$(VERSION) \
		.

rebuild: cli
	DOCKER_BUILDKIT=1 $(DOCKER) build \
		--no-cache \
		--build-arg CLI_IMAGE=$(CLI_IMAGE) \
		--build-arg VERSION=$(VERSION) \
		-f Dockerfile \
		-t $(IMAGE_NAME):latest \
		-t $(IMAGE_NAME):$(VERSION) \
		.

run: build
	mkdir -p data
	$(DOCKER) run --rm \
		-v "$$(pwd):/work" \
		-e DATA_ROOT=/work/data \
		$(IMAGE_NAME):latest bash full-pipeline.sh

run-ec: build
	@test -n "$$PACKFS_PG_URL" || { echo "PACKFS_PG_URL is required for run-ec"; exit 1; }
	mkdir -p data
	$(DOCKER) run --rm \
		--add-host=host.docker.internal:host-gateway \
		-v "$$(pwd):/work" \
		-e DATA_ROOT=/work/data \
		-e PACKFS_PG_URL="$$PACKFS_PG_URL" \
		$(IMAGE_NAME):latest bash full-pipeline.sh --with-ec

test: build
	PACKFS_TEST_IMAGE=$(IMAGE_NAME):latest PACKFS_TEST_SKIP_BUILD=1 ./docker-test.sh

shell: build
	$(DOCKER) run --rm -it \
		--entrypoint bash \
		-v "$$(pwd):/work" \
		-e DATA_ROOT=/work/data \
		$(IMAGE_NAME):latest

clean:
	$(DOCKER) rmi $(IMAGE_NAME):latest $(IMAGE_NAME):$(VERSION) 2>/dev/null || true
