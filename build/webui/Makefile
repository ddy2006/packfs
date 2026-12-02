IMAGE_NAME ?= packfs/webui
VERSION ?= 0.1.0

.PHONY: build rebuild push clean

build:
	DOCKER_BUILDKIT=1 docker build \
		--build-arg VERSION=$(VERSION) \
		-f Dockerfile \
		-t $(IMAGE_NAME):latest \
		../..

rebuild:
	DOCKER_BUILDKIT=1 docker build \
		--no-cache \
		--build-arg VERSION=$(VERSION) \
		-f Dockerfile \
		-t $(IMAGE_NAME):latest \
		../..

push: build
	docker push $(IMAGE_NAME):latest
	date

clean:
	docker rmi $(IMAGE_NAME):latest 2>/dev/null || true
