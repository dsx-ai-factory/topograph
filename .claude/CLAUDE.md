# CLAUDE.md

This file provides guidance to Claude Code when working with code in this repository.

<!-- This is the canonical source. AGENTS.md is a synced public copy. The first 5 lines differ, and the relative links here carry a ../ prefix because this file sits one directory below the repository root, where AGENTS.md carries them unprefixed. Do not "restore" that difference. -->

## Start here

This file is the short core. It carries the invariants an agent must not break, the
boundaries of what an agent may change on its own, and the conventions that are
specific to this codebase. Everything else lives in the document that already owns
it and is not repeated here:

| You need | Read |
|---|---|
| Prerequisites, build, local test loop, running a binary, container images, packaging, CI parity | [DEVELOPMENT.md](../DEVELOPMENT.md) |
| Issue-first workflow, DCO sign-off, commit and branch conventions, review process, AI-assisted contribution policy | [CONTRIBUTING.md](../CONTRIBUTING.md) |
| What each runtime component does and how a request flows between them | [docs/architecture.md](../docs/architecture.md) |
| Every label and annotation key the Kubernetes engine writes | [docs/reference/node-labels.md](../docs/reference/node-labels.md) |
| Supported providers and engines | `docs/overview.md` |
| API endpoints, request parameters, response fields, config schema | `docs/api.md` |
| How to report a suspected vulnerability | `SECURITY.md` |
| Release history and operator-facing migration notes | `CHANGELOG.md` |

When you change behaviour that one of those documents describes, update that
document. Do not answer the same question here as well; two copies of a rule drift
apart, and the next agent reads the stale one.

## 1. Project Overview and Architecture

Topograph discovers the physical network topology of a cluster (NVLink domains,
InfiniBand/Ethernet switch fabric, cloud rack topology) and exposes it to workload
schedulers: Slurm, Kubernetes, and Slurm-on-Kubernetes (Slinky). It has five runtime
components, the API Server, the Node Observer, the Node Data Broker, the Provider,
and the Engine. [docs/architecture.md](../docs/architecture.md) describes what each one
does and how a request flows between them.

### Key invariant

Providers differ by environment. The canonical `topology.Graph` is stable. Engines
only translate; they do not discover.

Within a provider, network-fabric and accelerator-domain discovery may be composed
independently through `pkg/accelerator`; the provider remains responsible for
combining both dimensions into the canonical graph.

The Node Observer sends empty topology requests so provider, credentials, and engine
are selected together from the API server config. Its local provider settings only
inform resource watches; they are not sent as request overrides.

This separation is load-bearing. If you find yourself reading the fabric in an
engine, or emitting scheduler-specific output from a provider, stop and reconsider.

### Repository map

```
cmd/                  # Entry points: topograph, node-observer, node-data-broker, kwok-nodes
pkg/
  accelerator/        # Pluggable accelerator-domain discovery composed by providers
  providers/          # One directory per provider: akamai, aws, crusoe, dra, dsx, firebird, gcp, http, infiniband, lambdai, minerva, nautobot, nebius, netq, nodelabels, nscale, oci, test, vultr
  engines/            # One directory per engine: graph, k8s, nfd, slinky, slurm
  topology/           # Canonical Graph, Vertex tree, and topology constants (DO NOT CHANGE CASUALLY)
  registry/           # Central NamedLoader wiring for providers + engines
  translate/          # topology.conf and block/tree generation shared by engines
  server/             # HTTP server and request aggregator
  node_observer/      # Kubernetes Node watcher
  addons/             # Optional node-metadata addons, independent of topology.Graph
    nictopology/     # GPU/NIC locality and optional LLDP switch names; broker collector/publisher, observer cleanup
  ib/                 # InfiniBand fabric discovery helpers
  pcitopo/            # Host PCI hierarchy from sysfs: nvidia-smi-style path categories (PIX..SYS), ConnectX Data Direct pairing
  config/             # Config file parser
  metrics/            # Prometheus metrics
  models/             # Go types and loader for YAML simulation models (the YAML files live in tests/models/)
  test/               # Cross-package test helpers
internal/             # Shared utilities not part of the public API
  cluset, component, config, exec, files, healthz, httpauth, httperr, httpreq, jsonptr, k8s, kwok, version
charts/topograph/     # Helm chart for all Kubernetes components; tests/ holds the helm-unittest suites + snapshots
CHANGELOG.md          # Release history (Keep a Changelog format); update [Unreleased] for user-facing PRs
docs/                 # Public-facing docs: overview.md, architecture.md, api.md + providers/, engines/, reference/ subdirectories
demos/                # Interactive Kubernetes/KWOK deployment demos
tests/models/         # YAML simulation fixtures
config/               # Sample topograph-config.yaml
scripts/              # Build scripts (deb, rpm, SSL, clean)
.claude/skills/       # Agent skills; topograph-managing-openvex triages image scan findings into .openvex.json
localdev/             # Developer-local workspace, not tracked; personal scratch files
```

