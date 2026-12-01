# Topograph real-provider qualification test

Installs a pinned Topograph chart and image on a real cluster, checks that it
labels every GPU node with its network topology, and removes everything it
created. Any CI system can run `run-qualification-test.sh`: it needs a
kubeconfig, writes JUnit XML to `$ARTIFACTS`, and exits non-zero when a check
fails. Providers with a values file: AWS, and KWOK nodes on kind for local
runs; others report every check as skipped.

## Checks

| JUnit test case | Passes when |
| --- | --- |
| `test_install_healthy` | `helm upgrade --install --wait` and `helm test` succeed; pods run `TOPOGRAPH_IMAGE_DIGEST` when set |
| `test_labels_present` | `scripts/check-topograph-labels.sh` finds a `fabric.topograph.run/tier-0` label on every GPU node within `TOPOGRAPH_LABEL_TIMEOUT` |

The checks are the same for every provider. On a real provider, a tier label
on every GPU node shows the whole chain worked: node-data-broker read the
instance and region, the API server called the provider's topology API with its
credentials, and the k8s engine labeled the node. When `test_labels_present`
fails, the diagnostics show which step broke.

The KWOK values (`run-local-kind.sh`) disable node-data-broker: the instance and
region annotations come from the model, and the simulated provider answers
from it. A passing local run checks the API server, the simulator and the
engine, not the broker's reads.

Enable the test only on streams whose instance types the provider's topology
API covers (for AWS, `DescribeInstanceTopology`); on others `test_labels_present` fails, since no
labels can appear.

## Inputs

| Variable | Required | Meaning |
| --- | --- | --- |
| `KUBECONFIG` | yes | Target cluster |
| `TOPOGRAPH_CHART_VERSION` | no | Chart version in `TOPOGRAPH_CHART_REPO`; empty installs `charts/topograph` from this checkout |
| `TOPOGRAPH_IMAGE_REPO`, `TOPOGRAPH_IMAGE_TAG` | yes | Image to run; the chart takes a tag, not a digest |
| `TOPOGRAPH_IMAGE_DIGEST` | no | `sha256:…` the running pods must match |
| `TOPOGRAPH_CHART_REPO` | no | Default `https://helm.ngc.nvidia.com/nvidia/topograph`; set to the NGC staging org's repo for a release candidate |
| `NGC_API_KEY` | no | nvcr.io pull secret, and credentials for `TOPOGRAPH_CHART_REPO` |
| `TOPOGRAPH_VALUES_FILE` | no | Replaces `values.qualification-<provider>.yaml`, e.g. to add credentials for the API pod; must not set `image` or `imagePullSecrets` |
| `KUBE_CONTEXT` | no | Default: the kubeconfig's current context; every `kubectl` and `helm` call uses it |
| `TOPOGRAPH_KEEP_NODE_ANNOTATIONS` | no | `true` keeps `topograph.run/instance` and `/region` during cleanup; set by `run-local-kind.sh` for KWOK nodes |
| `CLOUD_PROVIDER` | no | Overrides detection from `spec.providerID` |
| `TOPOGRAPH_NAMESPACE`, `TOPOGRAPH_RELEASE` | no | Default `topograph-qualification`, `topograph` |
| `TOPOGRAPH_GPU_SELECTOR` | no | Default `nvidia.com/gpu.present=true` |
| `TOPOGRAPH_LABEL_TIMEOUT` | no | Seconds to wait for labels, default 600 |
| `ARTIFACTS` | no | Directory where `junit.sh` writes `junit_topograph-qualification.xml`; usually set by the CI system |
| `TOPOGRAPH_DIAG_DIR` | no | Diagnostics; default `$CI_PROJECT_DIR/artifacts/topograph` when `CI_PROJECT_DIR` is set (GitLab CI), else `./artifacts/topograph` |

## Install and cleanup

Installation goes through `scripts/install-topograph.sh`, the same script the
kind tests and demos use; `run-qualification-test.sh` adds the image and pull secret to
a copy of the values file and passes the chart repo, version and credentials.

Cleanup goes through `scripts/uninstall-topograph.sh` and then
`scripts/reset-cluster.sh`, before installing (to remove anything an earlier run
left) and on exit. The first only uninstalls the release; a release that is
already gone is fine, any other helm error fails. The second sets every
`fabric.topograph.run/*` and `accelerator.topograph.run/*` label and the
`topograph.run/instance` and `topograph.run/region` annotations to null on every
node. It removes both by default; `--keep-annotations` keeps the two annotations
(see `TOPOGRAPH_KEEP_NODE_ANNOTATIONS`). It refuses to run while the release is
still installed, or when `helm status` fails for any reason other than "not
found", because the engine could label the nodes again.

