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

# Real-provider qualification test for Topograph, meant to run from a CI
# system: it reads KUBECONFIG, writes JUnit XML to $ARTIFACTS and exits non-zero
# when a check fails. It installs the pinned chart and image, checks that every
# GPU node gets topology labels, and removes everything it created. See README.md.
#
# Usage: run-qualification-test.sh                 # full run, JUnit in $ARTIFACTS
#        run-qualification-test.sh --cleanup-only  # remove a release/labels left behind

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
# shellcheck source=junit.sh
source "${SCRIPT_DIR}/junit.sh"

# Read by scripts/install-topograph.sh, uninstall-topograph.sh and reset-cluster.sh too.
export TOPOGRAPH_NAMESPACE="${TOPOGRAPH_NAMESPACE:-topograph-qualification}"
export TOPOGRAPH_RELEASE="${TOPOGRAPH_RELEASE:-topograph}"
NAMESPACE="$TOPOGRAPH_NAMESPACE"
RELEASE="$TOPOGRAPH_RELEASE"
CHART_REPO="${TOPOGRAPH_CHART_REPO:-https://helm.ngc.nvidia.com/nvidia/topograph}"
CHART_VERSION="${TOPOGRAPH_CHART_VERSION:-}"    # empty: chart from this checkout
# The image comes from the environment, else from image.env next to this script,
# which names the image under test; see that file. The three values describe one
# image, so setting TOPOGRAPH_IMAGE_REPO or TOPOGRAPH_IMAGE_TAG means the file
# is not used at all: its digest would not match another image.
IMAGE_ENV_FILE="${TOPOGRAPH_IMAGE_ENV_FILE:-${SCRIPT_DIR}/image.env}"
# Prints the value of KEY=value from image.env without executing the file.
image_env_default() {
    [[ -f "$IMAGE_ENV_FILE" ]] || return 0
    [[ -z "${TOPOGRAPH_IMAGE_REPO:-}${TOPOGRAPH_IMAGE_TAG:-}" ]] || return 0
    sed -n "s/^$1=//p" "$IMAGE_ENV_FILE" | tail -n 1 | sed -e 's/[[:space:]]*#.*$//' -e 's/^["'\'']//' -e 's/["'\'']$//'
}
IMAGE_REPO="${TOPOGRAPH_IMAGE_REPO:-$(image_env_default TOPOGRAPH_IMAGE_REPO)}"
IMAGE_TAG="${TOPOGRAPH_IMAGE_TAG:-$(image_env_default TOPOGRAPH_IMAGE_TAG)}"
IMAGE_DIGEST="${TOPOGRAPH_IMAGE_DIGEST:-$(image_env_default TOPOGRAPH_IMAGE_DIGEST)}"  # optional; checked against running pods
VALUES_FILE="${TOPOGRAPH_VALUES_FILE:-}"        # default values.qualification-<provider>.yaml
LABEL_TIMEOUT="${TOPOGRAPH_LABEL_TIMEOUT:-600}"
GPU_SELECTOR="${TOPOGRAPH_GPU_SELECTOR:-nvidia.com/gpu.present=true}"
# true where topograph.run/instance and /region are inputs, not Topograph output (KWOK).
KEEP_NODE_ANNOTATIONS="${TOPOGRAPH_KEEP_NODE_ANNOTATIONS:-false}"
DIAG_DIR="${TOPOGRAPH_DIAG_DIR:-${CI_PROJECT_DIR:-$PWD}/artifacts/topograph}"
# Label this script puts on the namespace it creates. The namespace is deleted
# only when it carries the label, so a namespace that existed before is never removed.
OWNER_LABEL="topograph.run/qualification-test"

CHECKS=(test_install_healthy test_labels_present)

STATE_DIR="$(mktemp -d)"
export STATE_DIR
CLEANUP_ARMED=false

log() { echo "[$(date -u +%H:%M:%S)] $*"; }
# Every kubectl and helm call goes to KUBE_CONTEXT, the context the scripts in
# scripts/ use, even when the kubeconfig's current context is another cluster.
kubectl() { command kubectl --context "$KUBE_CONTEXT" "$@"; }
helm() { command helm --kube-context "$KUBE_CONTEXT" "$@"; }
# junit.sh reports the last output line that mentions an error as the failure message.
fail() { echo "ERROR: $*"; exit 1; }

