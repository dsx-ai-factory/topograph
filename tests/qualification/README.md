# Topograph real-provider qualification test

Installs a pinned Topograph chart and image (the image is named in `image.env`)
on a real cluster, checks that it labels every GPU node with its network
topology, and removes everything it created. Any CI system can run `run-qualification-test.sh`: it needs a
kubeconfig, writes JUnit XML to `$ARTIFACTS`, and exits non-zero when a check
fails. Providers with a values file: AWS, and KWOK nodes on kind for local
runs; others report every check as skipped.

## Checks

| JUnit test case | Passes when |
| --- | --- |
| `test_install_healthy` | `helm upgrade --install --wait` and `helm test` succeed; the running pods match the image digest, when one is set (by default the one in `image.env`) |
| `test_labels_present` | `scripts/check-topograph-labels.sh` finds a `fabric.topograph.run/tier-0` label on every GPU node within `TOPOGRAPH_LABEL_TIMEOUT` |

The checks are the same for every provider. On a real provider, a tier label
on every GPU node shows the whole chain worked: node-data-broker read the
instance and region, the API server called the provider's topology API with its
credentials, and the k8s engine labeled the node. When `test_labels_present`
fails, the diagnostics show which step broke.

The KWOK values (`run-local-kind.sh`) disable node-data-broker: the instance and
region annotations come from the model, and the simulated provider answers
from it. A passing local run checks the API server, the simulator and the
engine, not the broker's reads. They also set `tests.enabled: false`, so the
chart's own `helm test` pods (`/healthz` and `/metrics` probes) do not run
locally; `helm test` passes without running them. The AWS values leave them
enabled.

Enable the test only on streams whose instance types the provider's topology
API covers (for AWS, `DescribeInstanceTopology`); on others `test_labels_present` fails, since no
labels can appear.

## Inputs

| Variable | Required | Meaning |
| --- | --- | --- |
| `KUBECONFIG` | yes | Target cluster |
| `TOPOGRAPH_CHART_VERSION` | no | Chart version in `TOPOGRAPH_CHART_REPO`; empty installs `charts/topograph` from this checkout |
| `TOPOGRAPH_IMAGE_REPO`, `TOPOGRAPH_IMAGE_TAG` | no | Image to run; the chart takes a tag, not a digest. Default: the values in `image.env`. Setting either one means `image.env` is not used at all |
| `TOPOGRAPH_IMAGE_DIGEST` | no | `sha256:…` the running pods must match. Default: the value in `image.env`, only when neither of the two variables above is set |
| `TOPOGRAPH_IMAGE_ENV_FILE` | no | Reads the image from this file instead of `image.env` |
| `TOPOGRAPH_CHART_REPO` | no | Default `https://helm.ngc.nvidia.com/nvidia/topograph`. Must be a public repo: no credentials are passed to Helm |
| `TOPOGRAPH_VALUES_FILE` | no | Replaces `values.qualification-<provider>.yaml`, e.g. to add credentials for the API pod; must not set `image` |
| `KUBE_CONTEXT` | no | Default: the kubeconfig's current context; every `kubectl` and `helm` call uses it |
| `TOPOGRAPH_KEEP_NODE_ANNOTATIONS` | no | `true` keeps `topograph.run/instance` and `/region` during cleanup; set by `run-local-kind.sh` for KWOK nodes |
| `CLOUD_PROVIDER` | no | Overrides detection from `spec.providerID` |
| `TOPOGRAPH_NAMESPACE`, `TOPOGRAPH_RELEASE` | no | Default `topograph-qualification`, `topograph` |
| `TOPOGRAPH_GPU_SELECTOR` | no | Default `nvidia.com/gpu.present=true` |
| `TOPOGRAPH_LABEL_TIMEOUT` | no | Seconds to wait for labels, default 600 |
| `ARTIFACTS` | no | Directory where `junit.sh` writes `junit_topograph-qualification.xml`; usually set by the CI system |
| `TOPOGRAPH_DIAG_DIR` | no | Diagnostics; default `$CI_PROJECT_DIR/artifacts/topograph` when `CI_PROJECT_DIR` is set (GitLab CI), else `./artifacts/topograph` |

## The image under test

`image.env` names the image the test installs: `TOPOGRAPH_IMAGE_REPO`,
`TOPOGRAPH_IMAGE_TAG` and `TOPOGRAPH_IMAGE_DIGEST`. The three describe one
image, so setting `TOPOGRAPH_IMAGE_REPO` or `TOPOGRAPH_IMAGE_TAG` in the
environment makes the test ignore the file, digest included, and
`TOPOGRAPH_IMAGE_DIGEST` is then used only if you set it too. A CI system only needs to run this branch of the
repository: to test another image, commit a new tag and digest to `image.env`
here; the CI configuration does not change. The chart comes from the same
checkout unless `TOPOGRAPH_CHART_VERSION` is set.

To publish an image, run the **Docker GH** workflow (`.github/workflows/docker-gh.yml`)
on a branch. It pushes `ghcr.io/dsx-ai-factory/topograph:<short-sha>` and a branch
tag. Put the short-SHA tag in `image.env`, and its multi-arch index digest, from
`docker buildx imagetools inspect ghcr.io/dsx-ai-factory/topograph:<tag>`. The
tag must exist for the cluster to pull it; the digest is what the test checks on
the running pods, so a tag that was moved to another image fails the run.

