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

# Checks that every selected node carries a Topograph topology label, waiting
# up to --timeout seconds for it to appear. Prints each node's value; exits 0
# when all nodes have the label, 1 when some do not (or no node matches).
#
#   --selector SELECTOR  node label selector (default: all nodes)
#   --label KEY          label to check (default: fabric.topograph.run/tier-0)
#   --timeout SECONDS    how long to wait for the label (default: 0, check once)
#   --interval SECONDS   time between checks while waiting (default: 10)
#
# Environment: KUBE_CONTEXT (default kind-topograph, as install-topograph.sh).

set -euo pipefail

usage() {
    echo "usage: $0 [--selector SELECTOR] [--label KEY] [--timeout SECONDS] [--interval SECONDS]" >&2
    exit 2
}

selector=""
label="fabric.topograph.run/tier-0"
timeout=0
interval=10
while (( $# > 0 )); do
    case "$1" in
        --selector) selector="${2:-}"; shift 2 || usage ;;
        --label) label="${2:-}"; shift 2 || usage ;;
        --timeout) timeout="${2:-}"; shift 2 || usage ;;
        --interval) interval="${2:-}"; shift 2 || usage ;;
        *) usage ;;
    esac
done
[[ -n "$label" && "$timeout" =~ ^[0-9]+$ && "$interval" =~ ^[1-9][0-9]*$ ]] || usage

kube_context="${KUBE_CONTEXT:-kind-topograph}"
selector_args=()
if [[ -n "$selector" ]]; then
    selector_args=(-l "$selector")
fi

# Prints name<TAB>value for every selected node; value is empty when unlabeled.
node_values() {
    kubectl --context "$kube_context" get nodes ${selector_args[@]+"${selector_args[@]}"} -o json |
        jq -r --arg key "$label" '.items[] | [.metadata.name, (.metadata.labels[$key] // "")] | @tsv'
}

deadline=$((SECONDS + timeout))
if (( timeout > 0 )); then
    echo "waiting up to ${timeout}s for label $label on nodes ${selector:-(all)}"
fi
while true; do
    values=$(node_values)
    if [[ -z "$values" ]]; then
        missing="no nodes match selector '${selector}'"
    else
        missing=$(awk -F'\t' '$2 == "" { printf "%s ", $1 }' <<<"$values")
    fi
    if [[ -z "$missing" ]]; then
        awk -F'\t' -v key="$label" '{ printf "node %s: %s=%s\n", $1, key, $2 }' <<<"$values"
        exit 0
    fi
    if (( SECONDS >= deadline )); then
        break
    fi
    remaining=$((deadline - SECONDS))
    sleep $(( remaining < interval ? remaining : interval ))
done

if [[ -z "$values" ]]; then
    echo "ERROR: $missing"
else
    echo "ERROR: label $label missing on nodes: ${missing% }"
fi
exit 1
