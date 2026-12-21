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

# Add checkov.io/skip annotations to rendered manifests from .checkov-skips.yaml.
# Usage: checkov-inject-skips.sh [rendered-dir] [skips-file]
# Requires yq v4.
#
# Each entry selects resources by kind, optional variant directories (one glob
# or a list of names), and an optional yq `match` expression, then adds one annotation per check when the
# optional yq `when` expression is true for that resource. A resource whose
# `when` is false gets no skip, so the finding it justified is reported again.
# An entry that selects no resource in any variant fails the run, so a renamed
# resource cannot leave a stale skip behind.

set -euo pipefail

rendered=${1:-rendered-chart}
skips=${2:-.checkov-skips.yaml}
failed=0

count=$(yq '.skips | length' "${skips}")
for ((i = 0; i < count; i++)); do
  kind=$(yq ".skips[${i}].kind" "${skips}")
  variants=()
  while IFS= read -r v; do
    variants+=("${v}")
  done < <(yq ".skips[${i}] | [.variant // \"*\"] | flatten | .[]" "${skips}")
  match=$(yq ".skips[${i}].match // \"true\"" "${skips}")
  when=$(yq ".skips[${i}].when // \"true\"" "${skips}")
  selected=0
  applied=0

  dirs=()
  for variant in "${variants[@]}"; do
    found=0
    for dir in "${rendered}"/${variant}; do
      [ -d "${dir}" ] || continue
      dirs+=("${dir}")
      found=1
    done
    if [ "${found}" -eq 0 ]; then
      echo "::error::${skips} entry ${kind}: variant ${variant} matches no rendered directory"
      failed=1
    fi
  done

  for dir in "${dirs[@]+"${dirs[@]}"}"; do
    while IFS= read -r file; do
      hit=$(KIND="${kind}" MATCH="${match}" \
        yq 'select(.kind == strenv(KIND) and (eval(strenv(MATCH)))) | .kind' "${file}")
      [ -n "${hit}" ] || continue
      selected=$((selected + 1))
      ok=$(KIND="${kind}" MATCH="${match}" WHEN="${when}" \
        yq 'select(.kind == strenv(KIND) and (eval(strenv(MATCH))) and (eval(strenv(WHEN)))) | .kind' "${file}")
      [ -n "${ok}" ] || continue
      applied=$((applied + 1))
      while IFS=$'\t' read -r check reason; do
        KIND="${kind}" MATCH="${match}" WHEN="${when}" ID="${check}" REASON="${reason}" \
          yq -i '(select(.kind == strenv(KIND) and (eval(strenv(MATCH))) and (eval(strenv(WHEN))))
                  | .metadata.annotations["checkov.io/skip-" + strenv(ID)]) = strenv(ID) + "=" + strenv(REASON)' "${file}"
      done < <(yq ".skips[${i}].checks | to_entries | .[] | [.key, .value] | @tsv" "${skips}")
    done < <(grep -rlE "^kind: ${kind}\$" "${dir}" 2>/dev/null || true)
  done

  if [ "${selected}" -eq 0 ]; then
    echo "::error::${skips} entry ${kind} (match: ${match}) selects no rendered resource"
    failed=1
  else
    echo "${kind} (match: ${match}): ${applied} of ${selected} resources skipped"
  fi
done
exit "${failed}"
