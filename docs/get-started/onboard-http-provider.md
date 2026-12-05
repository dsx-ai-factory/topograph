# Onboard Your Cloud with the HTTP Provider

This guide is for GPU cloud operators (neoclouds) who want Topograph to place
workloads according to their physical network topology. Instead of writing a Go
provider, you expose one HTTPS endpoint that returns topology as JSON, and your
customers point Topograph's generic [`http` provider](../providers/http.md) at
it. Topograph can then label Kubernetes nodes with fabric tiers and NVLink
domains for topology-aware schedulers such as KAI Scheduler and Kueue, and
generate Slurm `topology.conf` with `topology/tree` or `topology/block`.

## How it works

```text
Your inventory ──► Topology API (HTTPS, JSON) ◄── Topograph `http` provider
                                                        │
                                 Kubernetes labels / Slurm topology.conf
```

Topograph learns the instance ID of each cluster node (from a Kubernetes node
label or the Slurm request), reads every page of your API, matches records to
those IDs, validates the topology, and passes it to the scheduler engine. Your
API never needs to know cluster node names.

## Step 1: Decide what to expose

For each customer-visible compute instance, return:

| Data | Example | Notes |
|---|---|---|
| Instance ID | `i-0a12` | The ID customers can see on the machine, for example in a node label or the instance metadata service. |
| Network path | `["leaf-07", "spine-2", "core-1"]` | Switches above the instance in the compute (east-west) fabric, closest first, any depth. |
| Accelerator domain | `nvl72-rack-14` | Optional. The NVLink domain or partition of the instance's GPUs. |
| Region | `us-east-2` | Optional consistency check. |

Guidelines:

- **Stable, consistent switch IDs.** Instances under the same leaf report the
  same leaf ID, and a switch always has the same parent: if `leaf-07` is under
  `spine-2` in one record, it is in every record.
- **Unique across regions.** A switch or domain ID used in two regions is
  rejected; prefix IDs with the region or site if needed.
- **GPU-to-GPU fabric only** (InfiniBand or RoCE/Ethernet), not management or
  storage networks.
- **Only what you know.** A record needs a network path, an accelerator domain,
  or both; omit a field rather than invent a value. IDs may be opaque (for
  example, hashed) as long as they are consistent.