## 2. What an Agent Is Permitted to Do

### In scope without asking

An agent is permitted to make these changes on its own initiative, as long as the
change ships with tests when it changes behavior, keeps `make qualify` green, and
carries the doc updates named in the Documentation Impact Evaluation table below.

| Task in scope | Files an agent may modify |
|---|---|
| Add a provider, or fix or extend an existing one | `pkg/providers/<name>/`, the one-line registry entry in `pkg/registry/registry.go`, and the docs the provider checklist requires: `docs/providers/<name>.md`, the supported providers table in `docs/overview.md`, and a `docs/index.yml` entry when the page is new |
| Fix a bug or add tests inside an existing engine, without changing its output format | `pkg/engines/<engine>/`, `pkg/translate/` |
| Server plumbing, config parsing, metrics, shared helpers | `pkg/server/`, `pkg/config/`, `pkg/metrics/`, `pkg/ib/`, `pkg/pcitopo/`, `pkg/node_observer/`, `pkg/addons/`, `internal/` |
| Command-line entry points and flags | `cmd/` |
| Helm chart templates, values, and the helm-unittest suites and snapshots | `charts/topograph/` |
| Documentation, release notes, simulation fixtures, demos, build scripts | `docs/`, `CHANGELOG.md`, `tests/models/`, `demos/`, `scripts/` |
| Tests for any of the above | any `*_test.go`, `charts/topograph/tests/` |

Stay inside the directories the task names. A change that starts in one provider and
ends up editing `pkg/topology/` is a signal that the task was scoped wrongly, not a
licence to widen it. Preparing a commit is in scope; `git push`, opening or
commenting on a pull request or issue, and publishing an image or chart are the human
contributor's call, not the agent's.

### Do not change without discussion

These structures propagate across every provider and engine. Changing them in a
single PR usually means the PR is too broad. Open an issue and get maintainer
agreement before writing code that touches one of them.

| Surface | Why it's load-bearing |
|---|---|
| `pkg/topology/`: `Graph`, the `Vertex` tree, and topology constants | Every provider returns it; every engine consumes it. A shape change ripples to all of them. |
| Helm `provider.name` / `engine.name` | External contract for operators deploying Topograph. |
| The variable fabric labels `fabric.topograph.run/tier-N` and accelerator labels `accelerator.topograph.run/domain` and `accelerator.topograph.run/sub-domain` | Consumed by downstream projects (KAI Scheduler, NVSentinel, Kueue); fabric tier 0 is closest to the node. |
| Adding a new engine | Implies a new output format that every provider's output must be translatable into. |
| The vulnerability reporting route in `SECURITY.md` | Reports go to NVIDIA PSIRT, not to a GitHub issue. |
| `LICENSE`, `CODEOWNERS`, `MAINTAINERS.md`, `GOVERNANCE.md` | Project governance, owned by the maintainers. |

### Never commit credentials, secrets, API keys, or tokens

Credentials, secrets, API keys, access tokens, passwords, private keys, certificates,
and the values of environment variables must never be committed to this repository.
That holds for Go source, test fixtures, Helm values files, container images, the
config samples under `config/`, commit messages, and PR descriptions alike. Refer to
a secret by its name; never by its value.

- Provider credentials are supplied at runtime through environment variables or a
  Kubernetes Secret. `docs/providers/<name>.md` documents which environment variables
  each provider reads. Document the variable name, never a working value.
- A test that needs a credential uses an obviously fake placeholder that cannot
  authenticate against anything real.