gpu_nodes() {
    kubectl get nodes -l "$GPU_SELECTOR" -o jsonpath='{.items[*].metadata.name}'
}

# The provider comes from CLOUD_PROVIDER when it is set, else from the
# scheme of the first GPU node's spec.providerID (aws:///…, gce://…).
detect_provider() {
    if [[ -n "${CLOUD_PROVIDER:-}" ]]; then
        echo "${CLOUD_PROVIDER}"
        return
    fi
    local pid
    pid=$(kubectl get nodes -l "$GPU_SELECTOR" -o jsonpath='{.items[0].spec.providerID}' 2>/dev/null || true)
    echo "${pid%%:*}"
}

# A Topograph outside our namespace belongs to someone else: we must not
# uninstall it or strip the labels it maintains. Prints the first one found, as
# "Helm release NAMESPACE/NAME" or "pod NAMESPACE/NAME", and nothing when there
# is none. Returns 1 when a lookup fails: that must not be read as "none", or the
# cleanup could strip the labels of a Topograph we could not see.
#
# Two lookups, because an install that Argo CD renders and applies has no Helm
# release: Helm releases first, then running Topograph pods. The status filters
# are explicit because Helm 3 lists only deployed and failed releases by
# default, which hides a pending-install/upgrade/rollback release whose old pods
# may still be running and maintaining the labels.
foreign_topograph() {
    local releases first pods
    if ! releases=$(helm list --all-namespaces --deployed --failed --pending --uninstalling -o json \
        2>"$STATE_DIR/helm-list.err"); then
        log "ERROR: could not list Helm releases: $(cat "$STATE_DIR/helm-list.err")"
        return 1
    fi
    first=$(jq -r --arg ns "$NAMESPACE" \
        '.[] | select((.chart | startswith("topograph-")) and .namespace != $ns) | "\(.namespace)/\(.name)"' \
        <<<"$releases" | head -n 1)
    if [[ -n "$first" ]]; then
        echo "Helm release $first"
        return 0
    fi

    # The helper reports its own error on stderr.
    pods=$("${REPO_ROOT}/scripts/find-topograph-pods.sh" --exclude-namespace "$NAMESPACE") || return 1
    first=$(head -n 1 <<<"$pods")
    if [[ -n "$first" ]]; then
        echo "pod $first"
    fi
}

# Prints absent, owned (created by this script) or unowned. A failed lookup
# prints nothing and returns 1: it must not be read as "absent", or an
# unowned namespace could be cleaned up.
namespace_state() {
    local out
    if out=$(kubectl get namespace "$NAMESPACE" \
        -o jsonpath="{.metadata.labels.${OWNER_LABEL//./\\.}}" 2>&1); then
        if [[ "$out" == "true" ]]; then echo owned; else echo unowned; fi
    elif grep -q 'NotFound' <<<"$out"; then
        echo absent
    else
        log "ERROR: could not look up namespace $NAMESPACE: $out"
        return 1
    fi
}

# scripts/uninstall-topograph.sh uninstalls first, so the engine cannot
# re-label nodes, then scripts/reset-cluster.sh sets every Topograph label and
# annotation to null on every node, as NVSentinel's reset_dry_run_node_state
# does. Returns non-zero when either fails, and then keeps the namespace so the
# release can be inspected; run --cleanup-only again, or remove the labels by
# hand (see README.md).
cleanup() {
    log "cleanup: uninstalling release $RELEASE from namespace $NAMESPACE and removing Topograph node labels"
    local -a flags=()
    if [[ "$KEEP_NODE_ANNOTATIONS" == "true" ]]; then
        flags+=(--keep-annotations)
    fi
    if ! "${REPO_ROOT}/scripts/uninstall-topograph.sh"; then
        log "ERROR: uninstall-topograph.sh failed; namespace $NAMESPACE and node labels may be left behind"
        return 1
    fi
    if ! "${REPO_ROOT}/scripts/reset-cluster.sh" ${flags[@]+"${flags[@]}"}; then
        log "ERROR: reset-cluster.sh failed; node labels may be left behind"
        return 1
    fi
    local state
    state=$(namespace_state) || return 1
    if [[ "$state" == "owned" ]]; then
        kubectl delete namespace "$NAMESPACE" --ignore-not-found --wait=true --timeout=5m >/dev/null ||
            { log "ERROR: could not delete namespace $NAMESPACE"; return 1; }
    fi
}

