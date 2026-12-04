# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

FROM debian:13-slim
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    bc bison build-essential ca-certificates curl debian-archive-keyring \
    e2fsprogs fakechroot fakeroot flex libelf-dev libssl-dev mmdebstrap patch \
    python3 rsync xz-utils zstd && rm -rf /var/lib/apt/lists/*
WORKDIR /src