`run-qualification-test.sh` then deletes the namespace, but only if it created it:
the namespace is created with the label `topograph.run/qualification-test=true`,
and a namespace without it is refused (the checks fail) and never deleted. A
namespace lookup that fails for any reason other than "not found" also stops the
run, rather than being read as "absent". If Topograph is already installed in
another namespace, the script skips every check and touches nothing;
`--cleanup-only` refuses to run then, too. `run-qualification-test.sh --cleanup-only`
runs the cleanup alone, and refuses a namespace this test did not create.

A failed cleanup, in the initial reset or on exit, makes the run exit non-zero
and never hides an earlier failure. If `helm uninstall --wait` fails or times
out, the node labels are not removed and the namespace is kept. Rerun
`--cleanup-only` once the release is fully gone. To clean up by hand, first make sure the engine
cannot label nodes again: confirm that no Topograph pods remain in the
namespace and that nothing sends topology requests to it. A request that
arrives while the engine is still up re-applies the labels. Then remove from
every node the `fabric.topograph.run/*` and `accelerator.topograph.run/*`
labels and the `topograph.run/instance` and `topograph.run/region`
annotations, and delete the namespace.

## Run locally on kind

`run-local-kind.sh` runs the same test on a local kind cluster with KWOK nodes
and the simulated AWS provider, so the scripts can be tried without a cloud
account. It builds `bin/kwok-nodes` and the `topograph:ci` image, creates (or
reuses) the kind cluster `topograph` with nodes from a model, loads the image,
and runs `run-qualification-test.sh` with `values.qualification-kwok.yaml`:

```bash
tests/qualification/run-local-kind.sh                        # model medium.yaml
tests/qualification/run-local-kind.sh --model small-tree.yaml --skip-build
tests/qualification/run-local-kind.sh --replace-existing     # cluster already has a Topograph release
tests/qualification/run-local-kind.sh --keep-cluster         # keep a cluster this run created
```

`--model` must be the name of a file in `tests/models`: the simulator only has the
models embedded in the image, so a path elsewhere is rejected before anything
changes. The script rewrites `modelFileName` in a copy of
`values.qualification-kwok.yaml`, so the simulator and the KWOK nodes load the
same model.

A cluster the run creates is deleted when it ends, pass or fail, unless
`--keep-cluster` is given; an existing cluster is reused and left running.
Cluster creation goes through `scripts/create-kind-kwok-cluster.sh`, which stops
with an error when `kind get clusters` fails instead of assuming the cluster is
absent.

`run-qualification-test.sh` never touches a Topograph release it did not install, so
on a reused cluster that has one (for example from the kind CI steps or a
demo, in namespace `topograph`), `run-local-kind.sh` stops with an error unless
`--replace-existing` is given, in which case it uninstalls that release and
resets the node labels first. It also stops if the qualification namespace
exists without the ownership label. On a reused cluster, these checks run before
any node is touched; only then are the KWOK nodes of an earlier model deleted
and re-created from the requested model, so none stay selected without topology.

Needs docker, kind, kubectl, helm, jq, go and make. JUnit goes to
`localdev/qualification-kind/` (git-ignored). On KWOK nodes the `topograph.run/instance` and
`topograph.run/region` annotations come from the model, so cleanup keeps them
(`TOPOGRAPH_KEEP_NODE_ANNOTATIONS=true`) and removes only the labels.

## Run against another cluster

```bash
export KUBE_CONTEXT=<context> ARTIFACTS=/tmp/topograph-junit
export TOPOGRAPH_CHART_VERSION=<x.y.z> TOPOGRAPH_IMAGE_REPO=nvcr.io/nvidia/topograph/topograph TOPOGRAPH_IMAGE_TAG=<tag>
mkdir -p "$ARTIFACTS" && tests/qualification/run-qualification-test.sh
```

## Files

- `run-qualification-test.sh`: entry point, install, wait, cleanup.
- Adding a provider: a `values.qualification-<provider>.yaml`, named after the scheme of its nodes' `spec.providerID`.
- `values.qualification-aws.yaml`: real AWS provider values.
- `values.qualification-kwok.yaml`: kind with KWOK nodes and the simulated AWS provider; chosen for nodes whose `spec.providerID` starts with `kwok://`.
- `run-local-kind.sh`: local run on kind (above).
- `../../scripts/create-kind-kwok-cluster.sh`: creates or reuses the kind cluster with KWOK nodes from a model; used by `run-local-kind.sh`, the demos and CI.
- `../../scripts/install-topograph.sh`, `../../scripts/uninstall-topograph.sh`, `../../scripts/reset-cluster.sh`: install, uninstall, and removal of node labels and annotations, shared with the kind tests and demos.
- `../../scripts/check-topograph-labels.sh`: checks, and optionally waits, that selected nodes carry a topology label; usable on any cluster.
- `junit.sh`: copied from [NVIDIA/NVSentinel `tests/uat/junit.sh`](https://github.com/NVIDIA/NVSentinel/blob/0c8534401636af811546dbb13943a06faba84d09/tests/uat/junit.sh) (Apache-2.0); only a note naming the source was added.
