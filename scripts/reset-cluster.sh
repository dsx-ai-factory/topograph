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

# Removes the node labels and annotations Topograph writes, from every node.
# Run it after uninstall-topograph.sh: the chart has no delete hook, so
# `helm uninstall` leaves them on the nodes. It refuses to run while the release
# is still installed, because the engine would label the nodes again.
#
# Both are removed by default. --keep-annotations keeps the two annotations, for
# clusters where they are inputs rather than Topograph output: KWOK nodes from
# create-kind-kwok-cluster.sh carry them from the model, since no
# node-data-broker runs there.
#
# Removed from every node:
#   labels       fabric.topograph.run/tier-<N>, accelerator.topograph.run/domain,
#                accelerator.topograph.run/sub-domain (pkg/topology/topology.go)
#   annotations  topograph.run/instance, topograph.run/region (node-data-broker)
#   plus any keys in TOPOGRAPH_EXTRA_LABEL_KEYS (comma-separated), for
#   deployments that configure their own topology label keys.
#
# It also refuses while Topograph pods run outside the release's namespace
# (find-topograph-pods.sh): another Topograph, possibly one with no Helm release,
# owns those labels. It waits briefly first, because the pods of a release the
# caller just uninstalled may still be shutting down.
#
# Environment: KUBE_CONTEXT, TOPOGRAPH_RELEASE, TOPOGRAPH_NAMESPACE,
# TOPOGRAPH_EXTRA_LABEL_KEYS (same defaults as install-topograph.sh), and
# TOPOGRAPH_RESET_WAIT (seconds to wait for other pods to go; default 30).

set -euo pipefail

usage() {
    echo "usage: $0 [--keep-annotations]" >&2
    exit 2
}

keep_annotations=false
while (( $# > 0 )); do
    case "$1" in
        --keep-annotations) keep_annotations=true ;;
        *) usage ;;
    esac
    shift
done

kube_context="${KUBE_CONTEXT:-kind-topograph}"
release="${TOPOGRAPH_RELEASE:-topograph}"
namespace="${TOPOGRAPH_NAMESPACE:-topograph}"
extra_keys="${TOPOGRAPH_EXTRA_LABEL_KEYS:-}"

# A confirmed missing release is the only state that is safe to reset; a failed
# query is not proof that the engine is gone.
if status_out=$(helm status "$release" --kube-context "$kube_context" --namespace "$namespace" 2>&1); then
    echo "ERROR: release $release is still installed in namespace $namespace; run uninstall-topograph.sh first" >&2
    exit 1
elif ! grep -qi 'release: not found' <<<"$status_out"; then
    echo "ERROR: could not query release $release in namespace $namespace: $status_out" >&2
    exit 1
fi

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
deadline=$((SECONDS + ${TOPOGRAPH_RESET_WAIT:-30}))
while :; do
    if ! others=$(KUBE_CONTEXT="$kube_context" "$script_dir/find-topograph-pods.sh" --exclude-namespace "$namespace"); then
        echo "ERROR: could not check for other Topograph pods; not removing any labels" >&2
        exit 1
    fi
    [[ -z "$others" ]] && break
    if (( SECONDS >= deadline )); then
        echo "ERROR: Topograph pods still run outside namespace $namespace: $(head -n 3 <<<"$others" | tr '\n' ' ')" >&2
        echo "They maintain these labels; not removing them." >&2
        exit 1
    fi
    sleep 2
done

# A failed node listing must fail the script; an empty list is fine.
nodes=$(kubectl --context "$kube_context" get nodes -o jsonpath='{.items[*].metadata.name}')

# One merge patch per node with each Topograph key set to null.
for node in $nodes; do
    patch=$(kubectl --context "$kube_context" get node "$node" -o json |
        jq -c --arg extra "$extra_keys" --argjson keep "$keep_annotations" '
            ($extra | split(",") | map(select(. != ""))) as $extra
            | (.metadata.labels // {} | keys
                | map(select(startswith("fabric.topograph.run/")
                             or startswith("accelerator.topograph.run/")
                             or (. as $k | any($extra[]; . == $k))))
                | map({(.): null}) | add // {}) as $labels
            | (if $keep then {} else
                (.metadata.annotations // {} | keys
                | map(select(. == "topograph.run/instance" or . == "topograph.run/region"))
                | map({(.): null}) | add // {}) end) as $annotations
            | if ($labels == {} and $annotations == {}) then empty
              else {metadata: {labels: $labels, annotations: $annotations}} end')
    [[ -z "$patch" ]] && continue
    kubectl --context "$kube_context" patch node "$node" --type=merge -p "$patch" >/dev/null
    if [[ "$keep_annotations" == "true" ]]; then
        echo "removed Topograph labels from node $node (annotations kept)"
    else
        echo "removed Topograph labels and annotations from node $node"
    fi
done