# Cleanup failure makes the run fail, but never hides an earlier failure.
on_exit() {
    local rc=$?
    if [[ "$CLEANUP_ARMED" == "true" ]]; then
        cleanup || { [[ $rc -ne 0 ]] || rc=1; }
    fi
    rm -rf "$STATE_DIR"
    exit "$rc"
}

skip_all() {
    local reason=$1 check
    for check in "${CHECKS[@]}"; do
        junit_test "$check" junit_skip_test "$reason"
    done
}

record_nodes() {
    kubectl get nodes -l "$GPU_SELECTOR" -o json >"$STATE_DIR/nodes.json"
    log "GPU nodes: $(jq -r '[.items[].metadata.name] | join(" ")' "$STATE_DIR/nodes.json")"
}

test_install() {
    [[ -n "$IMAGE_REPO" && -n "$IMAGE_TAG" ]] || fail "no image to test: set TOPOGRAPH_IMAGE_REPO and TOPOGRAPH_IMAGE_TAG, or fill in $IMAGE_ENV_FILE"

    # install-topograph.sh takes one values file, so add the image to a copy,
    # as demos/tas-lab/setup/topograph.sh does.
    local values="$STATE_DIR/values.yaml"
    if grep -Eq '^image:' "$VALUES_FILE"; then
        fail "$VALUES_FILE must not set image; run-qualification-test.sh adds it"
    fi
    cp "$VALUES_FILE" "$values"
    printf '\nimage:\n  repository: %s\n  tag: "%s"\n' "$IMAGE_REPO" "$IMAGE_TAG" >>"$values"

    # Created with the ownership label in one request, so a failure in between
    # cannot leave a namespace that cleanup does not recognise as ours.
    kubectl create -f - >/dev/null <<NSEOF
apiVersion: v1
kind: Namespace
metadata:
  name: ${NAMESPACE}
  labels:
    ${OWNER_LABEL}: "true"
NSEOF

    log "installing chart ${CHART_VERSION:-from this checkout} with image ${IMAGE_REPO}:${IMAGE_TAG}"
    TOPOGRAPH_TIMEOUT=10m TOPOGRAPH_CHART_REPO="$CHART_REPO" \
        "${REPO_ROOT}/scripts/install-topograph.sh" "$values" "$CHART_VERSION"

    helm test "$RELEASE" --namespace "$NAMESPACE" --timeout 5m

    # The chart takes a tag only, so the digest the RC was approved with is
    # checked on the running pods instead of being passed to Helm.
    if [[ -n "$IMAGE_DIGEST" ]]; then
        local ids id
        ids=$(kubectl --namespace "$NAMESPACE" get pods --field-selector=status.phase=Running \
            -l "app.kubernetes.io/instance=${RELEASE}" \
            -o jsonpath='{range .items[*].status.containerStatuses[*]}{.imageID}{"\n"}{end}')
        [[ -n "$ids" ]] || fail "no running Topograph pods to check the image digest on"
        while read -r id; do
            [[ "$id" == *"@${IMAGE_DIGEST}" ]] || fail "pod runs ${id}, expected digest ${IMAGE_DIGEST}"
        done <<<"$ids"
        log "all Topograph pods run ${IMAGE_DIGEST}"
    fi

    touch "$STATE_DIR/installed"
}

collect_diagnostics() {
    mkdir -p "$DIAG_DIR"
    {
        helm status "$RELEASE" --namespace "$NAMESPACE" || true
        kubectl --namespace "$NAMESPACE" get all -o wide || true
        kubectl --namespace "$NAMESPACE" get events --sort-by=.lastTimestamp || true
    } >"$DIAG_DIR/release.txt" 2>&1
    kubectl --namespace "$NAMESPACE" logs "deployment/${RELEASE}" --all-containers --tail=-1 \
        >"$DIAG_DIR/api-server.log" 2>&1 || true
    kubectl --namespace "$NAMESPACE" logs -l "app.kubernetes.io/instance=${RELEASE}" --all-containers \
        --prefix --tail=-1 >"$DIAG_DIR/all-pods.log" 2>&1 || true
    kubectl get nodes -l "$GPU_SELECTOR" -o yaml >"$DIAG_DIR/gpu-nodes.yaml" 2>&1 || true
    log "diagnostics written to $DIAG_DIR"
}

