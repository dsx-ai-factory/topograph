# GPU/NIC Locality and Switch Metadata

Status: Implemented in Topograph; consumer integration remains outside this design.

## Summary

Topograph discovers the GPUs with the best PCIe locality to each PCI-backed NIC
that has an LLDP neighbor. It publishes the result, together with the NIC's MAC
address and optional LLDP switch metadata, as one `NodeNICTopology` custom
resource per Kubernetes Node. A consumer such as the SR-IOV DRA driver can turn
that information into NIC device attributes for Kubernetes DRA allocation.

The implementation lives in `pkg/addons/nictopology`, with PCI hierarchy and
Data Direct helpers in `pkg/pcitopo`. The operator-facing configuration and
resource contract are documented in [NIC Topology and Switch
Discovery](../reference/nic-topology.md).

## Problem and Scope

A NIC's physical PCI function may not describe the path used for GPU traffic.
When a matching NVIDIA Data Direct (DD) function exists, that function's path is
authoritative. Selecting GPUs from the physical NIC's path instead can publish
an incorrect preference.

Topograph joins host NIC identities, LLDP neighbors, GPU identities, and PCI
paths to compute the preferred GPU set for each NIC. LLDP neighbor presence
selects the NICs to publish; neighbor names and identifiers provide optional
switch metadata. Topograph does not derive rail IDs from interface names or
assign logical network rails.

This feature is independent of `provider.name`, the canonical `topology.Graph`,
and the labels written by topology engines. Topograph does not create or modify
`ResourceSlice` objects. DRA attribute names, `ResourceClaim` templates,
cross-driver matching, workload placement, and application rail usage belong
to consumers and are outside this design.

DPU-backed host-visible NICs or VFs can participate when they satisfy the same
PCI and topology discovery requirements. Allocating a DPU itself requires a
separate integration that maps NIC identities to DPU identities.

## Component Responsibilities

| Component | Responsibility |
|---|---|
| Node Data Broker | Collect local NIC, LLDP and GPU/PCI data, select preferred GPUs, and publish its Node's resource |
| Node Observer | Clean up this release's resources on disablement and reconcile stale resources while enabled |
| Topology provider and engine | Continue discovering and translating canonical topology independently |
| SR-IOV DRA driver or other consumer | Validate the resource and translate it into attributes on devices it manages |

The broker performs its existing provider annotation operation before starting
the addon refresh loop. Providers without an annotation handler skip annotation
updates. Once started, collection and publication run in a background loop while
the broker serves its health endpoint. The observer never discovers hardware.

```text
host sysfs -> interface -> NIC PCI address + MAC ------+
host LLDP  -> neighbor presence + switch metadata -----+-> join and select -> NodeNICTopology
host sysfs + NVIDIA procfs + cached VPD -> GPU paths ---+
```

## Discovery and Mapping

### 1. Enumerate NICs and bind LLDP neighbors

Enumerate `/sys/class/net`, resolve each interface's `device` symlink to a
normalized lowercase PCI address (`dddd:bb:ss.f`), and skip virtual interfaces
and devices on other buses. Read the current interface MAC address from
`address`. An unparsable MAC is logged and omitted; other read errors can fail
the collection. This is the address currently in use, including any
administrative override on a VF or bond member.

Run `lldpcli -f json0 show neighbors details` against the configured host
`lldpd` socket. Keep only PCI-backed interfaces with neighbors. No interface
regular expression or rail-ID template is required. Bonds, bridges and
representors are not implicitly unwrapped into underlying devices.

For each retained interface, collect the remote chassis system name as
`switchName`, chassis ID as `switchChassisId`, and port ID as `switchPortId`.
Each field is optional; a neighbor without these values still selects its NIC.
Identifiers retain their LLDP subtype, with recognized MAC values normalized.
An identifier is never substituted for a missing name. Repeated identical
values are deduplicated; conflicting nonempty names or identifiers fail the
refresh. Multiple NICs may share a switch, but two selected interfaces cannot
claim the same PCI key.

### 2. Build GPU and PCI topology

Production collection reads host sysfs and the NVIDIA driver's procfs entries.
It does not execute `nvidia-smi` or access GPU Operator pods. `nvidia-smi` output
is a comparison source for tests and hardware validation.

