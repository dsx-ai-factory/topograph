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

# Uninstalls the Topograph release installed by install-topograph.sh.
# The chart has no delete hook, so `helm uninstall` alone leaves the node labels
# and annotations Topograph wrote; run reset-cluster.sh afterwards to remove them.
# A release that is already gone is not an error; any other helm error is.
#
# Environment: KUBE_CONTEXT, TOPOGRAPH_RELEASE, TOPOGRAPH_NAMESPACE,
# TOPOGRAPH_TIMEOUT (same defaults as install-topograph.sh).

set -euo pipefail

if (( $# > 0 )); then
    echo "usage: $0" >&2
    exit 2
fi

kube_context="${KUBE_CONTEXT:-kind-topograph}"
release="${TOPOGRAPH_RELEASE:-topograph}"
namespace="${TOPOGRAPH_NAMESPACE:-topograph}"
timeout="${TOPOGRAPH_TIMEOUT:-5m}"

# Only a confirmed missing release is skipped; any other helm error stops here.
if status_out=$(helm status "$release" --kube-context "$kube_context" --namespace "$namespace" 2>&1); then
    helm uninstall "$release" --kube-context "$kube_context" --namespace "$namespace" \
        --wait --timeout "$timeout"
elif grep -qi 'release: not found' <<<"$status_out"; then
    echo "release $release not found in namespace $namespace; nothing to uninstall"
else
    echo "ERROR: could not query release $release in namespace $namespace: $status_out" >&2
    exit 1
fi
