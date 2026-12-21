// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Tests for the guards in .github/workflows/fern-docs-preview-comment.yml
// that decide where DOCS_FERN_TOKEN goes. The workflow runs only from main,
// so a pull request that edits it never runs it; these tests run the
// metadata and preview URL steps' own bash against chosen inputs instead.
// The Fern CLI is replaced by a stub that prints a chosen log, so no test
// calls Fern or needs a token. The last test pins the job's condition.

import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { GITHUB_DIR, extractStep, loadWorkflow, runBash } from './lib/harness.mjs';

const WORKFLOW = join(GITHUB_DIR, 'workflows', 'fern-docs-preview-comment.yml');

// The preview URL step reads Fern's log with `grep -oP`, which GNU grep on
// the ubuntu-latest runner supports and the BSD grep that ships with macOS
// does not. Where grep has no -P, those tests are skipped locally. In CI
// (the CI variable is set) they always run, and the grep check below fails,
// so the guard never loses its coverage while the run stays green.
const grepP = spawnSync('grep', ['-oP', 'a\\Kb'], { input: 'ab\n', encoding: 'utf8' });
const HAS_GREP_P = grepP.status === 0 && grepP.stdout === 'b\n';
const IN_CI = Boolean(process.env.CI);
const NO_GREP_P = HAS_GREP_P || IN_CI ? false : 'grep on PATH has no -P (PCRE); CI runs these';

test('grep on PATH supports -P in CI, where the preview URL tests must run', { skip: IN_CI ? false : 'checked only in CI' }, () => {
  assert.ok(HAS_GREP_P, 'grep on PATH has no -P (PCRE); the preview URL tests cannot run');
});

// Runs step `stepId` of the preview job with `env`, in a workspace that has
// a stub Fern CLI at the path the step calls. The stub prints FAKE_FERN_LOG.
// Returns the bash result and the step's outputs, parsed from GITHUB_OUTPUT.
function runStep(stepId, env) {
  const { run } = extractStep(WORKFLOW, 'preview', stepId);
  const workspace = mkdtempSync(join(tmpdir(), 'fern-preview-test-'));
  try {
    const bin = join(workspace, 'trusted', 'tools', 'fern-cli', 'node_modules', '.bin');
    mkdirSync(bin, { recursive: true });
    const fern = join(bin, 'fern');
    writeFileSync(fern, '#!/usr/bin/env bash\nprintf \'%s\\n\' "$FAKE_FERN_LOG"\n');
    chmodSync(fern, 0o755);
    const outputFile = join(workspace, 'github-output');
    writeFileSync(outputFile, '');
    const result = runBash(run, { ...env, GITHUB_WORKSPACE: workspace, GITHUB_OUTPUT: outputFile });
    const outputs = {};
    for (const line of readFileSync(outputFile, 'utf8').split('\n')) {
      const eq = line.indexOf('=');
      if (eq > 0) outputs[line.slice(0, eq)] = line.slice(eq + 1);
    }
    return { ...result, outputs };
  } finally {
    rmSync(workspace, { recursive: true, force: true });
  }
}

function readMetadata(headBranch) {
  return runStep('metadata', { HEAD_BRANCH: headBranch });
}

// A Fern log line as the CLI prints it after publishing a preview.
function published(url) {
  return `Published docs to ${url} (took 12.3s)`;
}

function generate(fernLog, prNumber = '42') {
  return runStep('generate-docs', {
    FAKE_FERN_LOG: fernLog,
    HEAD_REF: `pull-request/${prNumber}`,
    PR_NUMBER: prNumber,
    FERN_TOKEN: 'not-a-real-token',
  });
}

test('metadata takes the PR number from a pull-request/<n> branch', () => {
  const result = readMetadata('pull-request/42');
  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.deepEqual(result.outputs, { pr_number: '42', head_ref: 'pull-request/42' });
});