- GPUs are NVIDIA PCI display controllers bound to the `nvidia` driver.
  Devices bound to `vfio-pci` are skipped. Stable UUIDs come from
  `/proc/driver/nvidia/gpus/<pci-address>/information`.
- NIC topology rows represent PCI functions with RDMA devices under their
  `infiniband` directory. The legend names each row using its RDMA device name.
- PCI paths come from the hierarchy under `/sys/devices` and NUMA node data.
  The generated matrix contains GPU columns and NIC/DD rows; it does not need
  GPU-to-GPU, NVMe, CPU-affinity or NUMA-affinity columns.
- ConnectX-8 DD functions (`15b3:2100`) are paired with network physical
  functions sharing their PCI VPD `V3` UUID, and with those functions' VFs.
  An unpaired DD function is an error rather than a reason to fall back to a
  physical NIC path.

The kernel restricts VPD reads to root. The chart's `vpd-reader` init container
runs the broker image as UID 0 with all capabilities dropped and host sysfs
read-only. It records VPD and per-function read errors in
`/var/run/topograph/vpd.json` on a shared emptyDir. The long-running non-root
broker reads this cache only when DD functions are present. Restart the pod
after adapter replacement to refresh the cached VPD.

GPU and NIC aliases are assigned in PCI address order. DD aliases follow the
order of the NICs they serve, with an entry per paired RDMA NIC function.
Aliases can differ from `nvidia-smi` numbering: compare device names and stable
identities, not index labels.

### 3. Resolve the authoritative row and select GPUs

Resolve a DD row first, then a NIC row only if no DD match exists. For each row
type, try the following identity evidence in order:

1. Interface name or RDMA device names from the interface's
   `device/infiniband` directory.
2. Exact PCI address, resolving the legend device under `class/infiniband` or
   `class/net`.
3. An explicit PF/VF relationship through the VF's `physfn` symlink, in either
   direction. Sibling VFs do not match merely because they share a PF.

More than one candidate at the first matching level is an error, even if the
candidates would select identical GPUs. Missing devices or an absent `physfn`
provide no fallback evidence; malformed identities and other lookup errors
fail collection. The published key always remains the collected NIC's PCI
address, including when a related PF or VF supplies the topology row.

A matched DD row is authoritative regardless of whether its rank is closer or
farther than the physical NIC row. There is no comparison between those rows
and no fallback to a physical NIC row with a better rank. Within the selected
row, keep every GPU tied at the closest path category:

```text
PIX < PXB < PHB < NODE < SYS
```

`PIX` crosses at most one PCIe switch or root port below the common point;
`PXB` crosses multiple PCIe switches without reaching the host bridge; `PHB`
meets at a host bridge; `NODE` crosses host bridges on the same NUMA node;
`SYS` crosses NUMA nodes or has unknown NUMA placement. A PCIe switch's
upstream and downstream ports count as one bridge. `X` and GPU-to-GPU `NV#`
paths do not participate in NIC/GPU selection.

Sort selected GPUs by UUID. Missing topology matches produce
`mappingMode: none`; unknown path categories, missing GPU inventory identities,
and ambiguous joins fail the refresh.

## Data Direct Example

The following matrix is the DD/GPU/NIC portion of the captured `nvidia-smi topo -all -m` output:

