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


# Tests for scripts/checkov-inject-skips.sh and .checkov-skips.yaml.
# Usage: checkov-inject-skips_test.sh   (run from anywhere; needs yq v4 and helm)
#
# Part 1 runs the script against small hand-written manifests: selection by
# kind, match, variant and when, and the stale-entry failure.
# Part 2 renders the real chart and checks every entry in .checkov-skips.yaml:
# each one must skip at least one resource, and each `when` must turn the skip
# off in a render where its justification no longer holds.

set -uo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
script="${root}/scripts/checkov-inject-skips.sh"
skips="${root}/.checkov-skips.yaml"
chart="${root}/charts/topograph"
work=$(mktemp -d)
trap 'rm -rf "${work}"' EXIT

failures=0
pass() { echo "ok   - $1"; }
fail() { echo "FAIL - $1"; failures=$((failures + 1)); }

# annotation <dir> <kind> <name-regex> <check>: print the skip annotation of
# every matching resource under dir, one line each.
annotation() {
  local dir=$1 kind=$2 name=$3 check=$4 f
  while IFS= read -r f; do
    KIND="${kind}" NAME="${name}" KEY="checkov.io/skip-${check}" \
      yq 'select(.kind == strenv(KIND) and (.metadata.name | test(strenv(NAME)))) | .metadata.annotations[strenv(KEY)] // "none"' "${f}"
  done < <(grep -rlE "^kind: ${kind}\$" "${dir}" 2>/dev/null)
}

# expect_skipped / expect_not_skipped <desc> <dir> <kind> <name-regex> <check>
expect_skipped() {
  local out
  out=$(annotation "${2}" "${3}" "${4}" "${5}")
  if [ -n "${out}" ] && ! grep -qx none <<<"${out}"; then pass "$1"; else fail "$1 (got: ${out:-no resource})"; fi
}
expect_not_skipped() {
  local out
  out=$(annotation "${2}" "${3}" "${4}" "${5}")
  if [ -n "${out}" ] && ! grep -qv '^none$' <<<"${out}"; then pass "$1"; else fail "$1 (got: ${out:-no resource})"; fi
}

# ---------------------------------------------------------------- part 1

manifest() { # file kind name [extra yaml under spec]
  mkdir -p "$(dirname "$1")"
  printf 'apiVersion: v1\nkind: %s\nmetadata:\n  name: %s\nspec:\n  automount: %s\n' "$2" "$3" "${4:-true}" >"$1"
}

fx="${work}/fixture"
manifest "${fx}/alpha/a.yaml" Deployment web true
manifest "${fx}/alpha/b.yaml" Deployment worker false
manifest "${fx}/beta/a.yaml" Deployment web true
manifest "${fx}/beta/c.yaml" Pod web true
cat >"${work}/fixture-skips.yaml" <<'YAML'
skips:
  - kind: Deployment
    match: '.metadata.name == "web"'
    when: '.spec.automount == true'
    checks:
      CKV_A: reason a
  - kind: Deployment
    when: '.spec.automount == true'
    checks:
      CKV_B: reason b
  - kind: Deployment
    variant: beta
    match: '.metadata.name == "web"'
    checks:
      CKV_C: reason c
YAML
"${script}" "${fx}" "${work}/fixture-skips.yaml" >/dev/null 2>&1 && pass "script exits 0 when every entry selects a resource" || fail "script exits 0 when every entry selects a resource"

expect_skipped "match and when select web in alpha" "${fx}/alpha" Deployment '^web$' CKV_A
expect_skipped "match and when select web in beta" "${fx}/beta" Deployment '^web$' CKV_A
expect_not_skipped "match leaves worker alone" "${fx}/alpha" Deployment '^worker$' CKV_A
expect_skipped "entry without match selects every Deployment whose when holds" "${fx}/alpha" Deployment '^web$' CKV_B
expect_not_skipped "when false gives no skip" "${fx}/alpha" Deployment '^worker$' CKV_B
expect_skipped "variant restricts an entry to beta" "${fx}/beta" Deployment '^web$' CKV_C
expect_not_skipped "variant leaves alpha alone" "${fx}/alpha" Deployment '^web$' CKV_C
expect_not_skipped "kind leaves a Pod of the same name alone" "${fx}/beta" Pod '^web$' CKV_A

cat >"${work}/stale-skips.yaml" <<'YAML'
skips:
  - kind: Deployment
    match: '.metadata.name == "renamed-away"'
    checks:
      CKV_A: reason
YAML
if "${script}" "${fx}" "${work}/stale-skips.yaml" >/dev/null 2>&1; then
  fail "an entry that selects no resource fails the run"
else
  pass "an entry that selects no resource fails the run"
fi

# ---------------------------------------------------------------- part 2

if ! command -v helm >/dev/null; then
  echo "SKIP - helm not found; skipping the real-chart tests"
