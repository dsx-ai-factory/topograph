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

// Dependabot must wait at least 7 days after a release before it proposes the
// update, on every ecosystem, for every update type and every dependency. 7
// days is the threshold zizmor's dependabot-cooldown audit applies by default.
//
// cooldownViolations checks a parsed dependabot.yml. The live file must pass
// it, and the fixtures below show that every rule in it can fail: each one
// that must be flagged breaks one rule, and each one that must pass sits on
// the allowed side of a boundary.

import { test } from 'node:test';
import assert from 'node:assert/strict';
import { join } from 'node:path';

import { GITHUB_DIR, loadWorkflow } from './lib/harness.mjs';

const MIN_COOLDOWN_DAYS = 7;

// On an ecosystem with SemVer support, gomod among ours, a semver-*-days key
// replaces default-days for that update type, so a shorter one would undercut
// the policy. The keys are checked on every ecosystem: where Dependabot does
// not support them they have no effect, and a value under 7 would misstate
// the policy.
const SEMVER_DAYS = ['semver-major-days', 'semver-minor-days', 'semver-patch-days'];

function longEnough(days) {
  return typeof days === 'number' && days >= MIN_COOLDOWN_DAYS;
}

// Every way a parsed dependabot.yml breaks the policy, one message per
// finding, each naming the updates entry by its package ecosystem. An empty
// list means the config keeps the policy; a config with no updates entries is
// a finding, since it would pass every per-entry rule without being checked.
function cooldownViolations(config) {
  const updates = config?.updates;
  if (!Array.isArray(updates) || updates.length === 0) return ['dependabot.yml has no updates entries'];
  const found = [];
  updates.forEach((entry, index) => {
    const ecosystem = entry?.['package-ecosystem'] ?? `updates[${index}]`;
    const cooldown = entry?.cooldown;
    if (cooldown === undefined || cooldown === null) {
      found.push(`${ecosystem}: no cooldown, want default-days >= ${MIN_COOLDOWN_DAYS}`);
      return;
    }
    const days = cooldown['default-days'];
    if (!longEnough(days)) {
      found.push(`${ecosystem}: cooldown default-days is ${JSON.stringify(days)}, want >= ${MIN_COOLDOWN_DAYS}`);
    }
    for (const key of SEMVER_DAYS) {
      const semverDays = cooldown[key];
      if (semverDays !== undefined && !longEnough(semverDays)) {
        found.push(`${ecosystem}: cooldown ${key} is ${JSON.stringify(semverDays)}, want >= ${MIN_COOLDOWN_DAYS}`);
      }
    }
    // `include` limits the cooldown to the dependencies it lists unless it
    // holds "*", and `exclude` lifts the cooldown from the ones it lists, even
    // those `include` names. Either would let some updates open as soon as a
    // release is out.
    const include = cooldown.include;
    if (include !== undefined && !(Array.isArray(include) && include.includes('*'))) {
      found.push(`${ecosystem}: cooldown include is ${JSON.stringify(include)}, want it absent or holding "*"`);
    }
    const exclude = cooldown.exclude;
    if (exclude !== undefined && !(Array.isArray(exclude) && exclude.length === 0)) {
      found.push(`${ecosystem}: cooldown exclude is ${JSON.stringify(exclude)}, want it absent or empty`);
    }
  });
  return found;
}

test('dependabot.yml keeps the cooldown policy', () => {
  assert.deepEqual(cooldownViolations(loadWorkflow(join(GITHUB_DIR, 'dependabot.yml'))), []);
});

// A config with one gomod entry whose cooldown is `cooldown`, or that has no
// cooldown when `cooldown` is undefined.
function gomod(cooldown) {
  const entry = { 'package-ecosystem': 'gomod', directory: '/' };
  if (cooldown !== undefined) entry.cooldown = cooldown;
  return { version: 2, updates: [entry] };
}