for (const branch of [
  'main',
  'pull-request/',
  'pull-request/42a',
  'pull-request/4 2',
  'pull-request/42/extra',
  'pull-request/../42',
  'pull-request/-1',
  'pull-request/42\nmain',
  'feature/pull-request/42',
  '',
]) {
  test(`metadata rejects head branch ${JSON.stringify(branch)}`, () => {
    const result = readMetadata(branch);
    assert.notEqual(result.status, 0);
    assert.match(result.stdout, /::error::Unexpected head branch for a docs preview/);
    assert.deepEqual(result.outputs, {});
  });
}

for (const url of [
  'https://nvidia-preview-pull-request-42.docs.buildwithfern.com',
  'https://nvidia-preview-pull-request-42.docs.buildwithfern.com/',
  'https://nvidia-preview-pull-request-42.docs.buildwithfern.com/topograph/overview',
]) {
  test(`preview URL accepts ${url}`, { skip: NO_GREP_P }, () => {
    const result = generate(published(url));
    assert.equal(result.status, 0, result.stdout + result.stderr);
    assert.deepEqual(result.outputs, { preview_url: url });
  });
}

for (const [name, log] of [
  ['another PR number', published('https://nvidia-preview-pull-request-43.docs.buildwithfern.com')],
  ['a longer PR number', published('https://nvidia-preview-pull-request-420.docs.buildwithfern.com')],
  ['a lookalike host', published('https://nvidia-preview-pull-request-42.docs-buildwithfern.com')],
  ['a suffixed host', published('https://nvidia-preview-pull-request-42.docs.buildwithfern.com.example.com')],
  ['a prefixed host', published('https://evil-nvidia-preview-pull-request-42.docs.buildwithfern.com')],
  ['userinfo before the host', published('https://nvidia-preview-pull-request-42.docs.buildwithfern.com@example.com')],
  ['a port', published('https://nvidia-preview-pull-request-42.docs.buildwithfern.com:8443/')],
  ['plain http', published('http://nvidia-preview-pull-request-42.docs.buildwithfern.com')],
  [
    'a second published line',
    [
      published('https://nvidia-preview-pull-request-42.docs.buildwithfern.com'),
      published('https://example.com'),
    ].join('\n'),
  ],
]) {
  test(`preview URL rejects ${name}`, { skip: NO_GREP_P }, () => {
    const result = generate(log);
    assert.notEqual(result.status, 0);
    assert.match(result.stdout, /::error::Fern reported an unexpected preview URL; not using it\./);
    assert.deepEqual(result.outputs, {});
  });
}

test('preview URL fails when Fern prints no published URL', { skip: NO_GREP_P }, () => {
  const result = generate('Something went wrong');
  assert.notEqual(result.status, 0);
  assert.match(result.stdout, /::error::Failed to generate preview URL/);
  assert.deepEqual(result.outputs, {});
});

test('the preview job runs only for a successful push of a pull-request/<n> branch in this repository', () => {
  const job = loadWorkflow(WORKFLOW).jobs.preview;
  // Compare the &&-joined clauses as a set, so reordering them or refolding
  // the YAML still passes, while dropping one, adding one, or joining them
  // with || fails.
  const clauses = String(job.if)
    .split('&&')
    .map((clause) => clause.replace(/\s+/g, ' ').trim())
    .sort();
  assert.deepEqual(clauses, [
    "github.event.workflow_run.conclusion == 'success'",
    "github.event.workflow_run.event == 'push'",
    'github.event.workflow_run.head_repository.full_name == github.repository',
    "startsWith(github.event.workflow_run.head_branch, 'pull-request/')",
  ].sort());
  assert.equal(job['runs-on'], 'ubuntu-latest');
});

test('the PR number reaches the steps only from the head branch GitHub sets', () => {
  const metadata = extractStep(WORKFLOW, 'preview', 'metadata');
  assert.deepEqual(metadata.env, { HEAD_BRANCH: '${{ github.event.workflow_run.head_branch }}' });
  assert.doesNotMatch(metadata.run, /preview-metadata\/(pr_number|head_ref)/);
  const generateDocs = extractStep(WORKFLOW, 'preview', 'generate-docs');
  assert.equal(generateDocs.env.PR_NUMBER, '${{ steps.metadata.outputs.pr_number }}');
  assert.equal(generateDocs.env.HEAD_REF, '${{ steps.metadata.outputs.head_ref }}');
});
