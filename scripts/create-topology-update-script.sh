#!/bin/bash
# SPDX-FileCopyrightText: Copyright (c) 2024 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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

#
# This script creates the topology update script and registers it with 'strigger'
#

set -eo pipefail

if [ "$UID" -ne 0 ]; then
    echo "Must run as root."
    exit 1
fi

SCRIPT_PATH="update-topology-config.sh"
PROVIDER=""
TOPOLOGY_CONFIG_PATH=""
# Providers accepted by -p. A request that names the provider carries no credentials or
# provider params, so only providers that work without them belong here. akamai, netq,
# nscale, lambdai, and firebird need credentials and an API URL from the server config.
SUPPORTED_PROVIDERS=(aws gcp oci nebius infiniband-bm)
if [[ ! -z "$SLURM_CONF" ]]; then 
  TOPOLOGY_CONFIG_PATH="$(dirname $SLURM_CONF)/topology.conf"
fi

#
# print script description and usage
#
function usage() {
  cat << EOF

Usage: $(basename $0) [options]
Options:
  -s <path to the generated topology update script>
    Default: $SCRIPT_PATH
  -c <path to the topology config>
    Default: $TOPOLOGY_CONFIG_PATH
    Used only with -p; otherwise set engine.params.topologyConfigPath in the server config.
  -p <provider>
    Options: ${SUPPORTED_PROVIDERS[*]}
    Optional. When set, the script sends a request that names the provider and the slurm
    engine, and the server uses only the values in that request, not its own provider,
    credentials, or params. This works only for providers that need no credentials or
    provider params from the server config. Use other providers without -p.
    The request carries no engine params other than topologyConfigPath and reconfigure, so
    the engine plugin, blockSizes, and topologies from the server config are not applied and
    Slurm gets the default topology/tree. Omit -p to keep them.
    When omitted, the script sends an empty request and the server uses the provider,
    credentials, engine, and params from its config (topograph-config.yaml), which must set
    engine.name: slurm and engine.params with topologyConfigPath and reconfigure: true.
  -h
    Print this message
EOF
}

### MAIN

while getopts 's:c:p:h' opt; do
  case "$opt" in
    s)
      SCRIPT_PATH=$OPTARG
      ;;
    c)
      TOPOLOGY_CONFIG_PATH=$OPTARG
      ;;
    p)
      PROVIDER=$OPTARG
      ;;
    h)
      usage
      exit 0
      ;;
    ?)
      usage
      exit 1
      ;;
  esac
done

if [[ -n "$PROVIDER" ]]; then
  if [[ -z "$TOPOLOGY_CONFIG_PATH" ]]; then
    echo "topology config file is not set"
    usage
    exit 1
  fi

  provider_supported=false
  for supported_provider in "${SUPPORTED_PROVIDERS[@]}"; do
    if [[ "$PROVIDER" == "$supported_provider" ]]; then
      provider_supported=true
      break
    fi
  done

  if [[ "$provider_supported" != true ]]; then
    echo "provider $PROVIDER is not supported with -p: a request that names it carries no"
    echo "credentials or provider params. Omit -p to use the server configuration."
    usage
    exit 1
  fi

  # A request that names a provider or engine is used as-is: the server does not fill in
  # credentials or params from its config. This payload therefore carries only
  # topologyConfigPath and reconfigure; engine params such as plugin, blockSizes, and
  # topologies are not applied and Slurm output defaults to topology/tree.
  PAYLOAD="{\"provider\":{\"name\":\"$PROVIDER\"},\"engine\":{\"name\":\"slurm\",\"params\":{\"topologyConfigPath\":\"$TOPOLOGY_CONFIG_PATH\",\"reconfigure\":true}}}"
  echo "Creating $SCRIPT_PATH to update topology config $TOPOLOGY_CONFIG_PATH with provider $PROVIDER"
  echo "Note: the request carries no engine plugin, blockSizes, or topologies, so the output defaults to topology/tree."
  echo "To use the engine params from the server config, rerun without -p."
else
  # An empty request makes the server use the provider, credentials, engine, and params
  # from its own config.
  PAYLOAD="{}"
  echo "Creating $SCRIPT_PATH to update topology using the topograph server configuration"
  echo "The server config must set engine.name: slurm and engine.params (topologyConfigPath, reconfigure: true)"
fi
echo ""

cat <<EOF > $SCRIPT_PATH
#!/bin/bash

curl -X POST -H "Content-Type: application/json" -d '$PAYLOAD' http://localhost:49021/v1/generate
EOF

chmod 755 $SCRIPT_PATH

echo "Registering $SCRIPT_PATH with stigger"
echo ""

su - slurm -c "strigger --set --node --down --up --flags=perm --program=$(realpath $SCRIPT_PATH)"

echo "Done"
