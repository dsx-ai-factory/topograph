# Vultr DGXC GPU Fabric Provider

The `vultr` provider reads the proposed Vultr DGXC backend-fabric API described
in *NVIDIA DGXC backend fabric API: toy example and Topograph mapping v0.1*
(December 17, 2026). It groups each tier's physical switch set into one logical
switch and discovers NVLink domains separately.

This implementation targets that proposal, not a verified public Vultr API.
The server base URL is required; the provider appends `/v2/gpu-fabric/topology/nodes`.
Requests authenticate over HTTPS with the standard Vultr API key in
`Authorization: Bearer <API key>`.

## Prerequisites

- An HTTPS endpoint implementing the contract below, with a certificate trusted
  by the Topograph server's system trust store.
- Node UUIDs matching the API's `node_id`. Topograph does not infer UUIDs from
  hostnames or discover them through Vultr instance metadata.
- For Kubernetes, use the Node's `spec.providerID` (`vultr://<UUID>`), configure
  `nodeMetadata.instanceID.type: providerID`, and disable the Node Data Broker.
  A region label such as `topology.kubernetes.io/region` is also required by
  Kubernetes identity resolution, even though this provider does not filter
  by region.
  See [node identity sources](../api.md#node-instance-id-and-region-sources).
- For Slurm and direct API requests, supply an explicit instance UUID to node-name
  mapping in `nodes`. Slurm automatic instance discovery is not implemented.

## Parameters and credentials

| Parameter | Default | Description |
|---|---|---|
| `serverURL` | required | Server base URL, optionally including a path prefix. Must be HTTPS, with no credentials, query, or fragment. The provider appends `/v2/gpu-fabric/topology/nodes`. |
| `trimTiers` | `0` | Nonnegative number of outermost fabric tiers to remove. Does not remove accelerator domains. |

Unknown parameters are rejected with HTTP 400. Supply the API key through
`provider.creds.apiKey` at runtime (for example, from a Kubernetes Secret).
The provider does not read credentials from environment variables. Missing, empty, or
invalid keys fail configuration with HTTP 400; upstream HTTP 401/403 responses
propagate. Never store a real key in configuration committed to source control.
The server-level `pageSize` controls `per_page` (default 100); a directly supplied
nonpositive page size is rejected.

## API contract

The provider sends `GET <serverURL>/v2/gpu-fabric/topology/nodes?per_page=<pageSize>`, adding `cursor` on
subsequent pages. It reads an account-wide list once per discovery, rather than
making one API call per node or region. Region is not returned by this proposal;
requested regions are not used to filter inventory. Node and switch UUIDs must
be globally stable across the inventory.

```json
{
  "nodes": [
    {
      "node_id": "instance-a",
      "fabric": {
        "tiers": [
          {"tier": 1, "name": "leaf", "switch_ids": ["L1", "L2"]},
          {"tier": 2, "name": "spine", "switch_ids": ["S1", "S2", "S3", "S4"]}
        ]
      },
      "scale_up_domain": {
        "supported": true,
        "type": "nvlink",
        "domain_id": "nvl-1"
      }
    }
  ],
  "meta": {
    "links": {"next": null}
  }
}
```

`nodes` must be an array, including on empty pages. `meta.links.next` may be an
opaque cursor or an absolute/relative pagination link containing a `cursor`
query parameter. Links must identify the configured HTTPS host and endpoint;
only their cursor is used. Query-only links are supported. Strings starting
with `/` or `?`, or containing `://`, are interpreted as links. Missing, null,
or empty `next` ends pagination; the item count and `meta.total` do not determine
completion. Repeated cursors and more than 1000 pages fail discovery.

`fabric: null` means no backend-fabric locality. A non-null fabric must contain
one or more tiers, numbered consecutively from 1 and ordered closest first.
Each tier must have a nonempty set of distinct, nonempty switch IDs. Friendly
`name` values are ignored.

`scale_up_domain.supported` is required. When true, `type` must be `nvlink` and
`domain_id` must be a nonempty string. When false, `type` and `domain_id` are
ignored. Null domain IDs never group unrelated nodes together.

## How it works

For each tier, the provider sorts the switch IDs and hashes a JSON encoding of
the tier number and complete set. It uses `vultr-` followed by 48 hexadecimal
characters (192 bits of SHA-256) as the logical switch ID. This makes identities
stable across switch ordering, pagination, accounts, and requested node subsets.
Never interpret the switches within one tier as successive hops.

The provider validates the entire returned inventory before producing a graph:

- Node IDs must be nonempty and unique across all pages.
- At each tier, two switch sets must be identical or disjoint. Partial overlap
  fails discovery instead of merging distinct locality groups.
- Every logical switch group must have exactly one parent, or consistently be
  a root. Conflicting parents or truncated paths for a shared group fail.

These are the proposal's hierarchy guarantees. If they do not hold for a fabric,
this provider cannot represent that fabric faithfully as a placement tree.

API tier 1 becomes Topograph fabric tier 0; tier 2 becomes tier 1, and so on,
with no fixed maximum depth. `scale_up_domain.domain_id` becomes the separate
accelerator domain. No graph or engine changes are needed.

In the proposal's toy example, A and B share `nvl-1`; A, B, and C share a leaf
group (SU); D uses another leaf group; all four share the spine group. Thus the
output preserves the locality relationships used for placement. It does not
reconstruct individual cables, planes, rail wiring, bandwidth, or link health.

Only requested instances enter the output. Missing requested UUIDs fail with
HTTP 502. Known nodes with neither fabric nor NVLink locality are placed under
`no-topology`. Domain-only and fabric-only nodes are supported independently.

## Configuration

Topograph config file, using the graph engine and a runtime credentials file
containing the `apiKey` field:

```yaml
provider:
  name: vultr
  params:
    serverURL: https://fabric.example.com
engine:
  name: graph
credentialsPath: /etc/topograph/credentials.yaml
pageSize: 100
```

For Kubernetes, use `spec.providerID` and the existing region label. Supply an
existing Kubernetes Secret named `vultr-api-credentials`, containing a
`credentials.yaml` entry whose YAML has the `apiKey` field, then use these Helm
values (also available as
[`values.k8s.vultr-example.yaml`](https://github.com/dsx-ai-factory/topograph/blob/main/charts/topograph/values.k8s.vultr-example.yaml)):

```yaml
provider:
  name: vultr
  params:
    serverURL: https://fabric.example.com
engine:
  name: k8s
config:
  credentialsSecret: vultr-api-credentials
  nodeMetadata:
    instanceID:
      type: providerID
    region:
      type: label
      key: topology.kubernetes.io/region
nodeDataBroker:
  enabled: false
```

The `providerID` source removes the `vultr://` prefix, yielding the UUID used
as `node_id`. No UUID label or annotation is required. Missing or empty provider
IDs exclude the Node from automatic resolution; there is no annotation fallback.

For a direct request with explicit identity mapping, save this as `payload.json`.
This nodes-only request uses the provider, credentials, and graph engine from
the server configuration above:

```json
{
  "nodes": [{"instances": {"instance-a": "worker-a"}}]
}
```

## Verification

```bash
id=$(curl -s -X POST -H 'Content-Type: application/json' -d @payload.json http://localhost:49021/v1/generate)
curl -s -w '\nHTTP %{http_code}\n' "http://localhost:49021/v1/topology?uid=$id"
```

Repeat the second request while it returns HTTP 202. With the graph engine,
`network_layers` contains logical switch IDs closest first, and `labels` carries
the accelerator domain. Nodes in the same SU should share the first network
layer; nodes sharing only spines should share the second. The Kubernetes engine
writes the corresponding standard [fabric and accelerator labels](../reference/node-labels.md).

## Errors and limits

Invalid configuration or instance mappings return HTTP 400. Malformed JSON,
invalid topology, missing requested nodes, invalid pagination links, and responses
larger than 32 MiB per page return HTTP 502. Upstream 4xx/5xx statuses propagate
without response bodies or endpoint URLs in errors. Redirects are not followed
and return HTTP 502.

The shared HTTP retry policy permits five attempts on transport errors and HTTP
408, 429, 500, 502, 503, and 504, with exponential backoff or `Retry-After`.
Each attempt is limited to 30 seconds; the whole discovery to five minutes.
Cancellation returns HTTP 408, and timeouts return HTTP 504. A failed page never
publishes a partial graph.
