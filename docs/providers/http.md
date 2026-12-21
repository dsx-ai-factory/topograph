# HTTP API Topology Provider

The `http` provider reads topology from any HTTPS endpoint that returns JSON
inventory records, so a cloud or on-premises inventory service can feed
Topograph without a dedicated provider. Each record describes one compute
instance: its fabric path (switch IDs, closest to the node first) and an
optional accelerator domain such as an NVLink partition.

This page is the configuration reference. If you operate a cloud and want
Topograph to support it, start with the
[onboarding guide](../get-started/onboard-http-provider.md).

## Prerequisites

- An HTTPS endpoint reachable from the Topograph server, with a certificate
  trusted by the server's system trust store. Plain HTTP is rejected.
- Instance IDs in the response that match the IDs Topograph is asked about:
  - Kubernetes: read from a node label or annotation through
    [`nodeMetadata`](../api.md#node-instance-id-and-region-sources). The Node
    Data Broker does not support this provider; disable it (see
    [Kubernetes](#kubernetes)).
  - Slurm and direct API calls: the request's `nodes` field maps instances to
    nodes.

## Parameters and credentials

[Parameters](#parameters) say where and how to read the API and hold no
secrets. Credentials are the secrets, as a flat map of string values. Both
always come from the same source, never one from each:

| Source | Parameters | Credentials |
|---|---|---|
| Topograph config | `provider.params` (config file or Helm values) | Credentials file (`credentialsPath`, or `config.credentialsSecret` in Helm) |
| Topology request | `provider.params` | `provider.creds` |

A request with empty provider and engine sections uses the server's provider,
parameters, credentials, and engine. Any other request must supply all of them;
nothing falls back to server configuration. See
[Provider and engine selection](../api.md#provider-and-engine-selection).

Credentials are never placed in URLs, static headers, or logs. Do not put
working secrets in repository files.

### Authentication

Set under `auth` in the parameters. A nonempty `auth` block must set `type`,
and a flow block that does not match the type (for example `oauth2` with
`type: basic`) is rejected.

| `auth.type` | Settings | Credential keys | Behavior |
|---|---|---|---|
| `none` | | | No authentication header. |
| `basic` | | `username`, `password` | `Authorization: Basic …` |
| `apiKey` | `headerName` (required), such as `X-API-Key` | `apiKey` | The key is sent in that header. |
| `oauth2` | `oauth2.tokenUrl` (required, HTTPS); `oauth2.scopes`; `oauth2.authStyle`: `basic` (default) or `form` | `clientId`, `clientSecret` | Client credentials grant. The token is reused across pages and retries and renewed before it expires. |
| `bearer` | `bearer.url` (required, HTTPS); `bearer.tokenPointer` (required JSON Pointer, such as `/access_token`); `bearer.method`: `POST` (default) or `PUT`; `bearer.encoding`: `json` (default) or `form` | Any keys; the whole map is the login body, with field names unchanged | Custom login, once per discovery. No expiry handling. |

Tokens are never shared between discoveries.

## Parameters

Unknown fields are rejected before any network call, so a typo or a misplaced
secret fails with HTTP 400 that names the key but not the value.

### Top level

| Field | Default | Description |
|---|---|---|
| `request` | required | Endpoint and static request settings; see [Request](#request). |
| `auth` | `type: none` | See [Authentication](#authentication). |
| `pagination` | `mode: none` | See [Pagination](#pagination). |
| `parsing` | `type: default` | See [Response format](#response-format). |
| `missingNodes` | `error` | `error` fails when a requested node has no record. `warn` logs up to 10 missing node names and places them under `no-topology`. |
| `trimTiers` | `0` | Remove this many outermost fabric tiers (any nonnegative integer; more than the fabric depth removes all). |

The page size is the server-level `pageSize` setting (default 100).

### Limits

These limits are fixed:

| Limit | Value | When exceeded |
|---|---|---|
| One discovery, including login, every page, and retries | 5 minutes | HTTP 504 |
| One request attempt (topology, token, or login), including reading the body | 30 seconds | A topology attempt is retried; HTTP 504 when every attempt times out |
| One page | 32 MiB | HTTP 502, not retried |
| Pages per discovery, including the empty final page | 1000 | HTTP 502 |

### Request

| Field | Description |
|---|---|
| `request.url` | Required. Absolute `https` URL with no query string, fragment, or user information. |
| `request.method` | Only `GET`, the default. |
| `request.headers` | Static headers. `Accept: application/json` is added when absent. `Authorization`, `Proxy-Authorization`, `Host`, `Content-Length`, the API-key header, and the same header given twice in different case are rejected. |
| `request.query` | Static query parameters, such as `status: active`. Names used by pagination are rejected. |
| `request.body` | Reserved; rejected when set. |

### Pagination

| Field | Modes | Default | Description |
|---|---|---|---|
| `mode` | | `none` | `none` (one request), `page`, `offset`, or `cursor`. |
| `sizeParam` | all | not sent | Query parameter that carries the page size. |
| `pageParam` | page | `page` | Query parameter that carries the page number. |
| `initialPage` | page | `1` | First page number: `0` or `1`. |
| `offsetParam` | offset | `offset` | Query parameter that carries the item offset, which advances by the number of items returned. |
| `initialOffset` | offset | `0` | First offset. |
| `cursorParam` | cursor | `cursor` | Query parameter that carries the cursor; omitted on the first request. |
| `completion` | page, offset | `empty` | `empty` stops at the first page with no items. `short` also stops at a page with fewer items than the page size, and requires `sizeParam`. |

Cursor mode stops when the next cursor is missing, `null`, or `""`; a cursor
seen earlier in the same discovery fails with HTTP 502. Settings that do not
apply to the selected mode are rejected.

### Response format

#### Default parser

With `parsing` omitted, the response must look like this:

```json
{
  "items": [
    {
      "instance_id": "instance-01",
      "region": "region-a",
      "network_path": ["leaf-1", "spine-1", "core-1"],
      "accelerator_domain": "nvl-01"
    }
  ],
  "next_cursor": "opaque-token"
}
```

| Field | Description |
|---|---|
| `items` | Required array of records; empty when there are no results. |
| `instance_id` | Required nonempty string, matched exactly, including case. |
| `network_path` | Switch IDs, closest to the node first, any depth. Excludes the node itself. |
| `accelerator_domain` | Accelerator interconnect domain, such as an NVLink partition ID. |
| `region` | When present, must equal the requested instance's region (not checked when the request names none). |
| `next_cursor` | Next cursor in cursor mode; ignored otherwise. |

Each matched record needs `network_path`, `accelerator_domain`, or both. All
IDs must be JSON strings; numbers are not converted.

#### Field-mapping parser

Set `parsing.type: mapping` to read an existing response shape with
[JSON Pointers](https://www.rfc-editor.org/rfc/rfc6901):

| Field | Description |
|---|---|
| `itemsPointer` | Required. Pointer to the items array; `""` for a top-level array. |
| `fields.identity` | Required. Pointer, relative to each item, to the instance ID. |
| `fields.networkPath` | Pointer to the closest-first array of switch IDs. |
| `fields.acceleratorDomain` | Pointer to the accelerator domain ID. |
| `fields.region` | Pointer to the region. |
| `fields.nextCursor` | Cursor mode only. Pointer, relative to the whole response, to the next cursor. |

`networkPath`, `acceleratorDomain`, or both are required. Pointers only select
values; they do not compute, join, reverse, or flatten. If your API lists
switches root first or spreads them across fields, adapt the API (see the
onboarding guide).

## Validation

Records for instances that were not requested are ignored, but each must have a
nonempty string identity. Matched records are validated together; any of these
fails the whole discovery with HTTP 502:

- An instance appears more than once (even identically), or its region differs
  from the requested one.
- A switch has different parents in different paths: `[leaf-1, spine-a]`
  conflicts with `[leaf-1, spine-b]` and with `[leaf-1]`. Paths may differ in
  length when shared switches agree on the path to the root, such as
  `[leaf-1, spine-1, core-1]` and `[spine-1, core-1]`.
- A path repeats a switch, or uses a requested instance ID or the reserved ID
  `no-topology` as a switch ID.
- A switch or accelerator domain ID appears in more than one region.

In the request, instance IDs must be unique across regions and each node must
map to one instance (HTTP 400 otherwise). An empty request returns an empty
graph without calling the API.

## Errors and retries

| Failure | HTTP status |
|---|---|
| Invalid parameters, credentials, or request | 400 |
| Token or login endpoint failure | The identity endpoint's status |
| Topology endpoint answers with a 4xx or 5xx error | The endpoint's status |
| Topology endpoint answers with a redirect (3xx) | 502 |
| Topology endpoint unreachable (connection or TLS failure) | 502 |
| Oversize response, invalid JSON, validation, or missing nodes | 502 |
| Discovery canceled | 408 |
| Discovery deadline exceeded, or every attempt timed out | 504 |

Topology requests are retried up to four times (five attempts) on transport
errors, including a connection dropped while reading the body, on attempts that
exceed 30 seconds, and on HTTP 408, 429, 500, 502, 503, and 504. Backoff is
exponential from 500 ms, or the `Retry-After` delay (capped at five minutes).
Token and login requests are not retried.

Redirects are never followed, so credentials reach only the hosts in the
parameters. Errors and logs omit URLs, query values, response bodies, and
credentials. The whole inventory is validated before the graph is built, so a
failure never produces a partial topology.

## Configuration examples

### Topograph config file

```yaml
provider:
  name: http
  params:
    request:
      url: https://topology.example.com/v1/nodes
    auth:
      type: oauth2
      oauth2:
        tokenUrl: https://identity.example.com/oauth/token
        scopes: [topology.read]
    pagination:
      mode: cursor
      sizeParam: limit
engine:
  name: slurm
pageSize: 200
credentialsPath: /etc/topograph/credentials.yaml
```

with `/etc/topograph/credentials.yaml`:

```yaml
clientId: <CLIENT_ID>
clientSecret: <CLIENT_SECRET>
```

### Kubernetes

Read instance IDs from an existing node label or annotation and disable the Node
Data Broker:

```yaml
provider:
  name: http
  params:
    request:
      url: https://topology.example.com/v1/nodes
    auth:
      type: apiKey
      headerName: X-API-Key
    pagination:
      mode: page
      sizeParam: per_page
engine:
  name: k8s
config:
  credentialsSecret: topograph-http-credentials
  nodeMetadata:
    instanceID:
      type: label
      key: example.com/instance-id
    region:
      type: label
      key: topology.kubernetes.io/region
nodeDataBroker:
  enabled: false
```

Create the secret from a `credentials.yaml` file holding `apiKey: <API_KEY>`:

```bash
kubectl create secret generic topograph-http-credentials --from-file=credentials.yaml=<path>
```

### Direct request

A request that brings its own credentials brings its own parameters too:

```json
{
  "provider": {
    "name": "http",
    "creds": { "username": "<USERNAME>", "password": "<PASSWORD>" },
    "params": {
      "request": { "url": "https://topology.example.com/v1/nodes" },
      "auth": { "type": "basic" }
    }
  },
  "engine": { "name": "graph" },
  "nodes": [
    { "region": "region-a", "instances": { "instance-01": "worker-01", "instance-02": "worker-02" } }
  ]
}
```

## Verifying the output

Save a request as `payload.json`, then:

```bash
id=$(curl -s -X POST -H "Content-Type: application/json" -d @payload.json http://localhost:49021/v1/generate)
curl -s -w '\nHTTP %{http_code}\n' "http://localhost:49021/v1/topology?uid=$id"
```

Repeat the second request while it prints `HTTP 202`. With the `graph` engine,
each instance's `network_layers` should list its switches closest first, and
instances sharing an accelerator domain should have the same
`accelerator.topograph.run/domain` value in `labels`. Run Topograph with `-v 4`
to log the item count of each page.

## Simulation

`http-sim` answers from a Topograph model file instead of a live endpoint, and
runs the records through the same matching as `http`. It needs no endpoint,
credentials, or network access.

| Parameter | Description |
|---|---|
| `modelFileName` | Required. Model basename from `tests/models/` (such as `small-tree.yaml`), or a file path. |
| `trimTiers` | Remove this many outermost fabric tiers. Default 0. |
| `missingNodes` | `error` (default) or `warn`, as for `http`. |
| `api_error` | `1` fails the request with 502. `400` to `599` fails it with that status. Default 0. |

Other `http` parameters are rejected, and `pageSize` is ignored. Use model node
names as instance IDs. A node's region is its `topology.kubernetes.io/region`
label (`none` if unset), so a request for another region fails. Model instance
labels are kept, and sub-domains are dropped because the response format has no
sub-domain field. Engines that support provider `GetComputeInstances` get every
model node when a request names none.

```json
{
  "name": "http-sim",
  "params": { "modelFileName": "small-tree.yaml" }
}
```

See [Modeling and API Simulation](../modeling.md) for the model format.