```text
      GPU0  GPU1  GPU2  GPU3  NIC0  NIC1  NIC2  NIC3  NIC4  NIC5  DD0   DD1   DD2   DD3
GPU0  X     NV18  NV18  NV18  SYS   SYS   NODE  NODE  SYS   SYS   NODE  PXB   SYS   SYS
GPU1  NV18  X     NV18  NV18  SYS   SYS   NODE  NODE  SYS   SYS   PXB   NODE  SYS   SYS
GPU2  NV18  NV18  X     NV18  NODE  NODE  SYS   SYS   NODE  NODE  SYS   SYS   NODE  PXB
GPU3  NV18  NV18  NV18  X     NODE  NODE  SYS   SYS   NODE  NODE  SYS   SYS   PXB   NODE
NIC0  SYS   SYS   NODE  NODE  X     PIX   SYS   SYS   NODE  NODE  SYS   SYS   NODE  NODE
NIC1  SYS   SYS   NODE  NODE  PIX   X     SYS   SYS   NODE  NODE  SYS   SYS   NODE  NODE
NIC2  NODE  NODE  SYS   SYS   SYS   SYS   X     NODE  SYS   SYS   NODE  NODE  SYS   SYS
NIC3  NODE  NODE  SYS   SYS   SYS   SYS   NODE  X     SYS   SYS   NODE  NODE  SYS   SYS
NIC4  SYS   SYS   NODE  NODE  NODE  NODE  SYS   SYS   X     NODE  SYS   SYS   NODE  NODE
NIC5  SYS   SYS   NODE  NODE  NODE  NODE  SYS   SYS   NODE  X     SYS   SYS   NODE  NODE
DD0   NODE  PXB   SYS   SYS   SYS   SYS   NODE  NODE  SYS   SYS   X     NODE  SYS   SYS
DD1   PXB   NODE  SYS   SYS   SYS   SYS   NODE  NODE  SYS   SYS   NODE  X     SYS   SYS
DD2   SYS   SYS   NODE  PXB   NODE  NODE  SYS   SYS   NODE  NODE  SYS   SYS   X     NODE
DD3   SYS   SYS   PXB   NODE  NODE  NODE  SYS   SYS   NODE  NODE  SYS   SYS   NODE  X

NIC Legend:

  NIC0: mlx5_8
  NIC1: mlx5_9
  NIC2: roce_vf_r0
  NIC3: roce_vf_r1
  NIC4: roce_vf_r2
  NIC5: roce_vf_r3
  DD0:  roce_vf_r0 data-direct function
  DD1:  roce_vf_r1 data-direct function
  DD2:  roce_vf_r2 data-direct function
  DD3:  roce_vf_r3 data-direct function
```

In this captured example, `roce_vf_r0` names physical row `NIC2` and its DD
row `DD0`. The collected host interface may have the same name or resolve to
that RDMA device through sysfs.

`NIC2` reaches GPU0 and GPU1 at `NODE`; `DD0` reaches GPU1 at `PXB`. Selection
uses DD0 because it is the matching DD row, then chooses GPU1 as the closest
GPU in that row. Assuming the neighbor advertises `leaf-01`, the result is:

```text
roce_vf_r0 -> 0000:3b:00.0 -> DD0 -> PXB -> GPU1; switchName: leaf-01
```

Without a matching DD row, NIC2 would select both GPU0 and GPU1 at `NODE`.
The runtime aliases may differ from this captured matrix.

## Mapping Record

The API is `topograph.run/v1alpha1`, kind `NodeNICTopology`, plural
`nodenictopologies`, with namespaced scope and a status subresource. The object
name is `node-<node-uid>` so a replacement Node with the same name cannot
collide with stale state. Both `spec` and its `nodeRef` are immutable.

```yaml
apiVersion: topograph.run/v1alpha1
kind: NodeNICTopology
metadata:
  name: node-<node-uid>
  namespace: <topograph-namespace>
  labels:
    app.kubernetes.io/instance: <helm-release-name>
    app.kubernetes.io/managed-by: topograph
    topograph.run/node-metadata-plugin: nic-topology
    topograph.run/node-uid: <node-uid>
  annotations:
    topograph.run/node-name: <node-name>
  ownerReferences:
    - apiVersion: v1
      kind: Node
      name: <node-name>
      uid: <node-uid>
spec:
  nodeRef:
    name: <node-name>
    uid: <node-uid>
status:
  sources:
    lldp: "2026-01-02T03:04:05Z"
    pciTopology: "2026-01-02T03:04:06Z"
  nics:
    "0000:3b:00.0":
      interface: roce_vf_r0
      macAddress: "b8:3f:d2:00:00:01"
      switchName: leaf-01
      switchChassisId: {type: mac, value: "1c:34:da:00:00:07"}
      switchPortId: {type: ifname, value: swp12}
      topologyTarget: DD0
      mappingMode: data-direct
      bestPath: PXB
      bestGpus:
        - uuid: GPU-...
          pciAddress: "0000:17:00.0"
    "0000:5e:00.0":
      interface: roce_vf_r1
      mappingMode: none
      bestGpus: []
```

The second NIC illustrates a neighbor-bearing NIC without a matching usable
GPU path; it does not imply that non-GPU Nodes can publish successfully.

Contract rules:

- `nics` is keyed by normalized host PCI address. Stable GPU identity is UUID
  and PCI address; `NIC2`, `DD0`, and `GPU1` are collection-time aliases only.