const MUST_FLAG = [
  ['a config with no updates key', { version: 2 }, ['dependabot.yml has no updates entries']],
  ['a config with an empty updates list', { version: 2, updates: [] }, ['dependabot.yml has no updates entries']],
  ['an entry with no cooldown', gomod(undefined), ['gomod: no cooldown, want default-days >= 7']],
  ['default-days 6', gomod({ 'default-days': 6 }), ['gomod: cooldown default-days is 6, want >= 7']],
  ['default-days as a string', gomod({ 'default-days': '7' }), ['gomod: cooldown default-days is "7", want >= 7']],
  [
    'a cooldown with only a SemVer key',
    gomod({ 'semver-major-days': 7 }),
    ['gomod: cooldown default-days is undefined, want >= 7'],
  ],
  [
    'semver-major-days 6',
    gomod({ 'default-days': 7, 'semver-major-days': 6 }),
    ['gomod: cooldown semver-major-days is 6, want >= 7'],
  ],
  [
    'semver-minor-days 1',
    gomod({ 'default-days': 7, 'semver-minor-days': 1 }),
    ['gomod: cooldown semver-minor-days is 1, want >= 7'],
  ],
  [
    'semver-patch-days 1',
    gomod({ 'default-days': 7, 'semver-patch-days': 1 }),
    ['gomod: cooldown semver-patch-days is 1, want >= 7'],
  ],
  [
    'semver-patch-days as a string',
    gomod({ 'default-days': 7, 'semver-patch-days': '7' }),
    ['gomod: cooldown semver-patch-days is "7", want >= 7'],
  ],
  [
    'include [foo]',
    gomod({ 'default-days': 7, include: ['foo'] }),
    ['gomod: cooldown include is ["foo"], want it absent or holding "*"'],
  ],
  [
    'include as the string "*"',
    gomod({ 'default-days': 7, include: '*' }),
    ['gomod: cooldown include is "*", want it absent or holding "*"'],
  ],
  [
    'exclude [foo]',
    gomod({ 'default-days': 7, exclude: ['foo'] }),
    ['gomod: cooldown exclude is ["foo"], want it absent or empty'],
  ],
  [
    'exclude with no value',
    gomod({ 'default-days': 7, exclude: null }),
    ['gomod: cooldown exclude is null, want it absent or empty'],
  ],
  [
    'several breaches on one entry',
    gomod({ 'default-days': 6, 'semver-patch-days': 1, exclude: ['foo'] }),
    [
      'gomod: cooldown default-days is 6, want >= 7',
      'gomod: cooldown semver-patch-days is 1, want >= 7',
      'gomod: cooldown exclude is ["foo"], want it absent or empty',
    ],
  ],
  [
    'one short entry beside a compliant one',
    {
      version: 2,
      updates: [
        { 'package-ecosystem': 'gomod', cooldown: { 'default-days': 7 } },
        { 'package-ecosystem': 'docker', cooldown: { 'default-days': 1 } },
      ],
    },
    ['docker: cooldown default-days is 1, want >= 7'],
  ],
  [
    'an entry with no package-ecosystem',
    { version: 2, updates: [{ 'package-ecosystem': 'gomod', cooldown: { 'default-days': 7 } }, { directory: '/' }] },
    ['updates[1]: no cooldown, want default-days >= 7'],
  ],
];

for (const [name, config, want] of MUST_FLAG) {
  test(`flags ${name}`, () => {
    assert.deepEqual(cooldownViolations(config), want);
  });
}

const MUST_PASS = [
  ['default-days 7', { 'default-days': 7 }],
  [
    'every SemVer key at 7',
    { 'default-days': 7, 'semver-major-days': 7, 'semver-minor-days': 7, 'semver-patch-days': 7 },
  ],
  ['include ["*"]', { 'default-days': 7, include: ['*'] }],
  ['include holding "*" beside names', { 'default-days': 7, include: ['*', 'foo'] }],
  ['an empty exclude', { 'default-days': 7, exclude: [] }],
];

for (const [name, cooldown] of MUST_PASS) {
  test(`allows ${name}`, () => {
    assert.deepEqual(cooldownViolations(gomod(cooldown)), []);
  });
}
