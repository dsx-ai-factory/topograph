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

# Uninstalls the Topograph release installed by install-topograph.sh and, with
# --remove-labels, removes the node labels and annotations Topograph writes.
# The chart has no delete hook, so `helm uninstall` alone leaves them on nodes.
# --keep-annotations keeps the two annotations, for clusters where they are
# inputs rather than Topograph output: KWOK nodes from create-kind-kwok-cluster.sh
# carry them from the model, since no node-data-broker runs there.
#
# Removed with --remove-labels, from every node:
#   labels       fabric.topograph.run/tier-<N>, accelerator.topograph.run/domain,
#                accelerator.topograph.run/sub-domain (pkg/topology/topology.go)
#   annotations  topograph.run/instance, topograph.run/region (node-data-broker)
#   plus any keys in TOPOGRAPH_EXTRA_LABEL_KEYS (comma-separated), for
#   deployments that configure their own topology label keys.
#
# Environment: KUBE_CONTEXT, TOPOGRAPH_RELEASE, TOPOGRAPH_NAMESPACE,
# TOPOGRAPH_TIMEOUT, TOPOGRAPH_EXTRA_LABEL_KEYS (same defaults as install-topograph.sh).

set -euo pipefail

usage() {
    echo "usage: $0 [--remove-labels [--keep-annotations]]" >&2
    exit 2
}

remove_labels=false
keep_annotations=false
while (( $# > 0 )); do
    case "$1" in
        --remove-labels) remove_labels=true ;;
        --keep-annotations) keep_annotations=true ;;
        *) usage ;;
    esac
    shift
done
if [[ "$keep_annotations" == "true" && "$remove_labels" != "true" ]]; then
    usage
fi

kube_context="${KUBE_CONTEXT:-kind-topograph}"
release="${TOPOGRAPH_RELEASE:-topograph}"
namespace="${TOPOGRAPH_NAMESPACE:-topograph}"
timeout="${TOPOGRAPH_TIMEOUT:-5m}"
extra_keys="${TOPOGRAPH_EXTRA_LABEL_KEYS:-}"

# Uninstall first, so the engine cannot label nodes again while they are cleaned.
# Only a confirmed missing release is skipped; any other helm error stops here,
# before node metadata is removed while the engine may still be running.
if status_out=$(helm status "$release" --kube-context "$kube_context" --namespace "$namespace" 2>&1); then
    helm uninstall "$release" --kube-context "$kube_context" --namespace "$namespace" \
        --wait --timeout "$timeout"
elif grep -qi 'release: not found' <<<"$status_out"; then
    echo "release $release not found in namespace $namespace; nothing to uninstall"
else
    echo "ERROR: could not query release $release in namespace $namespace: $status_out" >&2
    exit 1
fi

if [[ "$remove_labels" != "true" ]]; then
    exit 0
fi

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
