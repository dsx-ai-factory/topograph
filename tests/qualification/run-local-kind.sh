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

# Runs run-qualification-test.sh on a local kind cluster with KWOK nodes and the
# simulated AWS provider (values.qualification-kwok.yaml), so the qualification scripts
# can be tried without a cloud account. By default it tests the image named in
# image.env, the one a CI system tests, which the cluster pulls from the registry.
# With --local-image it builds and loads the image from this checkout instead, the
# way the kind CI job does (.github/workflows/k8s-test.yaml).
#
# Usage: run-local-kind.sh [--model FILE] [--local-image] [--skip-build] [--replace-existing] [--keep-cluster]
#   --model FILE         file name in tests/models for the KWOK nodes and the simulator
#                        (default medium.yaml); paths elsewhere are rejected. The
#                        simulator reads the model embedded in the image, so the image
#                        must contain it; use --local-image for a model newer than image.env's
#   --local-image        build the topograph:ci image from this checkout and load it into
#                        kind, instead of the image named in image.env
#   --skip-build         reuse the bin/kwok-nodes (and, with --local-image, the topograph:ci
#                        image) already built
#   --replace-existing   uninstall a Topograph release already on the cluster (e.g.
#                        left by the kind CI steps or a demo) and remove its labels
#   --keep-cluster       keep the cluster when this run created it (to inspect it)
#
# run-qualification-test.sh never touches a Topograph release it did not install, so on a
# reused cluster that has one, this script stops unless --replace-existing is given.
#
# Needs kind, kubectl, helm, jq, go and make, and docker (also for kind). The cluster is named
# topograph (context kind-topograph). A cluster this run creates is deleted on
# exit, pass or fail, unless --keep-cluster is given; a cluster that already
# existed is reused and left running.

set -euo pipefail

usage() {
    echo "usage: $0 [--model FILE] [--local-image] [--skip-build] [--replace-existing] [--keep-cluster]" >&2
    exit 2
}

model="medium.yaml"
build=true
local_image=false
replace_existing=false
keep_cluster=false
while (( $# > 0 )); do
    case "$1" in
        --model) model="${2:-}"; shift 2 || usage ;;
        --local-image) local_image=true; shift ;;
        --skip-build) build=false; shift ;;
        --replace-existing) replace_existing=true; shift ;;
        --keep-cluster) keep_cluster=true; shift ;;
        *) usage ;;
    esac
done

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd -- "$script_dir/../.." && pwd)"
cluster="topograph"
context="kind-${cluster}"
qualification_namespace="${TOPOGRAPH_NAMESPACE:-topograph-qualification}"
image="topograph:ci"
artifacts="${ARTIFACTS:-${repo_root}/localdev/qualification-kind}"  # /localdev/ is git-ignored

cd "$repo_root"

