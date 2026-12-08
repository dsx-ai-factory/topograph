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

# Prints the Topograph pods that are still running, one namespace/pod per line,
# so a caller can tell whether a Topograph it did not install is maintaining node
# labels. It finds pods, not Helm releases, so it also sees an install that has no
# release, such as one rendered and applied by Argo CD. Pods that have finished
# (helm test pods) or are being deleted are ignored.
#
# Exit status: 0 whether or not pods were found; 1 when they could not be listed.
# A failed listing is not "no pods": a caller must stop, not carry on.
#
# usage: find-topograph-pods.sh [--exclude-namespace NAMESPACE]
#
# Environment: KUBE_CONTEXT (default kind-topograph, as install-topograph.sh),
# TOPOGRAPH_POD_SELECTOR (label selector; default the three component names the
# chart sets, which a nameOverride changes).

set -euo pipefail

usage() {
    echo "usage: $0 [--exclude-namespace NAMESPACE]" >&2
    exit 2
}

exclude_namespace=""
while (( $# > 0 )); do
    case "$1" in
        --exclude-namespace)
            (( $# >= 2 )) || usage
            exclude_namespace="$2"
            shift
            ;;
        *) usage ;;
    esac
    shift
done

kube_context="${KUBE_CONTEXT:-kind-topograph}"
selector="${TOPOGRAPH_POD_SELECTOR:-app.kubernetes.io/name in (topograph,node-observer,node-data-broker)}"

err_file="$(mktemp)"
trap 'rm -f "$err_file"' EXIT

if ! pods_json=$(kubectl --context "$kube_context" get pods --all-namespaces -l "$selector" -o json 2>"$err_file"); then
    echo "ERROR: could not list Topograph pods on context $kube_context: $(cat "$err_file")" >&2
    exit 1
fi

jq -r --arg ns "$exclude_namespace" '
    .items[]
    | select(.metadata.deletionTimestamp == null
             and ((.status.phase == "Succeeded" or .status.phase == "Failed") | not)
             and .metadata.namespace != $ns)
    | "\(.metadata.namespace)/\(.metadata.name)"' <<<"$pods_json"