- `mappingMode` is `data-direct`, `nic`, or `none`. For `none`, omit
  `topologyTarget` and `bestPath` and publish an empty `bestGpus` array.
- `bestGpus` contains all ties, sorted by UUID. MIG instances are not
  published separately; locality is expressed for their parent GPU.
- Switch fields and `macAddress` are optional. Switch names may be shared and
  are not globally unique switch identities. No `railID` field is published.
- `sources.lldp` and `sources.pciTopology` record collection times, not a
  guarantee that the mapping remains current. The CRD requires `lldp` and
  allows `pciTopology`; production GPU collection supplies both.
- The CRD constrains required fields, PCI keys, timestamps, enum values and
  mapping-mode consistency. The broker also validates mapping invariants,
  including sorted GPU identities, before publication.
- Incompatible schema changes require an API version and migration plan.
  Consumers must validate live Node identity and supported schema before use.

## Publication and Cleanup

The broker reads its live Node once when constructing the addon loop. It
creates or updates only the object named for that Node UID, setting the Node
owner reference and release-scoped management labels. Existing objects are
accepted only when namespace, name, management labels, `spec.nodeRef` and Node
owner reference match. Unrelated objects are not adopted.

Publication replaces the complete status through the status subresource with
optimistic concurrency. Conflicts cause fetch, identity revalidation and a
bounded retry. Each Node has its own object, so brokers do not rewrite other
Nodes' status or contend on a cluster-wide aggregate. Consumers observe the
previous complete status or the next complete status.

An unchanged mapping skips the status write while the stored LLDP timestamp
is less than one hour old. Source timestamp changes alone therefore do not
cause a write on every refresh. A changed mapping replaces status immediately.

Three successive successful empty collections trigger deletion using object
UID and resource-version preconditions. Until that threshold, the previous
record remains. Collection and publication errors preserve the last published
status. Missing CRDs are retried through the same failure backoff.

The Node owner reference enables Kubernetes garbage collection. Independently,
the observer runs cleanup immediately and every ten minutes using API lists;
it does not wait for informer cache synchronization. It selects objects by
plugin, Helm release and managed-by labels in its namespace. While enabled, it
removes invalid identities and resources whose Node UID no longer exists or
whose Node name disagrees with the live Node list. While disabled, it deletes
only objects that pass cleanup identity validation, leaving malformed objects
for investigation. It never deletes the shared CRD definition.

## Failure and Refresh Behavior

| Condition | Result |
|---|---|
| LLDP, sysfs, GPU UUID, PCI topology, validation or publication error | Keep previous status; log and retry |
| Eligible NICs but no NVIDIA GPU bound to `nvidia`, or missing GPU UUID | Fail and preserve previous status |
| DD pairing fails or required VPD cannot be read | Fail; never silently substitute the physical NIC row |
| Conflicting LLDP metadata or ambiguous NIC/DD/PCI join | Fail and preserve previous status |
| No eligible NICs on three successful empty collections in succession | Delete this Node's validated resource |
| NIC has no matching usable GPU path | Publish that NIC with `mappingMode: none` |
| Existing object fails broker identity validation | Refuse adoption and leave the object in place |

Collection starts when the addon loop starts, then repeats at the configured
interval (default `10m`). Failures retry after an exponential backoff starting
at ten seconds and capped at five minutes, with each wait also capped by the
refresh interval. Addon refresh failures do not change `/healthz` responses or
fail broker probes. Initialization failures before the loop starts can still
stop broker startup.

The plugin does not inspect GPU labels or capacity to classify Nodes. Schedule
brokers on the intended GPU Nodes: once eligible NICs exist, a usable GPU
inventory and topology are required. A missing match for an individual NIC is
different from failing to discover any GPUs.

This metadata describes physical PCIe locality, not operational GPUDirect RDMA
readiness or network health. LLDP neighbor presence is a publication filter,
not proof of connectivity or whether an excluded NIC is in use.

## Helm Deployment

The implemented values are:

```yaml
nodeDataBroker:
  enabled: true

addons:
  nicTopology:
    enabled: true
    refreshInterval: 10m
    switchSource:
      name: host-lldp
      hostLLDP:
        socket: /var/run/lldpd.socket
```

