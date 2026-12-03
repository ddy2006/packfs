# astro example image: reuse the packfs CLI image and keep the existing
# host-side invocation style (`bash full-pipeline.sh`).
#
# Build context is examples/astro; see Makefile.
ARG CLI_IMAGE=packfs/cli:latest
FROM ${CLI_IMAGE}

ARG VERSION=dev

LABEL maintainer="wukaichao@gmail.com" \
      version="${VERSION}" \
      description="packfs astro example runner"

# full-pipeline.sh uses python3 for JSON parsing; it uses shasum for the
# recovery checksum check.
RUN apt-get update && apt-get install -y --no-install-recommends \
        python3 \
        libdigest-sha-perl \
    && apt-get clean \
    && rm -rf /var/lib/apt/lists/* /tmp/* /var/tmp/*

COPY . /opt/packfs/examples/astro
RUN chmod +x /opt/packfs/examples/astro/*.sh

WORKDIR /opt/packfs/examples/astro

# Keep the existing script call; data is externalized so it can be mounted.
ENV DATA_ROOT=/work/data

# Direct `docker run ... packfs/astro:latest` runs the dataset-only pipeline.
# For the full arcset/EC flow, call `bash full-pipeline.sh --with-ec`.
CMD ["bash", "full-pipeline.sh"]