## Install and cleanup

Installation goes through `scripts/install-topograph.sh`, the same script the
kind tests and demos use; `run-qualification-test.sh` adds the image to a copy of
the values file and passes the chart repo and version. The image must be
pullable without credentials, as the `ghcr.io` package is; the test creates no
pull secret.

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
`--cleanup-only` refuses to run then, too. It looks for a Helm release and for
running Topograph pods (`scripts/find-topograph-pods.sh`), because an install
that Argo CD applies has no Helm release; the pod lookup needs permission to
list pods in every namespace. A lookup that fails stops the run, and does not
count as "none". The pods are found by their `app.kubernetes.io/name` label
(`topograph`, `node-observer` or `node-data-broker`); an install that sets a
different `nameOverride` needs `TOPOGRAPH_POD_SELECTOR` set to match.
`scripts/reset-cluster.sh` makes the same check before it removes any label.
`run-qualification-test.sh --cleanup-only` runs the cleanup alone, and refuses a
namespace this test did not create.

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
account. It builds `bin/kwok-nodes`, creates (or reuses) the kind cluster
`topograph` with nodes from a model, and runs `run-qualification-test.sh` with
`values.qualification-kwok.yaml`. By default it tests the image named in
`image.env`, the same one a CI system tests, which the cluster pulls from
`ghcr.io`, digest check included. With `--local-image` it builds `topograph:ci`
from this checkout and loads it into kind instead, so `image.env` is not used:

```bash
tests/qualification/run-local-kind.sh                        # image from image.env, model medium.yaml
tests/qualification/run-local-kind.sh --local-image          # build and test the image from this checkout
tests/qualification/run-local-kind.sh --model small-tree.yaml --skip-build
tests/qualification/run-local-kind.sh --replace-existing     # cluster already has a Topograph release
tests/qualification/run-local-kind.sh --keep-cluster         # keep a cluster this run created
```

`--model` must be the name of a file in `tests/models`: the simulator only has the
models embedded in the image, so a path elsewhere is rejected before anything
changes. The image from `image.env` only contains the models that existed when it
was built, so a model added since needs `--local-image`. The script rewrites `modelFileName` in a copy of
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
resets the node labels first. Topograph pods with no Helm release, such as an
install Argo CD applied, stop it regardless: there is nothing to uninstall, so
remove that install yourself or delete the cluster. It also stops if the
qualification namespace exists without the ownership label. On a reused cluster, these checks run before
any node is touched; only then are the KWOK nodes of an earlier model deleted
and re-created from the requested model, so none stay selected without topology.

Needs kind, kubectl, helm, jq, go and make, and docker for kind (and for `--local-image`). JUnit goes to
`localdev/qualification-kind/` (git-ignored). On KWOK nodes the `topograph.run/instance` and
`topograph.run/region` annotations come from the model, so cleanup keeps them
(`TOPOGRAPH_KEEP_NODE_ANNOTATIONS=true`) and removes only the labels.

## Run against another cluster

```bash
export KUBE_CONTEXT=<context> ARTIFACTS=/tmp/topograph-junit
mkdir -p "$ARTIFACTS" && tests/qualification/run-qualification-test.sh   # image from image.env

# or another publicly pullable image:
export TOPOGRAPH_CHART_VERSION=<x.y.z> TOPOGRAPH_IMAGE_REPO=<registry/repo> TOPOGRAPH_IMAGE_TAG=<tag> TOPOGRAPH_IMAGE_DIGEST=<sha256:…>
```

## Files

- `run-qualification-test.sh`: entry point, install, wait, cleanup.
- `image.env`: the image under test (repository, tag, digest).
- Adding a provider: a `values.qualification-<provider>.yaml`, named after the scheme of its nodes' `spec.providerID`.
- `values.qualification-aws.yaml`: real AWS provider values.
- `values.qualification-kwok.yaml`: kind with KWOK nodes and the simulated AWS provider; chosen for nodes whose `spec.providerID` starts with `kwok://`.
- `run-local-kind.sh`: local run on kind (above).
- `../../scripts/create-kind-kwok-cluster.sh`: creates or reuses the kind cluster with KWOK nodes from a model; used by `run-local-kind.sh`, the demos and CI.
- `../../scripts/install-topograph.sh`, `../../scripts/uninstall-topograph.sh`, `../../scripts/reset-cluster.sh`: install, uninstall, and removal of node labels and annotations, shared with the kind tests and demos.
- `../../scripts/find-topograph-pods.sh`: lists running Topograph pods outside a namespace, so an install with no Helm release is seen; used by the test, `run-local-kind.sh` and `reset-cluster.sh`.
- `../../scripts/check-topograph-labels.sh`: checks, and optionally waits, that selected nodes carry a topology label; usable on any cluster.
- `junit.sh`: copied from [NVIDIA/NVSentinel `tests/uat/junit.sh`](https://github.com/NVIDIA/NVSentinel/blob/0c8534401636af811546dbb13943a06faba84d09/tests/uat/junit.sh) (Apache-2.0); only a note naming the source was added.