The chart validates broker enablement, duration syntax, the supported
`host-lldp` source, and an absolute nonempty socket path. There is no GPU
Operator namespace or DaemonSet setting. Addon settings do not change provider
configuration or the separate `config.nodeMetadata` node-identity settings.

The chart installs the CRD from `crds/`; Helm does not upgrade or delete that
definition. Configuration checksums restart affected broker and observer pods.
The broker receives full addon configuration, Node name, release name and
namespace; the observer receives enabled state and release identity for cleanup,
including when the addon is disabled.

The broker DaemonSet mounts the full host `/sys` read-only at `/host/sys` so
relative symlinks into `/sys/devices` resolve, and the parent directory of the
LLDP socket read-only at `/host/lldpd`. The chart rewrites the socket path for
that mount. The host directory must exist; socket absence inside it is logged
and retried. Mounting the directory allows reconnection after socket replacement.
Use a dedicated LLDP socket directory and grant its group to the non-root
broker if needed, as described in the [deployment
reference](../reference/nic-topology.md#what-the-chart-deploys).

The `vpd-reader` init container shares a `nic-topology-vpd` emptyDir with the
broker. HostPath volumes and the root init container require a namespace that
admits the pod under Pod Security `privileged`. The broker itself stays non-root;
no host procfs mount, host `nvidia-smi` binary or Pod exec access is required.

### Permissions

| Component | Scope | Access |
|---|---|---|
| Broker | Cluster | `get` on Nodes, through its existing ClusterRole |
| Broker | Topograph namespace | `get`, `create`, `delete` on `nodenictopologies`; `get`, `update`, `patch` on `nodenictopologies/status` |
| Observer addon cleanup | Topograph namespace | `list`, `delete` on `nodenictopologies`, retained when disabled |
| Observer addon cleanup | Cluster | Additional `list` on Nodes while enabled |
| Consumer | Topograph namespace | `get`, `list`, `watch` on `nodenictopologies`, granted by the consumer installation |

These addon grants add no Pod or `pods/exec` permissions. The observer's normal
Node-watch permissions are separate from addon cleanup. RBAC does not restrict
broker writes to a dynamic UID-derived resource name; that restriction is
enforced by publisher code.

## Consumer Integration

A consuming SR-IOV DRA driver should derive `node-<its-node-uid>`, get the
resource, and watch it using a `metadata.name` field selector. It should
validate the API version, live Node UID, immutable Node reference and Node
owner reference before accepting status. Unsupported or malformed updates
should retain the last accepted attributes and be reported by the consumer.

Attribute names and encoding, deployment permissions, and withdrawal behavior
on resource deletion belong to that integration and are not implemented by
Topograph. A per-Node consumer should avoid watching the whole cluster's
mapping resources.

## Validation and Remaining Work

Existing Go tests cover LLDP JSON0 parsing and optional metadata, PCI and MAC
normalization, duplicate PCI rejection, GPU selection and ties, authoritative
DD selection even with a worse rank, RDMA name/PCI/PF-VF matching and ambiguity,
sysfs topology comparison with captured `nvidia-smi` fixtures, VPD cache behavior,
status validation, publication, ownership rejection, empty-refresh deletion,
and stale/disabled cleanup. Publication and cleanup tests use fake Kubernetes
clients; they do not establish real-apiserver concurrency or garbage-collection
behavior.

Chart tests in `charts/topograph/tests/addons-nic-topology_test.yaml` cover
configuration, validation, host mounts, the VPD init container, conditional RBAC,
absence of Pod exec grants, and disablement configuration. These are rendering
tests rather than a live-cluster lifecycle test.

Hardware validation should compare mappings by stable identities against
`nvidia-smi topo -all -m` and, for DD, rdma-core's `rdma_topo topology`. Cover
systems with and without DD, equal-distance ties, SR-IOV, multiple GPUs/NICs,
MIG, missing GPU discovery, and non-PCI or bonded interfaces.

Live-cluster validation should cover status conflicts, CRD CEL validation,
Node deletion and reuse, garbage collection, observer restart, and deletion
races. Large-cluster testing should measure object count, list memory, watch
catch-up, refresh throughput, etcd consumption, and garbage-collection lag.
These remain validation work, not guarantees established by unit tests.

Remaining integration questions are the consumer's NIC attribute schema,
attribute withdrawal on mapping deletion, and whether allocatable DPUs need a
separate identity translation.
