# Topograph Fern Docs

This directory contains the [Fern](https://buildwithfern.com) configuration for Topograph documentation. The deployed site lives at [https://docs.nvidia.com/topograph](https://docs.nvidia.com/topograph).

The `docs/` directory on `main` is the **source of truth**. This `fern/` directory holds site config and theme assets only — never doc content.

## Local preview

From the repository root, install the CLI from the lockfile in `tools/fern-cli/`
(the same install CI uses; it is hash-verified, so there is no `npm install -g`):

```bash
npm ci --ignore-scripts --prefix tools/fern-cli
export PATH="$PWD/tools/fern-cli/node_modules/.bin:$PATH"
fern check
HOST=0.0.0.0 fern docs dev   # bind to host IP for remote access
# navigate to http://<host>:3000/topograph/dev
```

### Upgrading the Fern CLI

The CLI version lives in two places that must match: `fern/fern.config.json` and
`tools/fern-cli/package.json`. Each Fern workflow fails its install step if they differ.
Edit the first, then refresh the lockfile and commit all three files together:

```bash
cd tools/fern-cli && npm install fern-api@<new-version> --save-exact --ignore-scripts
```

An upgrade PR gets no docs preview. The preview job holds `DOCS_FERN_TOKEN`, so it
installs the CLI from the lockfile on `main`, never from the PR, and fails while the
PR's `fern/fern.config.json` names a different version. Check the upgrade locally
with `fern check` and `fern docs dev`, and keep docs content changes out of the
upgrade PR. `fern-docs-ci.yml` still runs the new version from the PR.

All authoring happens in `docs/`; update `docs/index.yml` to add or move pages in the sidebar.

## CI workflows

| Workflow | Trigger | Purpose |
|---|---|---|
| `fern-docs-ci.yml` | PR touching `docs/**` or `fern/**` | `fern check` + broken-links validation |
| `fern-docs-preview-build.yml` | PR touching `docs/**` or `fern/**` | Collects sources as artifact (no secrets) |
| `fern-docs-preview-comment.yml` | After preview build completes | Generates preview URL and posts PR comment |
| `publish-fern-docs.yml` | `docs/v*` tag push or manual dispatch | Publishes to production |

Preview and publish workflows require `DOCS_FERN_TOKEN` — a repo secret provisioned by the docs infrastructure team for this project.

## Publishing

Push a `docs/v*` tag to trigger a publish:

```bash
git tag docs/v1.0.0
git push origin docs/v1.0.0
```

Or trigger manually from the **Actions** tab → **Publish Fern Docs** → **Run workflow**.