main() {
    # install-topograph.sh, uninstall-topograph.sh and reset-cluster.sh default to kind-topograph.
    export KUBE_CONTEXT="${KUBE_CONTEXT:-$(command kubectl config current-context)}"

    if [[ "${1:-}" == "--cleanup-only" ]]; then
        local foreign
        foreign=$(foreign_topograph) || fail "cannot tell whether Topograph is installed elsewhere; not removing any node labels"
        [[ -z "$foreign" ]] || fail "Topograph is installed as ${foreign}; not removing the labels it maintains"
        local state
        state=$(namespace_state) || fail "cannot tell who owns namespace $NAMESPACE; not touching it"
        if [[ "$state" == "unowned" ]]; then
            fail "namespace $NAMESPACE exists and was not created by this test; not touching it"
        fi
        cleanup
        exit $?
    fi

    # shellcheck disable=SC2034 # read by junit.sh
    JUNIT_SUITE=topograph-qualification
    trap on_exit EXIT

    PROVIDER=$(detect_provider)
    log "provider: ${PROVIDER:-unknown}, namespace: $NAMESPACE, GPU selector: $GPU_SELECTOR"

    VALUES_FILE="${VALUES_FILE:-${SCRIPT_DIR}/values.qualification-${PROVIDER}.yaml}"

    if [[ ! -f "$VALUES_FILE" ]]; then
        skip_all "no Topograph qualification values for provider '${PROVIDER:-unknown}'"
        junit_finish
        return
    fi

    local other
    if ! other=$(foreign_topograph); then
        junit_test test_install_healthy fail \
            "cannot tell whether Topograph is already installed elsewhere; not touching the cluster"
        junit_finish
        return
    fi
    if [[ -n "$other" ]]; then
        skip_all "Topograph is already installed (${other}); leaving it untouched"
        junit_finish
        return
    fi

    if [[ -z "$(gpu_nodes)" ]]; then
        junit_test test_install_healthy fail "no nodes match ${GPU_SELECTOR}"
        junit_finish
        return
    fi

    # The test creates NAMESPACE and deletes it on exit, so it must not exist
    # unless an earlier run of this test left it.
    local ns_state
    if ! ns_state=$(namespace_state); then
        junit_test test_install_healthy fail "cannot tell who owns namespace $NAMESPACE; not touching it"
        junit_finish
        return
    fi
    if [[ "$ns_state" == "unowned" ]]; then
        junit_test test_install_healthy fail \
            "namespace $NAMESPACE already exists and was not created by this test; set TOPOGRAPH_NAMESPACE to an unused name"
        junit_finish
        return
    fi

    # Clear what an earlier, cancelled run left, as the validator clears a
    # leftover Certification before creating its own; then always clean up.
    # A reset that fails could leave old labels that make the checks pass.
    CLEANUP_ARMED=true
    log "removing anything an earlier run left behind"
    if ! cleanup; then
        junit_test test_install_healthy fail "could not reset an earlier run: old Topograph labels may remain"
        junit_finish
        return
    fi

    record_nodes

    junit_test test_install_healthy test_install

    # A tier label on every GPU node shows the whole chain worked: node-data-broker
    # read the instance and region, the API server called the provider's topology
    # API with its credentials, and the k8s engine labeled the node. The same check
    # works for every provider; when it fails, the diagnostics show which step broke.
    # check-topograph-labels.sh retries every 10s until LABEL_TIMEOUT.
    if [[ -f "$STATE_DIR/installed" ]]; then
        junit_test test_labels_present "${REPO_ROOT}/scripts/check-topograph-labels.sh" \
            --selector "$GPU_SELECTOR" --timeout "$LABEL_TIMEOUT"
    else
        junit_test test_labels_present junit_skip_test "Topograph is not installed; see test_install_healthy"
    fi

    collect_diagnostics
    junit_finish
}

main "$@"
