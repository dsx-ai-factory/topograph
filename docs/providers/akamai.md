{/*
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/}

# Akamai Cloud Topology Provider

The `akamai` provider discovers GPU fabric switch topology from the Akamai Cloud
external API. The `akamai-sim` provider runs the same discovery without cloud
access, using a Topograph model.

## Prerequisites

- Network access from the Topograph server to the topology endpoint. HTTPS
  certificates must be trusted by the server's system trust store.
- An externally obtained API token with access to topology in the requested regions.
- Requested instance IDs matching `hosts[].host_uuid`, grouped by region. Supply
  node mappings explicitly in the request, or use the existing configurable
  [Kubernetes identity sources](../api.md#node-instance-id-and-region-sources).
  In Kubernetes, identities come from Node labels through `nodeMetadata`, as
  described below. For Slurm, the provider discovers instances by running
  the same IMDS token exchange on each requested node through `pdsh`, and groups the resulting `host_uuid`
  values by region. Nodes with missing or malformed IMDS metadata are skipped
  with a warning. If Slurm reports nodes and none yield valid metadata,
  generation fails before writing a topology file.

## Credentials

Supply the externally obtained token as `provider.creds.token` or through a
runtime credentials file containing a top-level `token` field, following the
Nautobot provider's credential configuration pattern. With Kubernetes Secret
mounts, use the `credentials.yaml` filename described in [Config and API](../api.md).
The provider does not read tokens from environment variables directly. Keep
working tokens out of repository files.

Every topology request sends `Authorization: Bearer <token>`. The topology API
has no authentication endpoint; the topology client does not acquire or refresh
tokens. The caller provides and manages this token. Missing, blank, non-string,
or multiline tokens fail configuration with HTTP 400. HTTP 401/403 errors
from the topology endpoint are returned directly.

## Parameters

| Field | Required | Description |
|---|---|---|
| `apiUrl` | Yes (`akamai` only) | API base URL, optionally including a base path. The provider appends `/topology`. |
| `trimTiers` | No | Remove 0–2 outermost switch tiers from every discovered path. Default: 0. |

URLs must be absolute HTTP(S) URLs without embedded credentials, query strings,
or fragments. HTTPS is required except for HTTP endpoints on `localhost` or
loopback IP addresses, which are supported for local tests. Redirects are rejected.
Each topology page request has a 30-second timeout and is sent once without
automatic retries. A discovery attempt has a 10-minute deadline shared across
all regions and pages. An earlier caller deadline or cancellation takes
precedence. If either timeout expires, discovery fails without returning a
partial graph.

Topograph's server `pageSize` setting controls the number of switch records
requested per page (default 100). It must be between 25 and 100, the range the
API accepts; other values are rejected with HTTP 400 before any request is made. Every page request includes
`fabric=gpu_fabric`, so the API filters the response to the GPU fabric.

```text
GET <apiUrl>/topology?region=<region>&fabric=gpu_fabric&page=1&page_size=100
```

The pagination request parameter names follow the initial numbered-page
contract and still require live-endpoint verification. Responses contain
`region`, `data`, `page`, `pages`, and `results`. All pages are collected before
switch relationships are resolved. The response region and page number must match
the request, and the reported page count must stay consistent within each region.
A failure on any page fails the generation.

## Node Identity

### Kubernetes and Slinky: Node labels

Akamai nodes already carry their identity as labels, so the Node Data Broker is
not used with this provider. Point the Topograph server at the existing labels
with [`nodeMetadata`](../api.md#node-instance-id-and-region-sources) and disable
the broker:

| Node label | Meaning |
|---|---|
| `node.k8s.linode.com/host-uuid` | Topology host UUID (instance ID) |
| `topology.linode.com/region` | Region, for example `us-iad` |

```yaml
config:
  nodeMetadata:
    instanceID:
      type: label
      key: node.k8s.linode.com/host-uuid
    region:
      type: label
      key: topology.linode.com/region

nodeDataBroker:
  enabled: false
```

Both sources are required once `nodeMetadata` is set. Nodes with a missing or
empty label are logged and excluded from automatic instance resolution; there is
no fallback to the `topograph.run/*` annotations. The values are read on every
topology generation and are not copied into annotations. The numeric Linode ID
is not the topology host UUID. Restart the Topograph deployment after changing
its configuration.

Without `nodeMetadata`, the server looks for the default `topograph.run/instance`
and `topograph.run/region` annotations, which nothing writes for `akamai`, so no
nodes resolve. The Node Data Broker does not support `provider.name: akamai`.

### Slurm: IMDS

Slurm has no Node labels, so the provider discovers identity from each node's
[Akamai Metadata service](https://techdocs.akamai.com/cloud-computing/docs/metadata-service-api)
through `pdsh`:

1. Send `PUT http://169.254.169.254/v1/token` with
   `Metadata-Token-Expiry-Seconds: 3600` to obtain a node-local metadata token.
2. Send `GET http://169.254.169.254/v1/instance` with that `Metadata-Token` and
   `Accept: application/json`.
3. Decode `host_uuid` and `region` from the JSON response.

Both fields must be non-empty strings; nodes with invalid or incomplete metadata
are skipped with a warning. This path needs no topology API credentials. The
instance URL is always `http://169.254.169.254/v1/instance`; the token URL is
`http://169.254.169.254/v1/token`.

## How Discovery Works

1. Index entries in `data` by switch `name`. Switch names are unique within a
   region; repeated records for one name are combined, including their uplinks.
2. Entries with non-empty `hosts` arrays identify switches with attached hosts.
   Match `host_uuid` to requested instance IDs and deduplicate repeated ports
   for the same host on a switch.
3. Follow every distinct parent switch named in `uplinks[].device` and every
   switch a host is attached to, building a graph in which a switch can have
   several parents. An empty `uplinks` array marks a root. The `connections`
   field describes downstream links.
4. Merge the graph into a tree. Switches at the same tier that serve the same
   set of children are collapsed into one, so a redundant fabric (dual-homed
   hosts, leaves uplinked to several spines) reduces to a single branch per
   host. Roots of different heights are merged separately. If a switch is
   reachable at more than one distance from the hosts, merging is skipped
   for that region.
5. Resolve one path per host from the merged graph. If a host still has more
   than one path, choose the first in switch-name order from the root down.
6. Convert each host's path through the canonical topology builder. Switch
   paths have arbitrary depth and run closest-first. Canonical
   switch IDs and scheduler switch names use `sw-` followed by the lowercase,
   unpadded base32 SHA-256 digest of the region/name pair. This keeps them unique
   across regions and valid as Kubernetes label values. Exported `network_layers`
   retain the API's original `name` values.
7. Retain requested hosts absent from the GPU fabric under `no-topology`
   and include them in instance JSON with empty `network_layers`.

The provider ignores the response's `fabric`, `serial`, `is_healthy`,
port, and downstream connection fields. No accelerator domains are inferred.

Because each host resolves to a single path, the returned graph is a tree and
every engine can consume it. When two switches are merged, the surviving
switch is the one whose canonical `sw-` ID sorts first, so the switch name in a
host's `network_layers` can be either member of a redundant pair.

Blank switch names, blank host UUIDs, and blank uplink devices return
HTTP 502. Cycles or unknown parents on a requested host's path also return
HTTP 502. Invalid caller configuration, missing regions, empty requested IDs,
or conflicting region/node mappings for one host UUID return HTTP 400.

Discovery returns HTTP 502 if a page response exceeds 16 MiB or a switch path
exceeds 256 switches.

Slurm node identity discovery rejects duplicate host UUIDs instead of discarding
one of the nodes.

Topology HTTP failures preserve upstream 4xx/5xx status codes. Redirects,
connection failures, cancellation, malformed responses, and
inconsistent pagination return HTTP 502. Error response bodies are omitted.

## Example Request and Verification

```json
{
  "provider": {
    "name": "akamai",
    "creds": {
      "token": "<AKAMAI_TOKEN>"
    },
    "params": {
      "apiUrl": "https://extapi.linode.com"
    }
  },
  "engine": { "name": "graph" },
  "nodes": [
    {
      "region": "<REGION>",
      "instances": { "<HOST_UUID>": "worker-1" }
    }
  ]
}
```

Save the request as `payload.json`, substitute the runtime token and node
identities, and submit it to a running Topograph server:

```bash
id=$(curl -s -X POST -H "Content-Type: application/json" -d @payload.json http://localhost:49021/v1/generate)
curl -s "http://localhost:49021/v1/topology?uid=$id"
```

Generation is asynchronous; repeat the result request while it returns HTTP
202. On success, verify that `network_layers` starts at a host-attached switch
and follows the named uplinks toward the root.

## Simulation

`akamai-sim` requires `modelFileName`:

| Parameter | Description |
|---|---|
| `modelFileName` | A standard Topograph YAML model basename, such as `small-tree.yaml`, or a relative/absolute model path. Generates Akamai-shaped switch records, host attachments, and uplinks. |
| `trimTiers` | Remove 0–2 outermost tiers. Default: 0. |
| `api_error` | `1`: topology failure (502); `400`–`599`: topology failure with that HTTP status. Default: 0. |

The simulator returns deterministic numbered pages using the server's `pageSize`
and uses production discovery and graph conversion. No credentials or network
access are needed. The model supplies the switch records that a GPU fabric
request would return. The simulator preserves model instance labels. Model
accelerator annotations do not create accelerator domains.

For model simulation, replace the live provider section with:

```json
{
  "name": "akamai-sim",
  "params": { "modelFileName": "small-tree.yaml" }
}
```

Use model node names as host UUIDs; the standard small-tree model's region is
`none`.

Explicit node requests filter the model and preserve missing requested hosts.
Engines supporting provider `GetComputeInstances` can obtain model nodes
automatically.

See [Modeling and API Simulation](../modeling.md) for the model format.