else
  render() { # outdir name [helm args...]
    local out=$1 name=$2
    shift 2
    helm template topograph "${chart}" --namespace topograph "$@" --output-dir "${out}/${name}" >/dev/null
  }

  # Every CI variant: the defaults and each example values file.
  ci="${work}/ci"
  render "${ci}" values
  for f in "${chart}"/values.*.yaml; do
    render "${ci}" "$(basename "${f}" .yaml)" --values "${f}"
  done

  log="${work}/inject.log"
  if cp -r "${ci}" "${work}/ci-injected" && "${script}" "${work}/ci-injected" "${skips}" >"${log}" 2>&1; then
    pass "every entry in .checkov-skips.yaml selects a resource in the real renders"
  else
    fail "every entry in .checkov-skips.yaml selects a resource in the real renders"
    cat "${log}"
  fi

  # Each entry must skip at least one resource, or its `when` is dead.
  n=$(yq '.skips | length' "${skips}")
  for ((i = 0; i < n; i++)); do
    line=$(sed -n "$((i + 1))p" "${log}")
    applied=$(sed -E 's/.*: ([0-9]+) of [0-9]+ resources skipped$/\1/' <<<"${line}")
    desc="entry $((i + 1)) ($(yq ".skips[${i}].kind" "${skips}"), $(yq ".skips[${i}].checks | keys | join(\",\")" "${skips}")) skips at least one rendered resource"
    if [[ "${applied}" =~ ^[0-9]+$ ]] && [ "${applied}" -gt 0 ]; then pass "${desc}"; else fail "${desc} (log: ${line})"; fi
  done

  inj="${work}/ci-injected"
  op="${inj}/values.k8s.openshift-restricted"
  expect_skipped "OpenShift Node Observer: CKV_K8S_40 skipped while runAsUser is unset" "${op}" Deployment '-node-observer$' CKV_K8S_40
  expect_not_skipped "default Node Observer: CKV_K8S_40 not skipped, it sets a high UID" "${inj}/values" Deployment '-node-observer$' CKV_K8S_40
  expect_skipped "Node Observer: CKV_K8S_38 skipped while it mounts the token" "${inj}/values" Deployment '-node-observer$' CKV_K8S_38
  expect_skipped "API server: CKV_K8S_38 skipped while it mounts the token" "${inj}/values" Deployment '^topograph$' CKV_K8S_38
  expect_skipped "helm test pod healthz: CKV_K8S_8 skipped" "${inj}/values" Pod '-test-healthz$' CKV_K8S_8
  expect_skipped "helm test pod healthz: CKV_K8S_9 skipped" "${inj}/values" Pod '-test-healthz$' CKV_K8S_9
  expect_skipped "helm test pod metrics: CKV_K8S_8 skipped" "${inj}/values" Pod '-test-metrics$' CKV_K8S_8
  expect_skipped "helm test pod metrics: CKV_K8S_9 skipped" "${inj}/values" Pod '-test-metrics$' CKV_K8S_9
  expect_skipped "Node Data Broker: CKV_K8S_38 skipped while it mounts the token" "${inj}/values.k8s.nic-topology-example" DaemonSet '' CKV_K8S_38

  ib="${inj}/values.k8s.ib-example"
  for check in CKV_K8S_16 CKV_K8S_20 CKV_K8S_22 CKV_K8S_23 CKV_K8S_28 CKV_K8S_37 CKV_K8S_40; do
    expect_skipped "privileged InfiniBand broker: ${check} skipped" "${ib}" DaemonSet '' "${check}"
    expect_not_skipped "hardened broker: ${check} not skipped" "${inj}/values.k8s.nic-topology-example" DaemonSet '' "${check}"
  done

  # Renders where a justification no longer holds. Each is injected next to
  # the CI variants so every entry still selects a resource.
  neg="${work}/neg"
  cp -r "${ci}" "${neg}"
  render "${neg}" fixed-uid --values "${chart}/values.k8s.openshift-restricted.yaml" \
    --set nodeObserver.podSecurityContext.runAsUser=1000680000
  render "${neg}" observer-no-token --set nodeObserver.serviceAccount.automount=false
  render "${neg}" api-no-token --set engine.name=slurm --set provider.name=aws
  render "${neg}" ib-hardened --values "${chart}/values.k8s.ib-example.yaml" \
    --set nodeDataBroker.securityContext.privileged=false
  render "${neg}" ib-non-root --values "${chart}/values.k8s.ib-example.yaml" \
    --set nodeDataBroker.securityContext.runAsUser=65532
  render "${neg}" broker-no-token --values "${chart}/values.k8s.nic-topology-example.yaml" \
    --set nodeDataBroker.serviceAccount.automount=false
  if "${script}" "${neg}" "${skips}" >/dev/null 2>&1; then
    expect_not_skipped "fixed UID: CKV_K8S_40 is no longer skipped" "${neg}/fixed-uid" Deployment '-node-observer$' CKV_K8S_40
    expect_not_skipped "nodeObserver.serviceAccount.automount=false: CKV_K8S_38 not skipped" "${neg}/observer-no-token" Deployment '-node-observer$' CKV_K8S_38
    expect_not_skipped "engine and provider off the Kubernetes API: API server CKV_K8S_38 not skipped" "${neg}/api-no-token" Deployment '^topograph$' CKV_K8S_38
    expect_not_skipped "nodeDataBroker.serviceAccount.automount=false: CKV_K8S_38 not skipped" "${neg}/broker-no-token" DaemonSet '' CKV_K8S_38
    expect_not_skipped "InfiniBand broker no longer privileged: CKV_K8S_16 not skipped" "${neg}/ib-hardened" DaemonSet '' CKV_K8S_16
    expect_not_skipped "InfiniBand broker no longer root: CKV_K8S_40 not skipped" "${neg}/ib-non-root" DaemonSet '' CKV_K8S_40
  else
    fail "negative renders: the script failed unexpectedly"
  fi
fi

echo
if [ "${failures}" -ne 0 ]; then
  echo "${failures} test(s) failed"
  exit 1
fi
echo "all tests passed"