- `localdev/` is untracked on purpose. Keep scratch files that hold real endpoints or
  tokens there, and read `git status` before staging.
- If you find a credential that is already committed, do not describe it in a public
  issue or PR. Report it privately through the route in `SECURITY.md`. It has to be
  rotated, not only deleted, because git history keeps the old value.

## 3. Coding Style and Conventions

Build, lint, and test commands live in [DEVELOPMENT.md](../DEVELOPMENT.md). This section
covers only what the tooling cannot tell you.

### Formatting and linting

- `go fmt ./...` is authoritative; do not hand-format
- `golangci-lint` runs in CI with `--new-from-rev` so only new issues block; fix warnings in code you touch
- License header on every new file: run `make license-headers`, which adds the standard NVIDIA SPDX and Apache 2.0 header (`scripts/license-header.tmpl`) in each file type's comment syntax, for example in Go:
  ```go
  // SPDX-FileCopyrightText: Copyright (c) <year> NVIDIA CORPORATION & AFFILIATES. All rights reserved.
  // SPDX-License-Identifier: Apache-2.0
  //
  // Licensed under the Apache License, Version 2.0 (the "License");
  // ... (the rest of the Apache 2.0 notice)
  ```
  `make license-header-check` runs in CI (`license-scan.yml`) and fails on a file with no header. It also fails on the two older NVIDIA forms, the short `Copyright <year> NVIDIA CORPORATION` block and the long Apache 2.0 boilerplate with `Copyright (c) <year>, NVIDIA CORPORATION.`; replace such a header with the standard one and keep its year. A header naming another copyright holder stays as its author wrote it. The year is the year the file was created, never a later one: new files take the current year, and a header added to an older file takes the year of its first commit (`git log --diff-filter=A --format=%ad -- <file>`). Helm templates are skipped by `make license-headers`, because a `#` comment renders into the manifest; add the header by hand as a `{{- /* ... */ -}}` comment, as the existing templates do.

### Provider interface

The contract lives in `pkg/providers/providers.go`:

```go
type Provider interface {
    GenerateTopologyConfig(
        ctx context.Context,
        pageSize *int,
        instances []topology.ComputeInstances,
    ) (*topology.Graph, *httperr.Error)
}
```

A provider returns a `*topology.Graph` of the discovered topology. Providers using
`ClusterTopology` populate `InstanceTopology.FabricTiers` closest-first,
`InstanceTopology.XclrDomainID` for the optional accelerator domain, and
`InstanceTopology.XclrSubDomainID` for an optional sub-domain nested within it, then
call `ToGraph`; the fabric path has no fixed depth. `Graph.Tiers` is the fabric
hierarchy, and `Graph.Domains` is the `topology/block` source. Leaf vertices are
compute nodes; interior tier vertices are switches.

### Preferred and deprecated patterns

#### Error type at the provider boundary

Preferred. Return `*httperr.Error` so the API server can propagate a meaningful HTTP
status code to the caller:

```go
func (p *Provider) GenerateTopologyConfig(ctx context.Context, pageSize *int,
	instances []topology.ComputeInstances) (*topology.Graph, *httperr.Error) {

	cluster, err := p.discover(ctx, pageSize, instances)
	if err != nil {
		// The upstream API answered and rejected us: 502, not a bare 500.
		return nil, httperr.NewError(http.StatusBadGateway, err.Error())
	}

	return cluster.ToGraph(NAME, instances, p.trimTiers, false), nil
}
```

Deprecated. A plain `error` is not acceptable at this boundary. The API server has no
status code to work with, so every provider failure collapses into one generic
response and callers cannot tell a bad request from an upstream outage:

```go
// Do not do this.
func (p *Provider) GenerateTopologyConfig(ctx context.Context, pageSize *int,
	instances []topology.ComputeInstances) (*topology.Graph, error) {

	cluster, err := p.discover(ctx, pageSize, instances)
	if err != nil {
		return nil, fmt.Errorf("discovery failed: %w", err)
	}

	return cluster.ToGraph(NAME, instances, p.trimTiers, false), nil
}
```

#### Building the fabric path

Preferred. Hand the switch IDs to the tier helper that matches your source ordering
and let `ToGraph` build the vertex tree. The helper names the ordering, so a provider
whose API returns root-first IDs uses `topology.RootFirstFabricTiers` instead of
reversing a slice by hand:

