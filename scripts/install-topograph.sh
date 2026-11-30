#!/usr/bin/env bash

# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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

# Installs or upgrades Topograph with one values file. With a version, the
# chart comes from TOPOGRAPH_CHART_REPO (default: the public NGC repo); without
# one, from charts/topograph in this checkout.
#
# Environment: KUBE_CONTEXT, TOPOGRAPH_RELEASE, TOPOGRAPH_NAMESPACE,
# TOPOGRAPH_TIMEOUT, TOPOGRAPH_CHART_REPO, and TOPOGRAPH_CHART_USERNAME /
# TOPOGRAPH_CHART_PASSWORD for a private repo such as an NGC staging org.

set -euo pipefail

if (( $# < 1 || $# > 2 )); then
    echo "usage: $0 <values-file> [version]" >&2
    exit 2
fi

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd -- "$script_dir/.." && pwd)"
values_file="$1"
version="${2:-}"

if [[ "$values_file" != /* ]]; then
    values_file="$PWD/$values_file"
fi

if [[ ! -f "$values_file" ]]; then
    echo "values file does not exist: $values_file" >&2
    exit 2
fi

kube_context="${KUBE_CONTEXT:-kind-topograph}"
release="${TOPOGRAPH_RELEASE:-topograph}"
namespace="${TOPOGRAPH_NAMESPACE:-topograph}"
timeout="${TOPOGRAPH_TIMEOUT:-5m}"
chart_repo="${TOPOGRAPH_CHART_REPO:-https://helm.ngc.nvidia.com/nvidia/topograph}"

helm_command=(helm upgrade --install "$release")
if [[ -n "$version" ]]; then
    helm_command+=(topograph --repo "$chart_repo" --version "$version")
    if [[ -n "${TOPOGRAPH_CHART_USERNAME:-}" ]]; then
        helm_command+=(--username "$TOPOGRAPH_CHART_USERNAME" --password "${TOPOGRAPH_CHART_PASSWORD:-}")
    fi
else
    helm_command+=("$repo_root/charts/topograph")
fi

"${helm_command[@]}" \
    --kube-context "$kube_context" \
    --namespace "$namespace" \
    --create-namespace \
    --values "$values_file" \
    --wait \
    --timeout "$timeout"
