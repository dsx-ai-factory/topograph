# DSX Topology Provider

The `dsx` topology provider reads topology data from the **DSX Topology API** and converts it into Topograph's canonical topology graph.

The provider calls `GET /v1/topology/vpcs/{vpc_id}/nodes`, which returns an ordered list of switch adjacency entries. Each entry maps a switch name to the set of downstream switches and compute nodes it serves. From this it builds a switch tree (for Slurm `topology/tree` or Kubernetes labels) and, when NVLink domain IDs are present, an accelerator domain map (for `topology/block`).

The caller's org must own the VPC; otherwise the API returns `403`. The `Region` field on each node group in the request is not used.

Without a `nodes` map in the request, node discovery depends on the engine:

- **Slurm**: the provider takes the Slurm node names as the DSX node IDs, so this works when the Slurm hostnames equal the DSX `node_id` values.
- **Kubernetes**: the provider uses the instance ID and region of the selected nodes. By default these come from the `topograph.run/instance` and `topograph.run/region` annotations written by the Node Data Broker, or from the sources configured in `nodeMetadata` (see [Node instance ID and region sources](../api.md#node-instance-id-and-region-sources)). The instance ID must equal the DSX `node_id`. Nodes missing either value are skipped.

In either case, a request can instead supply the `nodes` map (DSX node ID to node name), as in the example request payload below.

Authentication and rate limiting are enforced by the Envoy proxy sidecar before requests reach this service. Topograph authenticates with a Bearer token, either a static `token` or one it requests with OAuth2 client credentials. When no credentials are configured, no `Authorization` header is sent and the Envoy sidecar is expected to supply SVID-based authentication transparently for in-cluster callers.

## When to Use This Provider

Use this provider for **DSX clusters** where the DSX Topology API is the topology source. It works with both the Slurm engine (generating `topology.conf`) and the Kubernetes engine (labeling nodes).

## Prerequisites

- The DSX Topology API endpoint reachable from the Topograph host (`base_url`)
- The VPC ID (`vpc_id`) whose topology to read
- One of: the caller's SVID injected by Envoy (in-cluster, zero-config), a static Bearer token, or OAuth2 client credentials with permission to read topology

## Credentials

| Field | Required | Description |
|---|---|---|
| `token` | No | Static Bearer token sent as `Authorization: Bearer <token>`; surrounding whitespace is trimmed. Omit when running in-cluster and relying on the Envoy sidecar for SVID-based authentication |
| `client_id` | No | OAuth2 client ID for the client-credentials grant (SSA). Requires `client_secret`; mutually exclusive with `token` |
| `client_secret` | No | OAuth2 client secret. Requires `client_id` |
| `token_url` | With `client_id` | OAuth2 token endpoint. Must be an absolute `https` URL without user information or fragment |
| `scopes` | No | OAuth2 scopes to request, as a list or a space-separated string, for example `[nvll_operator_user_ro]` |

With `client_id` and `client_secret`, Topograph requests an access token from the token endpoint, sends it as the Bearer token, and reuses it for the pages of one topology generation (each generation requests its own token). `token` and the client credentials cannot be combined. Supply `client_secret` through the credentials file or the request payload, never in committed files. Neither token requests nor requests to the DSX API follow redirects, so credentials are never forwarded to another location. If the DSX API moves, update `base_url` to the new address.

Store credentials in a YAML file when needed, for a static token:

```yaml
token: <API_TOKEN>
```

Reference that file from the Topograph config:

```yaml
credentialsPath: /etc/topograph/dsx-credentials.yaml
```

Credentials can also be supplied directly in the topology request payload under `provider.creds`.

Topograph uses the credentials from `credentialsPath` only when the request leaves `provider`, `engine` and their parameters empty, so the server's `provider` and `engine` sections apply as a whole. A request that names a provider must supply its own credentials and parameters. See [API](../api.md).

## Parameters

| Field | Required | Description |
|---|---|---|
| `base_url` | Yes | Base URL for the DSX Topology API, for example `https://topology.example.com`. Must be `http` or `https`; `https` is required when a token or client credentials are configured, and an `http` URL must not contain user information. If a gateway serves the API under a path prefix, include it, for example `https://gateway.example.com/topology`; the request path `/v1/topology/vpcs/{vpc_id}/nodes` is appended to it |
| `vpc_id` | Yes | VPC whose nodes are queried, sent as `GET /v1/topology/vpcs/{vpc_id}/nodes`. Letters, digits, `.`, `_` and `-` only, and the first character must be a letter, digit or `_` |
| `trimTiers` | No | Number of highest topology tiers to trim from output. Defaults to `0` |

The top-level Topograph `pageSize` setting controls the `page_size` query parameter. Values outside the API range of 100–1000 are clamped; when unset, the API default (100) applies.

## Configuration

Example Topograph config for Slurm:

```yaml
http:
  port: 49021
  ssl: false

requestAggregationDelay: 15s
credentialsPath: /etc/topograph/dsx-credentials.yaml

provider:
  name: dsx
  params:
    base_url: https://topology.example.com
    vpc_id: <VPC_ID>

engine:
  name: slurm
  params:
    plugin: topology/tree
    topologyConfigPath: /etc/slurm/topology.conf
```

Example credentials file for OAuth2 client credentials (for example SSA):

```yaml
client_id: <CLIENT_ID>
client_secret: <CLIENT_SECRET>
token_url: https://<ssa-host>/token
scopes: [nvll_operator_user_ro]
```

The provider parameters are the same as above. A request that supplies only `nodes` then uses this configuration and credentials. With the Slurm engine, the node names are used as the DSX node IDs unless the request supplies a `nodes` map.

Example request payload:

```json
{
  "provider": {
    "name": "dsx",
    "creds": {
      "token": "<API_TOKEN>"
    },
    "params": {
      "base_url": "https://topology.example.com",
      "vpc_id": "<VPC_ID>"
    }
  },
  "engine": {
    "name": "slurm",
    "params": {
      "plugin": "topology/tree"
    }
  },
  "nodes": [
    {
      "region": "",
      "instances": {
        "<NODE_ID_1>": "node001",
        "<NODE_ID_2>": "node002"
      }
    }
  ]
}
```

When running in-cluster without a token, omit the `creds` field entirely — the Envoy sidecar supplies SVID authentication.

## How It Works

The provider collects the node IDs from all node groups in the request. It does not send a node filter, because a long `node_ids` list would not fit in a URL for large clusters. Instead it pages through the VPC's topology until the response carries an empty `next_page_token`, then keeps only the requested nodes. Requested nodes that the API does not return are logged as a warning. If none are returned, the `topology/tree` output places every node in a single `no-topology` switch, and `topology/block` fails with `400 missing block topology`; check that the node IDs in the request equal the VPC's DSX `node_id` values.

Each page is requested as:

```text
GET <base_url>/v1/topology/vpcs/<vpc_id>/nodes?page_size=<pageSize>&page_token=<cursor>
Authorization: Bearer <token>          # omitted when using Envoy SVID
```

The response envelope:

```json
{
  "switches": [
    { "<switch-name>": { "switches": ["<child-switch>"], "nodes": [] } },
    { "<leaf-name>":   { "switches": [],                 "nodes": [{ "node_id": "<id>", "accelerated_network_id": "<domain>" }] } }
  ],
  "next_page_token": "<cursor-or-empty>"
}
```

`switches` is an **ordered list of single-key objects**. Non-leaf entries carry `switches` (their downstream switches); leaf entries carry `nodes` (the compute nodes attached to them). Parent-child relationships come from each entry's `switches` list, not from the order of entries.

Requests that fail with `408`, `429`, `500`, `502`, `503` or `504` are retried with backoff.

Switch entries from every page are accumulated before any graph is built. Only after the final page (empty `next_page_token`) are parent-child relationships resolved and instance topologies emitted. This ensures cross-page ancestry is correct — for example, a spine switch returned on page 1 is correctly recognised as the parent of a leaf switch returned on page 2.

Each node is translated as follows:

| API field | Topograph field |
|---|---|
| `node_id` | Instance ID (matched against the request's instance-to-hostname map) |
| Switch that lists the node under its `nodes` | Leaf (tier 0, closest to node) |
| Parent of the leaf (the switch that lists it under `switches`) | Tier 1 |
| Each further parent, up to the root | Tier 2, 3, and so on |
| `accelerated_network_id` | Accelerator / NVLink domain (`XclrDomainID`) |

Tier assignment is closest-first: tier 0 is the leaf switch directly attached to the node, and each following tier is the parent of the previous one, up to the root. The depth is not fixed; it follows the hierarchy the API returns. A switch listed under several parents uses the last one, and a cycle truncates the path, each with a warning in the log. When `accelerated_network_id` is non-empty the node is placed into that NVLink domain, enabling `topology/block` output.

## Error Handling

A redirect from the DSX API is not followed and fails the request. A `4xx` response from the DSX API (for example `403` when the caller does not own the VPC, or `404` for an unknown VPC) is returned with the same status code, except `401`. A `401` means DSX rejected Topograph's own credentials, so it is returned as `502`, like other upstream failures. A `408` or `429` that persists after the client's own retries is returned as `422`, because the server would otherwise retry the whole generation and add load to an API that is already limiting requests. Token-request failures are returned as `502`, whatever status the token endpoint answered, so they are not mistaken for DSX API errors. The message never includes upstream details. It is `OAuth2 token acquisition failed` when the endpoint rejects the request or cannot be reached, `OAuth2 token request timed out` or `OAuth2 token request canceled` when the request ends early, and `invalid OAuth2 token response` when the endpoint answers with an unusable token, such as one that is malformed or already expired. If the generation deadline expires or the request is cancelled while a token is being requested, the status is `422` instead, as for any other failure of that kind. The page fetch does not retry a token failure, though the server retries the whole `502` request with backoff. Each topology generation requests its own token and reuses it for that generation's pages. Invalid parameters or credentials, such as a missing `vpc_id`, a `token` combined with client credentials, or an `http` `token_url`, return `400`. It returns `422` if generation exceeds its 10-minute total deadline, the request context is cancelled, the API repeats a page token, or pagination exceeds 10,000 pages. These failures use a status the server does not retry, so a stalled or runaway generation occupies the provider for at most 10 minutes instead of being restarted.

## Verifying the Output

Sanity-check the API directly (in-cluster, Envoy supplies auth):

```bash
curl -s "$BASE_URL/v1/topology/vpcs/$VPC_ID/nodes?page_size=100" | jq .
```

Or with an explicit token:

```bash
curl -s -H "Authorization: Bearer $TOKEN" \
  "$BASE_URL/v1/topology/vpcs/$VPC_ID/nodes?page_size=100" | jq .
```

Then trigger topology generation and read the result:

```bash
code=$(curl -s -o submit.txt -w '%{http_code}' -X POST -H "Content-Type: application/json" \
  -d @payload.json http://localhost:49021/v1/generate)
[ "$code" = 202 ] || { echo "submit failed: HTTP $code" >&2; cat submit.txt >&2; exit 1; }
id=$(cat submit.txt)
# 202 means generation is still running. The server aggregates requests for a short
# delay first, and a generation may take up to 10 minutes, so poll for up to 11.
code=202
for _ in $(seq 1 330); do
  code=$(curl -s -o result.txt -w '%{http_code}' "http://localhost:49021/v1/topology?uid=$id")
  [ "$code" != 202 ] && break
  sleep 2
done
case "$code" in
  200) cat result.txt ;;
  202) echo "still pending after 11 minutes" >&2 ;;
  *)   echo "generation failed: HTTP $code" >&2; cat result.txt >&2 ;;
esac
```

This request supplies its own engine and omits `topologyConfigPath`, so the topology config is returned in the response (saved to `result.txt` above), and no file such as `/etc/slurm/topology.conf` is written. Inspect `result.txt` to verify the switch hierarchy for your nodes. To write the file instead, include `topologyConfigPath` in the request.

## Simulation

A `dsx-sim` provider variant is registered for testing without a live API. Instead of calling the topology API, it reads a YAML simulation model and serves it through the same translation path. Select it with `provider.name: dsx-sim` and set these under `provider.params`:

| Parameter | Required | Description |
|---|---|---|
| `modelFileName` | Yes | YAML simulation model to serve. See [Modeling and API Simulation](../modeling.md) for the model-file format, and [Test Mode and Test Provider](./test.md) for how model files are located. |
| `trimTiers` | No | Number of fabric tiers to trim, as for the live provider. |
| `api_error` | No | Simulates a failure: `2` fails creating the client, `3` fails the page fetch with an API error. Any other value behaves normally. |

The `test` provider's parameters, such as `topologyResponseCode`, do not apply to `dsx-sim`.