```go
cluster.Append(&topology.InstanceTopology{
	InstanceID:   node.ID,
	FabricTiers:  topology.ClosestFirstFabricTiers(node.LeafID, node.SpineID, node.CoreID),
	XclrDomainID: node.NVLinkDomainID,
})
```

Deprecated. Assembling `topology.Vertex` values inside a provider, or hardcoding a
tier count, couples the provider to a shape that only `pkg/topology` owns:

```go
// Do not do this: the fabric path has no fixed depth, and building the vertex
// tree is pkg/topology's job, not the provider's.
leaf := &topology.Vertex{ID: node.LeafID}
spine := &topology.Vertex{ID: node.SpineID, Vertices: map[string]*topology.Vertex{node.LeafID: leaf}}
```

### Adding a new provider

1. Create `pkg/providers/<name>/` with at minimum `provider.go` and `provider_test.go`
2. Expose a `NamedLoader` function with signature `func NamedLoader() (string, providers.Loader)`; this is how the registry wires the provider
3. Register in `pkg/registry/registry.go` by adding `<name>.NamedLoader` to the `providers.NewRegistry(...)` call list
4. Add `docs/providers/<name>.md` following the shape of `aws.md` / `netq.md` (prerequisites, credentials, parameters, how it works, verification)
5. Update `docs/overview.md`: add the provider to the "Supported Providers" table
6. If the provider has a simulated variant for testing, export a second `NamedLoaderSim` and register it alongside; see the [simulation variants](../docs/overview.md#supported-providers)

### Adding a new engine

Engines are much rarer (five exist: `graph`, `k8s`, `nfd`, `slinky`, `slurm`). Follow
the same registry pattern but register in `engines.NewRegistry(...)`. Coordinate with
maintainers before starting; adding an engine implies a new output format that every
provider's output must be translatable into.

### Pin CI and build dependencies

OpenSSF Scorecard (`Pinned-Dependencies`) opens a code scanning alert for any
dependency a workflow or build step fetches without a hash. Do not add an unpinned
one:

- **GitHub Actions**: `uses:` a full commit SHA, with the version in a trailing
  comment.
- **Container base images**: a digest, not just a tag.
- **npm tools in workflows**: never `npm install -g <pkg>@<version>` or `npx <pkg>`.
  Declare the tool in a `package.json` with an exact version, commit its
  `package-lock.json`, and install it with `npm ci --ignore-scripts --prefix <dir>`.
  The Fern CLI is the model: `tools/fern-cli/` holds the pin, the three
  `fern-docs-*` and `publish-fern-docs` workflows install it with `npm ci`, and each
  install step fails if `tools/fern-cli/package.json` and `fern/fern.config.json`
  name different versions. To upgrade Fern, change the version in
  `fern/fern.config.json`, then run
  `npm install fern-api@<new> --save-exact --ignore-scripts` in `tools/fern-cli/`
  and commit both together. Such a PR gets no docs preview: the preview job holds
  `DOCS_FERN_TOKEN` and installs the CLI only from `main`'s lockfile. Do not
  change it to install from the PR or its artifact.
- **pip and Go tools**: pin to an exact version; use hashes (`pip install
  --require-hashes`) where the tool supports them.

### Checkov skips for the chart

The Chart Scan workflow renders the chart and scans the output with Checkov.
Checkov can scope a skip to one resource only through a `checkov.io/skip`
annotation on the rendered manifest, so the repository keeps those skips out of
the chart and injects them in CI.

- A skip that applies to one resource (or a few) goes in `.checkov-skips.yaml`,
  never in a chart template and never as a `checkov.io/skip` annotation in
  `charts/topograph/templates/`. Shipped manifests carry no scanner metadata.
- Write the entry with `kind`, an optional `variant`, an optional `match`
  (yq expression naming the resource), a `when` (yq expression for the
  condition that justifies the skip, for example "the pod sets no `runAsUser`"),
  and `checks` mapping each check ID to a written reason. Give every skip a
  `when` unless it holds in every render. A skip without its condition stays in
  force after the reason stops being true.
- Write `match` as a positive test, never as a negation such as `... | not`:
  "everything except X" is hard to read and quietly covers resources added
  later. Write `when` as a positive test too, for example
  `.spec.template.spec.securityContext.runAsUser == null` for "no UID is set".
  Use a negation only when no positive form reads as clearly.
- Select resources by stable labels or annotations as much as possible, not by
  `.metadata.name`. Names carry the release name and truncation, so a name
  pattern breaks when the release is renamed. The chart's
  `app.kubernetes.io/name` label is fixed by the template: `topograph` (API
  server), `node-observer`, `node-data-broker`. Helm test pods carry the
  `helm.sh/hook: test` annotation. Check the label in a rendered manifest before
  relying on it. Give two workloads of the same kind their own entries, each
  matching itself, and leave `match` off only when every resource of that kind
  should get the skip.
- Restrict a skip that exists for specific examples with `variant`, given as
  explicit render directory names, not a glob: a single name for one example, a
  list for several. A new variant that triggers the same finding is then
  reported until someone reviews it and adds it. Leave `variant` off only when
  the skip holds in every render.
- When a skip's justification depends on a setting that a pod and its
  containers can both set, such as `runAsUser`, have `when` check both levels,
  so a container that sets the value itself is still reported.
- Do not use `skip-path` in `.checkov.yaml` for a single check: it disables
  every check on the file. Use `skip-check` there only for a check that does not
  apply to the chart as a whole, with a justification comment.
- Do not skip a finding that points at a real hardening gap. Fix it in the
  chart: the chart scan fails the job on any finding that is not skipped.
- Check a new entry locally by following the reproduction steps in
  `.checkov.yaml`: render the variants, run `scripts/checkov-inject-skips.sh`,
  then run Checkov. An entry that selects no resource fails the run, so keep
  names current when renaming a template.
- Update the rule list in `.checkov-skips.yaml` and the notes in `.checkov.yaml`
  when the mechanism changes.

### Anti-patterns

| Don't | Because |
|---|---|
| Read the fabric inside an engine | Engines only translate; discovery belongs in providers |
| Emit scheduler-specific output from a provider | Same invariant in reverse |
| Change `pkg/topology/Vertex` fields without discussion | Every provider and engine depends on the shape |
| Add a new provider in `pkg/providers/<name>/` without also updating `pkg/registry/registry.go` | Orphaned code; provider will not be loadable |
| Modify an AGENTS.md-described surface (new Makefile target, top-level directory, chart template, invariant) without updating `AGENTS.md` + `.claude/CLAUDE.md` in the same PR | Drift between the code and its agent-facing description; the next contributor or agent reads stale guidance |
| Add a `checkov.io/skip` annotation to a chart template, or use `skip-path` to silence one check | Annotations ship to every user's cluster, and `skip-path` disables every check on the file. Per-resource skips belong in `.checkov-skips.yaml` with a `when` condition (see "Checkov skips for the chart"). |
| Skip DCO sign-off to "fix later" | The DCO bot will block the PR; rebase with `--signoff` is always available |
| Use plain `error` at the provider interface boundary | Must be `*httperr.Error` so the API server returns the correct HTTP status |
| Commit a credential, API key, token, or environment variable value | Anything reaching git history has to be rotated, not just deleted |
| Enable both `ingress.enabled` and `gatewayAPI.enabled` in the same Helm release | Mutually exclusive; deploying both routing resources against the same Service is almost always a misconfiguration. Enforced by `charts/topograph/templates/_validation.tpl`. |
| Add implementation-specific annotations, CRDs, or extensions to `charts/topograph/templates/httproute.yaml` | The default `HTTPRoute` must use only standard `gateway.networking.k8s.io/v1` fields so it renders and functions against any conformant Gateway API implementation. Implementation-specific examples (kgateway `TrafficPolicy`, etc.) belong in `values.k8s.gateway-api-example.yaml` as separate attached resources, not in the chart's default template. |

### Label and annotation reference

Do not invent label or annotation keys in provider code; values flow through the
canonical graph and the engine decides the key. The default keys, the optional
`fabricLabels` and `acceleratorLabel` overrides, and the value semantics are all in
[docs/reference/node-labels.md](../docs/reference/node-labels.md).

Before changing Kubernetes node identity resolution, read the configurable instance
ID and region source contract in [docs/api.md](../docs/api.md#node-instance-id-and-region-sources).

## 4. Pull Request Guidelines

Branch naming, the Conventional Commits format, DCO sign-off and how to repair a
missing one, the review process, and the AI-assisted contribution policy are all in
[CONTRIBUTING.md](../CONTRIBUTING.md). What follows is the part specific to keeping this
repository's own documents and gates in step.

### Coverage policy

From `codecov.yml`:

- **Project coverage**: 60% target, 5% threshold for drops
- **Patch coverage**: 50% target, 5% threshold

Coverage checks run on pull requests. A drop below target with no matching uplift in
the touched files will fail the Codecov check.

### GPG signing is optional but recommended

DCO sign-off (`git commit -s`) is required and is covered in `CONTRIBUTING.md`. GPG
signing is separate and optional; configure it once with
`git config --global user.signingkey <key-id>` and
`git config --global commit.gpgsign true`, then use `git commit -s -S`. Signed commits
get a **Verified** badge once the public key is uploaded to your GitHub account.

### Potential security issues

[SECURITY.md](../SECURITY.md) is the authority on reporting and disclosure, and NVIDIA's CVE
Disclosure Policy (effective 2024-12-31, owned by NVIDIA PSIRT / Product Security)
governs how fixes are described. Vulnerability reports stay under embargo until NVIDIA
publicly releases the fix. An agent follows these rules:

**Two kinds of CVE, two rules.** First decide which kind a finding is:

- *NVIDIA CVE*: a vulnerability in Topograph or another NVIDIA product. NVIDIA CVEs are
  disclosed only through NVIDIA Security Bulletins, whatever the severity or origin.
- *Third-party CVE*: a vulnerability in something Topograph consumes but NVIDIA does not
  own: a base image or OS package (Ubuntu, glibc, tar), a Go module, an npm or pip
  package, a Helm dependency. Third-party CVEs are already public upstream, and NVIDIA
  policy lets third-party vulnerability information be shared.

**Commits and PRs (prerequisite).**

- NVIDIA CVEs: never put an NVIDIA CVE identifier, vulnerability detail, exploit or
  reproduction detail, or scanner finding in a commit message, PR title, PR description,
  branch name, issue, discussion, or comment. A PR that fixes an NVIDIA vulnerability
  may carry only this sentence about it: "This PR addresses known security issues. For
  the latest NVIDIA Vulnerability Disclosure Information visit
  https://www.nvidia.com/en-us/security/, for acknowledgement please reach out to the
  NVIDIA PSIRT team at PSIRT@nvidia.com". Do not add details to it.
- Third-party CVEs: a commit message or PR may name the affected component, the version
  it moved to, and the public CVE identifier (for example "bump the base image digest to
  pick up the glibc fix for CVE-YYYY-NNNN"). Keep it factual: no exploit or reproduction
  detail, no speculation about how Topograph is affected, and no links to or numbers
  from private code-scanning results.
- If you cannot tell whether a CVE is third-party or NVIDIA's, treat it as an NVIDIA CVE
  and ask the maintainer.
- Check the commit message and PR text against these rules before pushing or running
  `gh pr create`.

**Release notes and `CHANGELOG.md`.**

- NVIDIA CVEs never appear in release notes or the changelog. For a fix to a Topograph
  vulnerability, write only: "This update addresses known security issues. For the
  latest NVIDIA Vulnerability Disclosure Information visit
  https://www.nvidia.com/en-us/security/". Add it under `### Security` only once PSIRT
  or the maintainer says the fix is public; until then leave the entry out.
- Third-party CVEs may be listed under `### Security`: the affected component, the
  version it moved to, and the public CVE identifier, with no exploit detail.

**Reporting and handling.**

- Do not report through GitHub. If you discover what appears to be a security
  vulnerability in Topograph (unauthenticated code path, exposed credential, injection,
  privilege escalation, or similar), do not file a public issue, PR, or discussion. Stop
  and surface it privately to the maintainer, who reports it to NVIDIA PSIRT through the
  web form or `psirt@nvidia.com` named in `SECURITY.md`.
- Do not share details with third parties while a report is under embargo, and do not
  assign or request a CVE; PSIRT assigns CVE identifiers for NVIDIA products.
- Fix a third-party CVE with a plain dependency or base image update, pinned by digest
  or exact version (see "Pin CI and build dependencies").
- Security fixes land in the latest minor release line and are not backported. Do not
  open backport PRs for them.

### Documentation structure

`docs/` is the **source of truth** for all public-facing documentation, published to
`https://docs.nvidia.com/topograph` via Fern. `fern/` holds only site config and theme
assets, never doc content.

**`docs/design/`** is a drafting space for design work in progress. Files there are
excluded from the Fern sidebar and are not published to the docs site. Finalized
design decisions should move to the appropriate `docs/` subtree or be captured in code
comments and CHANGELOG entries.

**Every `.md` file added to `docs/` (outside `docs/design/`) must also be added to
`docs/index.yml`**, which drives the Fern sidebar. CI enforces this:
`fern-docs-ci.yml` fails if any `docs/**/*.md` outside `docs/design/` is absent from
`docs/index.yml`.

### Documentation Impact Evaluation

Every PR should be evaluated for documentation impact before pre-push qualification.
The following changes imply specific doc updates in the same PR:

| Change | Docs update required |
|---|---|
| New / changed / removed provider | `docs/providers/<name>.md` + `docs/overview.md` supported providers table |
| New / changed / removed engine | `docs/engines/<engine>.md` |
| New / changed chart template (Ingress, HTTPRoute, NetworkPolicy, ServiceMonitor, etc.) | `docs/engines/k8s.md` "Exposing the Topograph API" section |
| New / changed chart values schema | `charts/topograph/values.yaml` comments, `NOTES.txt` output, and any docs that reference the values |
| New / changed label or annotation key | `docs/reference/node-labels.md` |
| New / changed API endpoint, request parameter, or response field | `docs/api.md` |
| New / changed config schema (`topograph-config.yaml` fields, defaults, validation) | `docs/api.md` |
| User-facing feature, fix, breaking change, or Helm migration worth calling out in release notes | `CHANGELOG.md` under `[Unreleased]` (Added / Changed / Fixed / Removed); move entries into a version section at release time |
| New invariant or "do not change without discussion" surface | `AGENTS.md` + `.claude/CLAUDE.md` in the same PR |
| New Makefile target, top-level directory, or repository-layout change described by the repository map | `AGENTS.md` + `.claude/CLAUDE.md` in the same PR |
| New or changed Checkov skip | `.checkov-skips.yaml` entry with a `when` condition and a reason |
| New build, test, or local-run instruction | `DEVELOPMENT.md` |
| New `.md` file added to `docs/` (outside `docs/design/`) | Add an entry to `docs/index.yml`; CI will fail if omitted |

If a change falls outside these categories, it still warrants a moment's review for
collateral doc drift.

### Pre-push checklist

When filing a PR (`gh pr create` or the GitHub UI), `.github/PULL_REQUEST_TEMPLATE.md`
auto-populates the body with eight sections: Summary, Linked issue, Type of change,
Area, Testing, Documentation impact, Risk, and Checklist. The guidance in each section
is an HTML comment, which does not render: left as they are, Summary, Testing,
Documentation impact and Risk read as empty, and the other sections show only
`Fixes`, `Related:` and unticked boxes. Write each section below its comment.
Under Linked issue, use `Fixes #123` or `Closes #123` to close the issue, use
`Related: #123` for partial work, or tick the trivial-fix box if no issue is needed.
Keep the template structure and tick the boxes that apply.

- [ ] `make qualify` passes (runs fmt, vet, lint, test)
- [ ] `make chart-test` passes when `charts/topograph/` changed
- [ ] New or changed public behavior is covered by a test
- [ ] Documentation impact evaluated per the table above, and applicable doc updates are included in this PR
- [ ] User-facing changes recorded in `CHANGELOG.md` `[Unreleased]` when applicable
- [ ] `pkg/topology/` changes were discussed in an issue first
- [ ] No credential, API key, token, or environment variable value appears anywhere in the diff
- [ ] Every new file has a license header (`make license-header-check`)
- [ ] Every commit has a DCO sign-off
- [ ] No NVIDIA CVE identifiers or vulnerability details appear in any commit message, PR title, or PR text (only the approved PSIRT sentence); third-party CVEs are named factually, with no exploit detail