# The KWOK nodes and the simulator must load the same model, and the simulator
# only has the models embedded in the image, so accept a tests/models file name.
if [[ -z "$model" || "$model" == */* || ! -f "tests/models/$model" ]]; then
    echo "ERROR: --model must be the name of a file in tests/models (e.g. medium.yaml), got '$model'" >&2
    exit 2
fi

if [[ "$build" == "true" ]]; then
    echo "==> building bin/kwok-nodes"
    make build TARGETS=kwok-nodes
    if [[ "$local_image" == "true" ]]; then
        echo "==> building image $image"
        docker build --tag "$image" .
    fi
fi

values=""
created_cluster=false
cleanup() {
    rm -f "$values"
    if [[ "$created_cluster" == "true" ]]; then
        if [[ "$keep_cluster" == "true" ]]; then
            echo "==> keeping kind cluster $cluster (--keep-cluster); delete it with: kind delete cluster --name $cluster"
        else
            echo "==> deleting kind cluster $cluster, created by this run"
            kind delete cluster --name "$cluster"
        fi
    fi
}
trap cleanup EXIT

# A failed query is not proof that the cluster is absent: stop rather than
# risk deleting a cluster that already exists on exit.
if ! clusters=$(kind get clusters 2>/dev/null); then
    echo "ERROR: 'kind get clusters' failed; cannot tell whether cluster $cluster exists" >&2
    exit 1
fi
if grep -Fxq "$cluster" <<<"$clusters"; then
    # The release filter below skips the qualification namespace, so an unowned
    # namespace there could hide a foreign release. Refuse it before any node is
    # deleted; absent or created by the test (labelled) is fine.
    if ! ns_out=$(kubectl --context "$context" get namespace "$qualification_namespace" \
        -o jsonpath='{.metadata.labels.topograph\.run/qualification-test}' 2>&1); then
        if ! grep -q 'NotFound' <<<"$ns_out"; then
            echo "ERROR: could not look up namespace $qualification_namespace on $context: $ns_out" >&2
            exit 1
        fi
    elif [[ "$ns_out" != "true" ]]; then
        echo "ERROR: namespace $qualification_namespace exists on $context and was not created by the qualification test." >&2
        echo "Set TOPOGRAPH_NAMESPACE to an unused name, or remove the namespace yourself." >&2
        exit 1
    fi

    # Topograph releases outside run-qualification-test.sh's own namespace, as
    # namespace/name. The status filters are explicit because Helm 3 lists only
    # deployed and failed releases by default, hiding pending ones.
    existing=$(helm list --kube-context "$context" --all-namespaces \
        --deployed --failed --pending --uninstalling -o json |
        jq -r --arg ns "$qualification_namespace" \
            '.[] | select((.chart | startswith("topograph-")) and .namespace != $ns) | "\(.namespace)/\(.name)"')

    # Topograph pods outside the qualification namespace that none of those
    # releases explains, for example an install Argo CD applied: there is no
    # release for --replace-existing to uninstall, so stop before any node is
    # touched. A failed listing stops the script too.
    pods=$(KUBE_CONTEXT="$context" "$repo_root/scripts/find-topograph-pods.sh" \
        --exclude-namespace "$qualification_namespace")
    unmanaged=""
    while IFS=/ read -r pod_ns pod_name; do
        [[ -n "$pod_ns" ]] || continue
        if [[ $'\n'"$existing" != *$'\n'"$pod_ns/"* ]]; then
            unmanaged+="$pod_ns/$pod_name "
        fi
    done <<<"$pods"
    if [[ -n "$unmanaged" ]]; then
        echo "ERROR: Topograph pods run on $context with no Helm release: $unmanaged" >&2
        echo "They maintain node labels this run would remove, and --replace-existing cannot uninstall them." >&2
        echo "Remove that install yourself, or delete the cluster: kind delete cluster --name $cluster" >&2
        exit 1
    fi

    if [[ -n "$existing" ]]; then
        if [[ "$replace_existing" != "true" ]]; then
            echo "ERROR: Topograph is already installed on $context as: $(tr '\n' ' ' <<<"$existing")" >&2
            echo "run-qualification-test.sh would skip every check. Rerun with --replace-existing to uninstall" >&2
            echo "it first, or delete the cluster: kind delete cluster --name $cluster" >&2
            exit 1
        fi
        # Uninstall every release before removing any labels: reset-cluster.sh
        # refuses while Topograph pods of another release are still running.
        while IFS=/ read -r ns name; do
            echo "==> uninstalling existing release $ns/$name"
            KUBE_CONTEXT="$context" TOPOGRAPH_NAMESPACE="$ns" TOPOGRAPH_RELEASE="$name" \
                "$repo_root/scripts/uninstall-topograph.sh"
        done <<<"$existing"
        while IFS=/ read -r ns name; do
            echo "==> removing the labels of the former release $ns/$name"
            KUBE_CONTEXT="$context" TOPOGRAPH_NAMESPACE="$ns" TOPOGRAPH_RELEASE="$name" \
                "$repo_root/scripts/reset-cluster.sh" --keep-annotations
        done <<<"$existing"
    fi

    # Only now that the run is allowed to proceed: a reused cluster may hold
    # KWOK nodes from another model; they would stay selected but get no
    # topology from the simulator.
    echo "==> removing KWOK nodes left from an earlier model"
    kubectl --context "$context" delete nodes -l kwok.x-k8s.io/node=fake --ignore-not-found --wait=true
else
    # Set before creating, so a creation that fails halfway is cleaned up too.
    created_cluster=true
fi

echo "==> creating or reusing kind cluster $cluster with KWOK nodes from $model"
./scripts/create-kind-kwok-cluster.sh --model "$model" --cluster "$cluster"

# The image under test: the local build, loaded into kind, or else the one the
# test reads from image.env (or the environment), which the cluster pulls itself.
if [[ "$local_image" == "true" ]]; then
    echo "==> loading $image into kind"
    kind load docker-image "$image" --name "$cluster"
    # The digest in image.env belongs to another image, so the test ignores it
    # whenever the repository or the tag is set.
    export TOPOGRAPH_IMAGE_REPO="${image%%:*}" TOPOGRAPH_IMAGE_TAG="${image##*:}"
else
    echo "==> using the image from image.env (or TOPOGRAPH_IMAGE_* in the environment)"
fi

# The simulator reads the same model the KWOK nodes came from.
values="$(mktemp)"
sed "s/^\(    modelFileName: \).*/\1${model}/" "$script_dir/values.qualification-kwok.yaml" >"$values"

echo "==> running run-qualification-test.sh; JUnit in $artifacts"
mkdir -p "$artifacts"
KUBE_CONTEXT="$context" \
    ARTIFACTS="$artifacts" \
    TOPOGRAPH_DIAG_DIR="${artifacts}/diagnostics" \
    TOPOGRAPH_VALUES_FILE="$values" \
    TOPOGRAPH_GPU_SELECTOR="kwok.x-k8s.io/node=fake" \
    TOPOGRAPH_KEEP_NODE_ANNOTATIONS=true \
    TOPOGRAPH_CHART_VERSION="" \
    TOPOGRAPH_LABEL_TIMEOUT="${TOPOGRAPH_LABEL_TIMEOUT:-180}" \
    "$script_dir/run-qualification-test.sh"
