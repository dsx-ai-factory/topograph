# Configuration and API

## Configuration

Topograph accepts its configuration file path using `-c` or `--config` (default `/etc/topograph/topograph-config.yaml`). The configuration file is a YAML document. A sample configuration file is located at `config/topograph-config.yaml`.

Choose a provider name from the [supported providers](./overview.md#supported-providers). The configuration file supports the following parameters:

```yaml
# serving topograph endpoint
http:
  # port: specifies the port on which the API server will listen (required).
  port: 49021
  # ssl: enables HTTPS protocol if set to `true` (optional).
  ssl: false

# provider: used with the configured engine and credentials for empty requests.
# Optional only when callers supply the complete selection in each request.
# See the supported providers table in overview.md#supported-providers.
# Credentials are loaded through credentialsPath; creds is not accepted here.
provider:
  name: test
  params: {}

# engine: used with the configured provider and credentials for empty requests.
# Valid names are "slurm", "k8s", "nfd", "slinky", or "graph".
# Optional only when callers supply the complete selection in each request.
engine:
  name: slurm
  params: {}

# requestAggregationDelay: defines the delay before processing a request (required).
# Requests with the same provider/engine names and parameters share a timer.
# Each submission resets that timer; the latest request runs after this delay.
requestAggregationDelay: 15s

# pageSize: sets the page size for topology requests against provider APIs (optional).
# Nautobot uses this as the GraphQL limit and advances offset between pages.
# Non-positive values emit a warning and use the provider default.
pageSize: 100

# ssl: specifies the paths to the TLS certificate, private key,
# and CA certificate (required if `http.ssl=true`).
ssl:
  cert: /etc/topograph/ssl/server-cert.pem
  key: /etc/topograph/ssl/server-key.pem
  ca_cert: /etc/topograph/ssl/ca-cert.pem

# credentialsPath: specifies the path to a YAML file containing API credentials (optional).
# With Helm, config.credentialsSecret must reference a Secret containing
# a credentials.yaml key, regardless of the selected engine. For example:
# `kubectl create secret generic <secret-name> --from-file=credentials.yaml=<path to credentials>`
# For more details about credential configuration, refer to the docs/providers section.
# credentialsPath:

# env: environment variables to set in the Topograph process (optional).
# For PATH, the configured value is appended to the existing PATH.
# env:
#  SLURM_CONF: /etc/slurm/slurm.conf
#  PATH:
```

### Migrating from the flat provider and engine layout

Earlier releases configured the provider and engine as scalars, with parameters in sibling keys.
That layout is no longer accepted:

```yaml
# before
provider: aws
providerParams:
  trimTiers: 1
engine: slurm
engineParams:
  plugin: topology/tree

# after
provider:
  name: aws
  params:
    trimTiers: 1
engine:
  name: slurm
  params:
    plugin: topology/tree
```

The configuration file is decoded strictly: an unknown key (including `providerParams`, `engineParams`,
or a misspelled key under `provider` or `engine`) and a scalar `provider` or `engine` make the server fail
to start with an error naming the key. `provider.creds` is rejected in the config file; provider
credentials come from `credentialsPath` or from the request.

### Provider and engine selection

Topograph selects the provider, credentials, and engine together from one source.
Provider, credential, and engine fields are never mixed with server configuration.
Deployment settings such as `pageSize` and `nodeMetadata` still apply to all requests.

- If both the provider and engine sections are empty, Topograph uses the configured
  `provider`, credentials loaded from `credentialsPath`, and `engine` together.
- If either section is nonempty, the request must supply both provider and engine
  names, plus all parameters and credentials required by those implementations.
  Missing fields are not filled from server configuration, even when the request
  names the configured provider or engine. Implementation defaults still apply;
  providers that do not require explicit credentials may omit them.

A section is empty when its name is empty and its parameter and credential maps
are absent, `null`, or empty. Omitted and `null` sections are also empty. The node
list does not affect configuration selection.

For example, `{"provider":{"name":"test"}}` is rejected with HTTP 400 because
it has no engine, even if an engine is configured on the server. A request such as
`{"provider":{"name":"test"},"engine":{"name":"slurm"}}` uses only request
configuration and implementation defaults. To use server configuration for
provider, credentials, and engine together, send `{}` or an empty request body;
a request containing only `nodes` also uses server configuration.
Clients that previously supplied partial overrides must now send a complete
provider/credentials/engine selection or omit all of it to use configuration.

The Node Observer always sends `{}` and relies on this complete server configuration.
Helm maps `provider.name` and `provider.params` to the nested `provider` mapping,
and `engine.name` and `engine.params` to the nested `engine` mapping.
`config.credentialsSecret` supplies the API server's credentials file. A nonempty
`provider.creds` map, intended only for nonsecret identifiers, instead selects a
separate file in the API ConfigMap; that map takes precedence over the Secret
as a whole. The maps are never merged. Store secrets in `config.credentialsSecret`.
For standalone deployments, configure the API server with the provider, parameters,
credentials, and engine previously supplied by the observer.

### Node instance ID and region sources

By default, Kubernetes node identity comes from the `topograph.run/instance` and
`topograph.run/region` annotations written by the Node Data Broker. To reuse
existing node metadata, set `nodeMetadata` in the Topograph configuration file:

```yaml
nodeMetadata:
  instanceID:
    type: annotation
    key: example.com/instance-id
  region:
    type: label
    key: topology.kubernetes.io/region
```

Each field independently selects a `label` or `annotation` and a valid Kubernetes
metadata key. For instance IDs, `type: providerID` reads `spec.providerID` directly;
omit `key` for this source. It trims surrounding whitespace and removes the
`<provider>://` prefix when present, retaining the complete remaining ID (including
any path). For example, `vultr://instance-a` resolves to `instance-a`. A plain ID
is used unchanged. This source is not supported for `region`.

Omit `nodeMetadata` or set it to `null` to retain both default annotation sources. When `nodeMetadata` is non-null, both `instanceID` and `region`
are required, each with non-empty `type` and, for labels and annotations, `key`.
Empty sections (`{}`), missing or null sources, unsupported source types, and invalid metadata keys fail startup.
Configured values are trimmed of surrounding whitespace. Missing or empty values
are logged and treated as unavailable, without falling back to the default
annotation; nodes without the required identity are excluded from automatic
instance resolution.

Source selection applies to Kubernetes node reads throughout provider discovery
and engine translation. It does not change explicitly supplied request node
mappings, broker output keys, or non-Kubernetes discovery. The selected values are
used in memory; Topograph does not copy them into annotations on the cluster's
Nodes. Source values are read on each topology generation; changing them alone
does not trigger the node observer. After changing source values, submit a new
topology request to `/v1/generate` to refresh the topology.

With Helm, place the same section under `config.nodeMetadata`. Set
`nodeDataBroker.enabled: false` when existing sources also cover any other
metadata or node-local discovery required by your provider. The node observer
then skips broker readiness checks. Restart the Topograph deployment after
changing its configuration.

### Node Data Broker GPU/NIC discovery

The broker's optional `addons.nicTopology` section publishes
GPU/NIC locality and optional LLDP switch names. In Helm, configure the top-level
`addons` values, separately from API node identity settings under
`config.nodeMetadata`. Set `switchSource.name: host-lldp`; the optional
`switchSource.hostLLDP.socket` defaults to `/var/run/lldpd.socket`. The broker publishes PCI-backed NICs with LLDP neighbors, retaining their GPU
mappings when a neighbor supplies no switch name. See the [plugin configuration and mapping
contract](reference/nic-topology.md#configuration) for GPU discovery requirements,
refresh behavior, and validation.

## API

Topograph exposes five endpoints for interacting with the service. Below are the details of each endpoint:

### 1. Health Endpoint

- **URL:** `GET http://<server>:<port>/healthz`
- **Description:** This endpoint verifies the service status. It returns a "200 OK" HTTP response if the service is reachable.

### 2. Topology Request Endpoint

- **URL:** `POST http://<server>:<port>/v1/generate`
- **Description:** This endpoint is used to request a new cluster topology.
- **Payload:** The request body is a JSON object organized into three top-level sections:

  - **provider**: Selects the topology source and provides provider-specific authentication and parameters. May be omitted with the engine section to use server configuration; otherwise both names must be supplied.
    - **name**: (required when either provider or engine configuration is supplied) A name from the [supported providers](./overview.md#supported-providers).
    - **creds**: A key-value map of provider-specific credentials and authentication identifiers. Required when the selected provider needs explicit credentials; see its provider guide.
    - **params**: (optional) A key-value map with provider-specific parameters. For the [`http`](./providers/http.md#parameters-and-credentials) provider, these include the endpoint, authentication settings, pagination, and response parsing. The `test` provider uses these parameters for response simulation; for complete behavior and examples, see [Test Mode and Test Provider](./providers/test.md).
      - **topologyLabels**: Required for [`k8s-node-labels`](./providers/k8s-node-labels.md). A nonempty list of distinct Node label keys, closest fabric tier first. An optional `nodeSelector` map filters Nodes. `requireReady` enables readiness filtering (default `false`); `onMissingLabel` chooses `skip` (default) or `fail` for Nodes with incomplete labels.
      - **accelerator**: (optional) Used in: [`dra`, `infiniband-k8s`, `infiniband-bm`]. Configures accelerator-domain discovery independently of network-fabric discovery. For InfiniBand, omitting this section or setting it to an empty object disables accelerator-domain discovery. DRA supports only `kubernetes-label` and retains its legacy `nvidia.com/gpu.clique` default when the section is omitted.
        - **source**: (required when `accelerator` is non-empty) `nvidia-smi`, `kubernetes-label` (`dra` and `infiniband-k8s`), or `none`. DRA accepts only `kubernetes-label`.
        - **kubernetesLabel.key**: (required for `kubernetes-label`) Kubernetes Node label read as the accelerator-domain ID. No default is assumed for an explicit section.
        - For `infiniband-k8s`, a request with `source: nvidia-smi` reads accelerator-domain annotations previously collected by the node-data-broker. The request does not run `nvidia-smi` or reconfigure the broker. Deploy the broker with the same accelerator source before sending the request; see [Helm node-data-broker settings](./providers/infiniband.md#helm-node-data-broker-settings).
  - **engine**: Selects the topology output and provides engine-specific parameters. May be omitted with the provider section to use server configuration; otherwise both names must be supplied.
    - **name**: (required when either provider or engine configuration is supplied) A string specifying the topology output, either `slurm`, `k8s`, `nfd`, `slinky`, or `graph`.
    - **params**: (optional) A key-value map with engine-specific parameters.
      - **plugin**: (optional) Used in: [`slurm`, `slinky`]. A string specifying the cluster-wide topology plugin: `topology/tree` or `topology/block`. For `slurm`, this defaults to `topology/tree` when neither `plugin` nor `topologies` is set. Do not set `plugin` together with `topologies`.
      - **blockSizes**: (optional) Used in: [`slurm`, `slinky`]. An array of block sizes for `topology/block`.
      - **blockName**: (optional) Used in: [`slurm`, `slinky`]. Derives names for `topology/block` blocks from their node names. If specified, both nested fields are required. A block whose nodes don't all match `nodeNameRegexp`, or whose nodes expand to different or empty names, is dropped from the output with a warning naming the domain; the rest of the topology is still generated. Two different blocks that expand to the same name is a hard failure, since it's ambiguous which one is misconfigured. Empty complemented blocks retain their generated names.
        - **nodeNameRegexp**: (required with `blockName`) A Go regular expression applied to every node name in the block. The expression is not implicitly anchored.
        - **format**: (required with `blockName`) A Go regexp expansion template used to construct the block name from capture groups, for example `domain${1}_rack${2}`.
      - **topologyConfigPath**: Used in: [`slurm`, `slinky`, `graph`]. Optional for `slurm` and `graph`; required for `slinky`. For `slurm`, a file path for the topology configuration; if omitted, the topology config content is returned in the HTTP response. For `slinky`, the key for the topology config in the ConfigMap. For `graph`, a writable file path on the Topograph host where instance JSON should be created or overwritten; the parent directory must exist. If omitted, the JSON is returned in the topology result.
      - **topologies**: (optional) Used in: [`slurm`, `slinky`]. A map of named per-partition topology settings. Do not set top-level `plugin` together with `topologies`.
        - **plugin**: Used in: [`slurm`, `slinky`]. A required string specifying the per-partition topology plugin: `topology/tree`, `topology/block`, or `topology/flat`.
        - **blockSizes**: (optional) Used in: [`slurm`, `slinky`]. An array of block sizes for `topology/block`.
        - **blockName**: (optional) Used in: [`slurm`, `slinky`]. Per-topology form of `blockName`, with the required nested `nodeNameRegexp` and `format` fields.
        - **nodes**: (optional) Used in: [`slurm`, `slinky`]. An explicit list of SLURM nodes for this topology. If omitted, Topograph can discover membership from `podSelector` (`slinky` only) or `partition`.
        - **partition**: (optional) Used in: [`slurm`, `slinky`]. A SLURM partition name used to discover nodes with `scontrol show partition` when `nodes` is not set. For `slinky`, this fallback is used only when the topology entry does not set `podSelector`.
        - **podSelector**: (optional) Used in: [`slinky`]. A Kubernetes label selector for slurmd pods in this partition. `nodes` and `podSelector` are mutually exclusive on the same topology entry.
        - **clusterDefault**: (optional) Used in: [`slurm`, `slinky`]. If `true`, marks this topology as the default for nodes not assigned to another topology; commonly used with `plugin: topology/flat`.
      - **reconfigure**: (optional) Used in: [`slurm`]. If `true`, invoke `scontrol reconfigure` after writing to `topologyConfigPath`. It has no effect when the topology is returned without writing a file. Default `false`.
      - **namespace**: Used in: [`slinky`]. The required namespace where the SLURM cluster is running. The NFD namespace is deployment-scoped and cannot be supplied in a topology request; Helm deployments configure it with the top-level `nfdNamespace` value.
      - **podSelector**: Used in: [`slinky`]. A required Kubernetes label selector for pods running SLURM nodes.
      - **nodeSelector**: (optional) Used in: [`k8s`, `nfd`, `slinky`]. A Kubernetes node label map that filters which nodes participate in topology generation.
      - **fabricLabels**: (optional) Used in: [`k8s`]. Closest-first array of Kubernetes label keys for fabric tiers. If omitted, every discovered fabric tier uses its default numbered key; if provided, tiers beyond the array are omitted.
      - **acceleratorLabel**: (optional) Used in: [`k8s`]. Kubernetes label key for the accelerator domain. Defaults to `accelerator.topograph.run/domain`. The optional accelerator sub-domain always uses `accelerator.topograph.run/sub-domain`.
      - **acceleratorDomainSourceLabel**: (optional) Used in: [`k8s`, `nfd`, `slinky`]. Existing Kubernetes Node label used as the authoritative accelerator-domain source. There is no default. Source-label overrides suppress provider accelerator sub-domains. For `k8s` and `nfd`, nodes without a non-empty source value retain their provider-derived accelerator domains. For Slinky block topology, those nodes are excluded from label-backed domains; generation fails if no usable label-backed domains can be constructed. For `k8s`, this parameter cannot be set together with `acceleratorLabel`, and the source label is never overwritten.
      - **topologyConfigmapName**: Used in: [`slinky`]. The required name of the ConfigMap containing the topology config.
      - **useDynamicNodes**: (optional) Used in: [`slinky`]. If `true`, Kubernetes nodes matched by the Node Selector will be annotated with the topology spec.
      - **configUpdateMode**: (optional) Used in: [`slinky`]. By default, the full topology YAML is written in the Slurm ConfigMap. `skeleton-only` overrides to include switches or blocks only (no node lines); `none` skips updating the topology key in the ConfigMap.
  - **nodes**: (optional) Supplies the cluster nodes used for topology generation as an array of regions mapping instance IDs to node names.

Kubernetes client rate limits are deployment settings, not topology request
parameters. Helm deployments configure them with `kubeClient.qps` and
`kubeClient.burst`; the chart exposes those values to Topograph as `KUBE_QPS`
and `KUBE_BURST`.

Example:

```json
{
  "provider": {
    "name": "aws",
    "creds": {
      "accessKeyId": "id",
      "secretAccessKey": "secret"
    }
  },
  "engine": {
    "name": "slurm",
    "params": {
      "plugin": "topology/block",
      "blockSizes": [30, 120]
    }
  },
  "nodes": [
    {
      "region": "region1",
      "instances": {
        "instance1": "node1",
        "instance2": "node2",
        "instance3": "node3"
      }
    },
    {
      "region": "region2",
      "instances": {
        "instance4": "node4",
        "instance5": "node5",
        "instance6": "node6"
      }
    }
  ]
}
```

- **Response:** Returns "202 Accepted" with a plain-text request ID after parsing the payload, selecting configuration, and validating the provider and engine names. Malformed JSON, missing names, or unsupported names return HTTP 400; unsupported HTTP methods return HTTP 405. Provider and engine parameter validation, credential validation, and discovery generally run asynchronously; their errors are returned by `/v1/topology` or `/v1/lookup` after acceptance. The `test` provider can simulate immediate errors as described in [Test Mode and Test Provider](./providers/test.md).
- **Request ID and aggregation:** The ID is a deterministic hash of the resolved provider name and parameters and engine name and parameters. Credentials and `nodes` are excluded. Submitting the same selection again returns the same ID, resets its aggregation timer, and replaces its pending payload with the latest submission. It also replaces any previously stored result for that ID with a pending status.

### 3. Topology Result Endpoint

- **URL:** `GET http://<server>:<port>/v1/topology`
- **Description:** This endpoint retrieves the result of a topology request.
- **URL Query Parameters:**
  - **uid**: Required. Specifies the request ID returned by the topology request endpoint. Omitting it returns HTTP 400; unsupported HTTP methods return HTTP 405.
- **Response:** Depending on the request's execution stage, this endpoint can return:
  - "200 OK" - The request has completed successfully.
  - "202 Accepted" - The request is still in progress and has not completed yet.
  - "404 Not Found" - The specified request ID is not retained in this server's result cache.
  - Other error responses encountered by Topograph during request execution.

Results are held in an in-memory LRU cache of up to 100 request IDs and are lost
when the server restarts. A completed response contains the engine's output or
acknowledgement as plain text (`Content-Type: text/plain; charset=utf-8`), even
when the output itself is JSON.

Example usage:

```bash
id=$(curl -s -X POST -H "Content-Type: application/json" -d @payload.json http://localhost:49021/v1/generate)

curl -s "http://localhost:49021/v1/topology?uid=$id"
```

### 4. Topology Lookup Endpoint

- **URL:** `POST http://<server>:<port>/v1/lookup`
- **Description:** This endpoint retrieves the result of a topology request identified by its payload rather than by request ID. Topograph derives the request ID from the provider name and parameters and the engine name and parameters; credentials and the node list are not part of it. A client that still holds the payload can therefore read the result without storing the ID returned by the topology request endpoint. This endpoint never starts a new topology generation.
- **Payload:** The same JSON object accepted by the topology request endpoint. Provider, credentials, and engine are selected together from one source using the [same rules](#provider-and-engine-selection) as `/v1/generate` before the request ID is computed.
- **Response:** The same status codes as the topology result endpoint:
  - "200 OK" - The matching request has completed successfully, and the topology is returned in the body.
  - "202 Accepted" - The matching request is still in progress.
  - "404 Not Found" - No result is retained for this payload's resolved request ID (including after eviction or server restart).
  - Other error responses encountered by Topograph during request execution.

Example usage:

```bash
curl -s -X POST -H "Content-Type: application/json" -d @payload.json http://localhost:49021/v1/lookup
```

### 5. Metrics Endpoint

- **URL:** `GET http://<server>:<port>/metrics`
- **Description:** This endpoint serves Prometheus metrics for the API server on the same port as the rest of the API. Topograph-specific metrics are `topograph_version`, `topograph_http_request_duration_seconds`, `topograph_request_duration_seconds`, `topograph_missing_topology`, `topograph_validation_error_total`, and the [configured topology refresh gauges](architecture.md#metrics).
