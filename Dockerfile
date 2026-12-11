# SPDX-FileCopyrightText: Copyright (c) 2024 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
# http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Base images are pinned by digest; Dependabot's docker ecosystem
# (.github/dependabot.yml) keeps the tag and digest pairs current.
FROM golang:1.27.4@sha256:5f1b98fa02fe396ebce2a0227a0e08309e11792915b9dd2e1f71053d7e7e6666 AS builder

WORKDIR /go/src/github.com/dsx-ai-factory/topograph
COPY . .

ARG TARGETOS
ARG TARGETARCH
# Version to stamp into the binaries, resolved on the host by make image-build
# and make docker-buildx. When it is empty or unknown, make resolves the version
# from the git metadata in the build context instead.
ARG GIT_REF

RUN if [ -n "${GIT_REF}" ] && [ "${GIT_REF}" != unknown ]; then \
      make GIT_REF="${GIT_REF}" build-${TARGETOS}-${TARGETARCH}; \
    else \
      unset GIT_REF; make build-${TARGETOS}-${TARGETARCH}; \
    fi

FROM ubuntu:24.04@sha256:261d8cb462e9e7dba34577fd5e443220b1d9cc650157958bbab4523a5c5124e2

# Match the host lldpd version; the default allows Ubuntu package fixes.
ARG LLDP_VERSION=1.0.18-*

# lldpctl points to lldpcli; change its mode from 4750 to 0755 for the non-root
# broker. Socket access still requires the appropriate supplementalGroups.
# wget serves the helm test probes. Ubuntu splits the InfiniBand utilities out
# of rdma-core.
# The upgrade applies the Ubuntu updates published after the pinned base image
# was built, so a rebuild picks up fixes for packages from the base image.
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get upgrade -y --no-install-recommends \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        ca-certificates \
        wget \
        rdma-core \
        ibverbs-utils \
        infiniband-diags \
        "lldpd=${LLDP_VERSION}" \
    && chmod 0755 /usr/sbin/lldpcli \
    && lldpctl -v \
    && command -v ibnetdiscover \
    && rm -rf /var/lib/apt/lists/*

COPY --from=builder /go/src/github.com/dsx-ai-factory/topograph/bin/* /usr/local/bin/

LABEL org.opencontainers.image.documentation="https://github.com/dsx-ai-factory/topograph/blob/main/docs/overview.md" \
    org.opencontainers.image.authors="NVIDIA CORPORATION" \
    org.opencontainers.image.vendor="NVIDIA"