- **Strings only.** Send numeric IDs as JSON strings.
- **Label-safe IDs preferred.** Kubernetes label values allow at most 63
  letters, digits, `-`, `_` and `.`, starting and ending with a letter or digit.
  Other IDs, such as `leaf/07` or `rack:14`, still work, but node labels carry
  their hash instead (see
  [Label value behavior](../reference/node-labels.md#label-value-behavior)).

## Step 2: Build the endpoint

Returning the provider's default format means customers need no parsing
configuration:

```http
GET /v1/topology/instances?limit=100 HTTP/1.1
Host: api.example-cloud.com
Authorization: Bearer <token>
Accept: application/json
```

```json
{
  "items": [
    {
      "instance_id": "i-0a12",
      "region": "us-east-2",
      "network_path": ["leaf-07", "spine-2", "core-1"],
      "accelerator_domain": "nvl72-rack-14"
    },
    {
      "instance_id": "i-0a13",
      "region": "us-east-2",
      "network_path": ["leaf-07", "spine-2", "core-1"],
      "accelerator_domain": "nvl72-rack-14"
    }
  ],
  "next_cursor": "eyJvZmZzZXQiOjEwMH0"
}
```

Requirements:

- **HTTPS** with a publicly or customer-trusted certificate, and no redirects.
- **GET** with no body. Customers can add static query parameters and headers.
- **Return only the caller's instances.** Topograph ignores unrequested records,
  but other tenants' data should never leave your API.
- **Pagination** above a few hundred instances: either a cursor (return
  `next_cursor`, accept it as a query parameter, and return `null` or omit it on
  the last page), or a page number or offset with a size parameter (return empty
  `items` after the last page).
- **Pages under 32 MiB.**
- **Rate limiting** with `429`, `503`, or `504` and a `Retry-After` header.
  Topograph retries transient failures; see
  [Errors and retries](../providers/http.md#errors-and-retries).
- **A consistent snapshot.** All pages are read in one pass within 5 minutes. Use a snapshot or stable sort order so no instance is skipped or
  returned twice; duplicates fail the discovery.

### Already have an API?

Customers can map an existing response shape with JSON Pointers instead:

```json
{
  "data": {
    "machines": [
      {
        "hw": { "id": "i-0a12", "zone": "us-east-2" },
        "net": { "uplinks": ["leaf-07", "spine-2", "core-1"] },
        "gpu": { "nvlink_domain": "nvl72-rack-14" }
      }
    ],
    "page_token": "abc"
  }
}
```

```yaml
parsing:
  type: mapping
  itemsPointer: /data/machines
  fields:
    identity: /hw/id
    region: /hw/zone
    networkPath: /net/uplinks
    acceleratorDomain: /gpu/nvlink_domain
    nextCursor: /data/page_token
pagination:
  mode: cursor
  cursorParam: page_token
```

Mappings only select fields: the network path must already be one closest-first
array. If your API orders switches root first, splits them into `leaf`, `spine`,
and `core` fields, or needs several calls per record, add a small endpoint in the
default format instead.

## Step 3: Choose authentication

Use the scheme your API already supports. Customers set the endpoint and `auth`
settings as [parameters](../providers/http.md#parameters-and-credentials) and
supply secrets separately as credentials, which are sent only to the configured
endpoints.

| Your API uses | `auth` settings | Customer credentials |
|---|---|---|
| OAuth2 client credentials | `type: oauth2`, `oauth2.tokenUrl`, optional `scopes` | `clientId`, `clientSecret` |
| A login call that returns a token | `type: bearer`, `bearer.url`, `bearer.tokenPointer` (such as `/access_token`) | The fields your login body expects, such as `username` and `password` |
| A static API key in a header | `type: apiKey`, `headerName` | `apiKey` |
| HTTP Basic | `type: basic` | `username`, `password` |

Issue read-only credentials scoped to the topology endpoint. OAuth2 is
preferred: tokens are short-lived and renewed automatically.

## Step 4: Map nodes to instances

Topograph needs each node's instance ID, equal to `instance_id` in your API.

- **Kubernetes.** Label or annotate each Node during provisioning, for example
  `example-cloud.com/instance-id: i-0a12`, and set
  `topology.kubernetes.io/region`. Topograph reads them through `nodeMetadata`.
- **Slurm.** The topology request lists instance-to-node mappings; see
  [Install on Slurm](./quickstart-slurm.md). Publishing the instance ID in your
  instance metadata service makes the mapping easy to script.

## Step 5: Test it

Run Topograph locally with the `graph` engine and a `payload.json` like this,
using test credentials you do not commit:

```json
{
  "provider": {
    "name": "http",
    "creds": { "clientId": "<CLIENT_ID>", "clientSecret": "<CLIENT_SECRET>" },
    "params": {
      "request": { "url": "https://api.example-cloud.com/v1/topology/instances" },
      "auth": {
        "type": "oauth2",
        "oauth2": { "tokenUrl": "https://auth.example-cloud.com/oauth/token" }
      },
      "pagination": { "mode": "cursor", "sizeParam": "limit" }
    }
  },
  "engine": { "name": "graph" },
  "nodes": [
    { "region": "us-east-2", "instances": { "i-0a12": "gpu-node-1", "i-0a13": "gpu-node-2" } }
  ]
}
```

```bash
./bin/topograph -c config/topograph-config.yaml -v 4 &
id=$(curl -s -X POST -H "Content-Type: application/json" -d @payload.json http://localhost:49021/v1/generate)
curl -s -w '\nHTTP %{http_code}\n' "http://localhost:49021/v1/topology?uid=$id"
```

Repeat the last request while it prints `HTTP 202`, then check that:

- Every requested instance appears, and its `network_layers` starts at its leaf
  switch. Instances under the same leaf are grouped together. An empty
  `network_layers` is valid only for a record with an accelerator domain.
- Instances in the same NVLink domain share the same
  `accelerator.topograph.run/domain` value in `labels`.

A failure states its cause, for example `switch "leaf-07" has conflicting paths
toward the fabric root` or `2 requested node(s) have no topology record:
gpu-node-3, gpu-node-4`. See [Validation](../providers/http.md#validation).

## Step 6: Publish customer instructions

Give customers their Helm values and secret instructions, modeled on the
[Kubernetes example](../providers/http.md#kubernetes) with your endpoint, `auth`
settings, pagination, and instance ID label. They then follow
[Install on Kubernetes](./quickstart-k8s.md), and Topograph labels each node with
`fabric.topograph.run/tier-N` and `accelerator.topograph.run/domain` (see
[Node Labels and Annotations](../reference/node-labels.md)).

## When to write a dedicated provider instead

The `http` provider covers a single GET endpoint. Consider contributing a
dedicated provider (see the
[contribution guide](https://github.com/dsx-ai-factory/topograph/blob/main/CONTRIBUTING.md))
if you need:

- Several API calls per discovery, or POST requests with filter bodies.
- Derived values, such as switch IDs computed from rack positions.
- Automatic instance ID discovery on the node (the Node Data Broker).
- Accelerator sub-domains, or mTLS authentication.

## Onboarding checklist

- [ ] HTTPS endpoint returns instance ID, closest-first network path, and
      optional accelerator domain, as strings.
- [ ] Switch IDs are stable, unique across regions, and have one parent each.
- [ ] Response is scoped to the authenticated customer.
- [ ] Pagination ends with an empty page or an empty cursor.
- [ ] `429` and `503` responses include `Retry-After`.
- [ ] Customers can get read-only credentials.
- [ ] Each node carries its instance ID (Kubernetes label or Slurm mapping).
- [ ] A test with the `graph` engine shows the expected grouping.
- [ ] Customer-facing Helm values and secret instructions are published.
