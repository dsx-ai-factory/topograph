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

// Tests for .github/workflows/pr-description.yaml. Each test runs the job's
// github-script step on a pull request body the way the runner does: the body
// arrives in the BODY environment variable, the payload names the author, and
// the fake GitHub client fails the test on any API call. The fixture bodies
// are in fixtures/pr-description/.

import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { Worker } from 'node:worker_threads';

import {
  GITHUB_DIR,
  extractStep,
  fakeCore,
  loadWorkflow,
  recordingGithub,
  runGithubScript,
} from './lib/harness.mjs';

const WORKFLOW = join(GITHUB_DIR, 'workflows', 'pr-description.yaml');
const FIXTURES = join(GITHUB_DIR, 'tests', 'fixtures', 'pr-description');
const TEMPLATE = join(GITHUB_DIR, 'PULL_REQUEST_TEMPLATE.md');

const SUMMARY = 'Summary is empty or missing.';
const LINKED_ISSUE =
  'Linked issue: add "Fixes #N", "Closes #N" or "Related: #N", or tick "Trivial fix" when CONTRIBUTING.md exempts the change.';
const TYPE_OF_CHANGE = 'Type of change: tick at least one box.';
const TESTING = 'Testing is empty or missing.';
const ALL_FOUR = [SUMMARY, LINKED_ISSUE, TYPE_OF_CHANGE, TESTING];
const FAILED = 'The pull request description is incomplete; see the job summary.';

const PASS_LOG = {
  info: ['The pull request description has every required part.'],
  warning: [],
  error: [],
  notice: [],
  failed: [],
  summary: [],
};

// A BODY in the caller's environment must not stand in for a missing one.
delete process.env.BODY;

function fixture(name) {
  return readFileSync(join(FIXTURES, name), 'utf8');
}

// Returns `body` with the first `from` replaced by `to`, and fails when
// `from` is absent, so a fixture edit cannot silently change nothing.
function edit(body, from, to) {
  assert.ok(body.includes(from), `the body does not contain ${JSON.stringify(from)}`);
  return body.replace(from, to);
}

// The job summary for a failed check, as fakeCore renders it.
function failureSummary(messages) {
  return (
    '<h3>The pull request description is incomplete</h3>\n' +
    `<ul>${messages.map((m) => `<li>${m}</li>`).join('')}</ul>\n` +
    '<p>Edit the pull request description to fill in each part listed above. Saving the edit re-runs this check.</p>\n'
  );
}

// Runs the check step for a pull request with `body`. `env` is what the
// step's env: block hands the script; by default BODY is the body itself.
// fakeCore records only an annotation's message, so core.error is wrapped to
// also check that every error annotation carries the check's title.
async function check(body, { userType = 'User', env = { BODY: body } } = {}) {
  const { script } = extractStep(WORKFLOW, 'pr-description', 'check');
  const { github, calls } = recordingGithub({});
  const { core, log } = fakeCore();
  const errorOptions = [];
  const recordError = core.error;
  core.error = (message, options) => {
    errorOptions.push(options);
    recordError(message);
  };
  const context = {
    eventName: 'pull_request_target',
    repo: { owner: 'dsx-ai-factory', repo: 'topograph' },
    payload: { pull_request: { number: 7, body, user: { login: 'contributor', type: userType } } },
  };
  await runGithubScript(script, { github, context, core, env });
  assert.deepEqual(calls, []);
  assert.deepEqual(errorOptions, log.error.map(() => ({ title: 'PR description' })));
  return log;
}

// The source of a worker thread that runs the check step once, the way
// check() does, and posts back what the step reported and how long the
// script ran. It posts { started: true } just before the script starts.
const DEADLINE_WORKER = `
const { parentPort, workerData } = require('node:worker_threads');
import(workerData.harness).then(async ({ fakeCore, recordingGithub, runGithubScript }) => {
  const { github, calls } = recordingGithub({});
  const { core, log } = fakeCore();
  parentPort.postMessage({ started: true });
  const started = performance.now();
  await runGithubScript(workerData.script, {
    github,
    context: workerData.context,
    core,
    env: { BODY: workerData.body },
  });
  parentPort.postMessage({ ms: performance.now() - started, log, calls });
});
`;

// Runs the check step on `body` in a worker thread and rejects if the script
// has not finished `limitMs` after it started. A regular expression that
// backtracks holds the thread it runs on, so neither a timer nor node:test's
// own timeout can fire on that thread until it is done; a worker can be
// stopped from here.
function checkWithDeadline(body, limitMs) {
  const { script } = extractStep(WORKFLOW, 'pr-description', 'check');
  const context = {
    eventName: 'pull_request_target',
    repo: { owner: 'dsx-ai-factory', repo: 'topograph' },
    payload: { pull_request: { number: 7, body, user: { login: 'contributor', type: 'User' } } },
  };
  const harness = pathToFileURL(join(GITHUB_DIR, 'tests', 'lib', 'harness.mjs')).href;
  const worker = new Worker(DEADLINE_WORKER, { eval: true, workerData: { harness, script, context, body } });
  return new Promise((resolve, reject) => {
    let timer;
    const settle = (fn, value) => {
      clearTimeout(timer);
      worker.terminate();
      fn(value);
    };
    worker.on('message', (message) => {
      if (message.started) {
        timer = setTimeout(
          () => settle(reject, new Error(`the check did not finish within ${limitMs} ms`)),
          limitMs,
        );
      } else {
        settle(resolve, message);
      }
    });
    worker.on('error', (error) => settle(reject, error));
    worker.on('exit', (code) => settle(reject, new Error(`the worker exited with code ${code} before reporting`)));
  });
}

test('untouched template fails all four rules', async () => {
  const log = await check(readFileSync(TEMPLATE, 'utf8'));
  assert.deepEqual(log.error, ALL_FOUR);
  assert.deepEqual(log.failed, [FAILED]);
  assert.deepEqual(log.summary, [
    '<h3>The pull request description is incomplete</h3>\n' +
      '<ul><li>Summary is empty or missing.</li>' +
      '<li>Linked issue: add "Fixes #N", "Closes #N" or "Related: #N", or tick "Trivial fix" when CONTRIBUTING.md exempts the change.</li>' +
      '<li>Type of change: tick at least one box.</li>' +
      '<li>Testing is empty or missing.</li></ul>\n' +
      '<p>Edit the pull request description to fill in each part listed above. Saving the edit re-runs this check.</p>\n',
  ]);
  assert.deepEqual([log.info, log.notice, log.warning], [[], [], []]);
});

test('complete body passes', async () => {
  assert.deepEqual(await check(fixture('complete.md')), PASS_LOG);
});

test('each rule fails alone', async (t) => {
  const complete = fixture('complete.md');
  const cases = [
    [
      'summary',
      edit(
        complete,
        'Adds a check that the pull request description fills in the template, so a\n' +
          'reviewer can read the change without opening the diff first.\n',
        '',
      ),
      SUMMARY,
    ],
    ['linked issue', edit(complete, 'Fixes: #612 ', 'Fixes: '), LINKED_ISSUE],
    // Area and Checklist still have ticked boxes, so only the Type of change
    // section can satisfy this rule.
    ['type of change', edit(complete, '- [x] Build or CI', '- [ ] Build or CI'), TYPE_OF_CHANGE],
    ['testing', edit(complete, "`node --test '.github/tests/**/*.test.mjs'` passes.\n", ''), TESTING],
  ];
  for (const [name, body, message] of cases) {
    await t.test(name, async () => {
      const log = await check(body);
      assert.deepEqual(log.error, [message]);
      assert.deepEqual(log.failed, [FAILED]);
      assert.deepEqual(log.summary, [failureSummary([message])]);
    });
  }
});

test('trivial fix with no issue passes', async () => {
  const body = fixture('trivial-fix.md');
  assert.match(body, /^Fixes: <!--[^\n]*-->\nRelated: <!--[^\n]*-->\n- \[x\] Trivial fix/m);
  assert.deepEqual(await check(body), PASS_LOG);
});

// Task list item prefixes, each up to and including the character after the
// box. GitHub renders a ticked box for a list item whose text starts with
// [x] or [X] and then a space or tab (GFM spec 0.29-gfm, 5.3 "Task list
// items"; cmark-gfm's tasklist scanner). The item can use any list marker
// (5.2: -, +, *, or 1 to 9 digits and . or )), can be indented up to three
// spaces, and has one to four spaces between the marker and the box. Four
// spaces of indentation, or five after the marker, make an indented code
// block or paragraph text instead, which renders no box.
const TICKED_ACCEPTED = [
  '- [X] ',
  '* [x] ',
  '+ [X] ',
  '1. [x] ',
  '1) [x] ',
  '123456789. [x] ',
  '   - [x] ',
  '- [x]\t',
  '-  [x] ',
  '-\t[x] ',
];
const TICKED_REJECTED = ['-[x] ', '    - [x] ', '-     [x] ', '1234567890. [x] ', '- [x]'];

test('type of change accepts every ticked task list form GitHub renders', async (t) => {
  // The ticked item is the only item in the section, right after its guidance
  // comment, so an indented line there is a code block, not a nested item.
  const complete = fixture('complete.md');
  const list =
    '- [ ] Bug fix\n- [ ] New feature\n- [ ] Breaking change\n- [ ] Documentation\n' +
    '- [ ] Refactoring (no behavior change)\n- [x] Build or CI\n';
  for (const prefix of TICKED_ACCEPTED) {
    await t.test(`accepts ${JSON.stringify(prefix)}`, async () => {
      assert.deepEqual(await check(edit(complete, list, `${prefix}Build or CI\n`)), PASS_LOG);
    });
  }
  for (const prefix of TICKED_REJECTED) {
    await t.test(`rejects ${JSON.stringify(prefix)}`, async () => {
      const log = await check(edit(complete, list, `${prefix}Build or CI\n`));
      assert.deepEqual(log.error, [TYPE_OF_CHANGE]);
    });
  }
});

test('trivial fix accepts every ticked task list form GitHub renders', async (t) => {
  // trivial-fix.md has no issue reference, so only its Trivial fix box can
  // satisfy the rule. The box follows the Related: line, so an indented line
  // there is paragraph text.
  const trivial = fixture('trivial-fix.md');
  // An ordered list that interrupts the Related: paragraph has to start at 1,
  // so 123456789. there continues the paragraph and renders no box (GitHub's
  // renderer, 2026-12-09).
  const interrupting = TICKED_ACCEPTED.filter((prefix) => prefix !== '123456789. [x] ');
  assert.equal(interrupting.length, TICKED_ACCEPTED.length - 1);
  for (const prefix of interrupting) {
    await t.test(`accepts ${JSON.stringify(prefix)}`, async () => {
      assert.deepEqual(await check(edit(trivial, '- [x] Trivial fix', `${prefix}Trivial fix`)), PASS_LOG);
    });
  }
  for (const prefix of [...TICKED_REJECTED, '123456789. [x] ', '2) [x] ']) {
    await t.test(`rejects ${JSON.stringify(prefix)}`, async () => {
      const log = await check(edit(trivial, '- [x] Trivial fix', `${prefix}Trivial fix`));
      assert.deepEqual(log.error, [LINKED_ISSUE]);
    });
  }
  // With the reference lines deleted, the box is the section's first line,
  // right after the guidance comment: three spaces still make a list item,
  // four make an indented code block.
  const references =
    'Fixes: <!-- #123 if this PR closes the issue -->\nRelated: <!-- #123 if this PR is partial work -->\n- [x] Trivial fix';
  await t.test('accepts "   - [x] " as the first line', async () => {
    assert.deepEqual(await check(edit(trivial, references, '   - [x] Trivial fix')), PASS_LOG);
  });
  await t.test('rejects "    - [x] " as the first line', async () => {
    const log = await check(edit(trivial, references, '    - [x] Trivial fix'));
    assert.deepEqual(log.error, [LINKED_ISSUE]);
  });
  // The label has to start the ticked item's text; another ticked box under
  // Linked issue does not exempt the change.
  for (const line of ['- [x] Not a Trivial fix', '- [x] Bug fix']) {
    await t.test(`rejects ${JSON.stringify(line)}`, async () => {
      const log = await check(edit(trivial, '- [x] Trivial fix', line));
      assert.deepEqual(log.error, [LINKED_ISSUE]);
    });
  }
});

// A ticked box nested in a list renders too. Under a list item, a nested item
// can be indented up to three columns past the start of the parent's text,
// and a tab advances to the next multiple of four. The parent stays open
// across blank lines and across lazy continuation lines, so four or more
// columns of indentation there still make a task list item; once a blank line
// and a less indented paragraph end the list, they make a code block again.
// Each expectation is what GitHub's renderer did with the lines on their own
// (POST /markdown, mode gfm, on 2026-12-04).
const NESTED_ACCEPTED = [
  '- Code changes\n    - [x] Build or CI\n',
  '- Code changes\n  - [x] Build or CI\n',
  '- Code changes\n\t- [x] Build or CI\n',
  '- Code changes\n  - CI\n      - [x] Build or CI\n',
  '- Code changes\n\n    - [x] Build or CI\n',
  '10. Code changes\n    - [x] Build or CI\n',
  '- Code\n  - CI\n      - [ ] Other\n  - [x] Build or CI\n',
  '- Code changes\nmore text\n    - [x] Build or CI\n',
  '- Code changes\n\n  more\n    - [x] Build or CI\n',
  '- Code changes\n     - [x] Build or CI\n',
  '- Code\n    - CI\n      - [x] Build or CI\n',
  '-     Code changes\n     - [x] Build or CI\n',
  '-\n     - [x] Build or CI\n',
  '- Code\n\n      code\n    - [x] Build or CI\n',
  // The space after a marker is measured in columns, so a tab there puts
  // the item's text at the next tab stop.
  '-\tCode changes\n      - [x] Build or CI\n',
  // A list can be the first thing in another list item, on the same line.
  '- - [x] Build or CI\n',
  '- 1. [x] Build or CI\n',
  '1. - [x] Build or CI\n',
  '- - Code\n      - [x] Build or CI\n',
  '* * *\n- [x] Build or CI\n',
  // Two markers are not a rule: "- -" is an empty item inside another. Nor
  // is a line with other text among the markers.
  '- -\n    - [x] Build or CI\n',
  '- x - -\n    - [x] Build or CI\n',
];
const NESTED_REJECTED = [
  '- Code changes\n      - [x] Build or CI\n',
  '-Code changes\n    - [x] Build or CI\n',
  '-\n      - [x] Build or CI\n',
  '- Code\n    - CI\n     - Docs\n      - [x] Build or CI\n',
  // Only paragraph text can be continued by an unindented line: after a
  // fence, an empty item or indented code, the line closes the list.
  '- Code\n  ```\n  x\n  ```\nfoo\n    - [x] Build or CI\n',
  '-\nfoo\n    - [x] Build or CI\n',
  '-     code\nfoo\n    - [x] Build or CI\n',
  '- Code\n\n      code\nfoo\n    - [x] Build or CI\n',
  // An empty item's text starts one column after the marker, whatever
  // spaces follow it.
  '-    \n      - [x] Build or CI\n',
  // Three or more -, * or _ with only spaces between make a horizontal rule,
  // not a list, at the top level or as an item's text.
  '- - -\n    - [x] Build or CI\n',
  '- * * *\n      - [x] Build or CI\n',
  '- Code\n___\n    - [x] Build or CI\n',
  '- * * *\nfoo\n    - [x] Build or CI\n',
  '- Code changes\n\nSome text\n\n    - [x] Build or CI\n',
  'Some text\n    - [x] Build or CI\n',
  '\t- [x] Build or CI\n',
];

test('type of change counts a ticked box nested in a list', async (t) => {
  const complete = fixture('complete.md');
  const list =
    '- [ ] Bug fix\n- [ ] New feature\n- [ ] Breaking change\n- [ ] Documentation\n' +
    '- [ ] Refactoring (no behavior change)\n- [x] Build or CI\n';
  for (const lines of NESTED_ACCEPTED) {
    await t.test(`accepts ${JSON.stringify(lines)}`, async () => {
      assert.deepEqual(await check(edit(complete, list, lines)), PASS_LOG);
    });
  }
  for (const lines of NESTED_REJECTED) {
    await t.test(`rejects ${JSON.stringify(lines)}`, async () => {
      const log = await check(edit(complete, list, lines));
      assert.deepEqual(log.error, [TYPE_OF_CHANGE]);
    });
  }
});

// A ticked box inside a block quote renders too. A quote marker is > where a
// list item could start, or as an item's text. One column of space after it
// belongs to the marker; a tab there keeps the rest of its width as
// indentation, measured to the next tab stop. Inside the quote, columns count
// from there, and the quote holds lists, fences and quotes as the top level
// does. A line without > ends the quote unless it continues paragraph text
// inside it, and a blank line ends it. Each expectation is what GitHub's
// renderer did with the lines on their own (POST /markdown, mode gfm, on
// 2026-12-07).
const QUOTE_ACCEPTED = [
  '> - [x] Build or CI\n',
  '>- [x] Build or CI\n',
  '> > - [x] Build or CI\n',
  '>> - [x] Build or CI\n',
  '   > - [x] Build or CI\n',
  '> 1. [x] Build or CI\n',
  '> - [ ] Bug fix\n> - [x] Build or CI\n',
  '> > > > > - [x] Build or CI\n',
  '>\t- [x] Build or CI\n',
  '> \t- [x] Build or CI\n',
  '  >\t- [x] Build or CI\n',
  '>\t - [x] Build or CI\n',
  // Tab stops are those of the whole line, also after a list marker inside a
  // quote.
  '> -\t  [x] Build or CI\n',
  // A quote inside a list item, on the item's line or under it, and a list
  // inside a quote.
  '- Code changes\n  > - [x] Build or CI\n',
  '- > - [x] Build or CI\n',
  '> - Code changes\n>     - [x] Build or CI\n',
  '   > - Code\n>      - [x] Build or CI\n',
  // A lazy line continues the item's text, so the quote and the item stay
  // open.
  '> - Code changes\nmore text\n>     - [x] Build or CI\n',
  // A line without > that does not continue paragraph text is outside the
  // quote, and a fence inside the quote ends with it.
  '- Code changes\n> - [x] Build or CI\n',
  '> Some text\n- [x] Build or CI\n',
  '> ```\n- [x] Build or CI\n',
  '> ```\nx\n> - [x] Build or CI\n',
  '> ```\n> x\n> ```\n> - [x] Build or CI\n',
  '> * * *\n> - [x] Build or CI\n',
  '> > Some text\n> - [x] Build or CI\n',
  // A > outside the item that held the quote starts a new quote; the old one
  // ended with the item, and so did the fence in it.
  '- > ```\n> - [x] Build or CI\n',
  // A quote on a new item's line is a new quote, even with its > in the same
  // column as the one in the item before, so the fence there ended with it.
  '- > ```\n- > - [x] Build or CI\n',
  '> - > ```\n> - > - [x] Build or CI\n',
  '- > a\n  > ```\n- > - [x] Build or CI\n',
];
const QUOTE_REJECTED = [
  // Four columns of indentation make code, before the marker or after its
  // one column of space, with tab stops measured on the whole line.
  '    > - [x] Build or CI\n',
  '>     - [x] Build or CI\n',
  '>\t\t- [x] Build or CI\n',
  ' >\t\t- [x] Build or CI\n',
  '>\t  - [x] Build or CI\n',
  '> - Code\n>       - [x] Build or CI\n',
  '> - -\t  [x] Build or CI\n',
  '> - >\t  - [x] Build or CI\n',
  // A blank line ends the quote, so the next one starts with no list open.
  '> - Code changes\n\n>     - [x] Build or CI\n',
  // A fence inside a quote holds the quoted lines after it; a quote inside a
  // fence is code.
  '> ```\n> - [x] Build or CI\n> ```\n',
  '- > ```\n  > - [x] Build or CI\n  > ```\n',
  '```\n> - [x] Build or CI\n```\n',
  // After paragraph text, deeper indentation continues the text, inside the
  // quote or lazily after it.
  '> Some text\n>     - [x] Build or CI\n',
  '> Some text\n    - [x] Build or CI\n',
  '> > Some text\n>     - [x] Build or CI\n',
  '> - Code\n> lazy\n    - [x] Build or CI\n',
  // A quote ends the list before it, so the indented line continues the
  // quote's text rather than nesting in the item.
  '- Code changes\n> Some text\n    - [x] Build or CI\n',
  '> [x] Build or CI\n',
  // A new item's quote starts with no list open, so four columns make code.
  '- > - Code\n- >     - [x] Build or CI\n',
  '> - > - Code\n> - >     - [x] Build or CI\n',
];

test('type of change counts a ticked box in a block quote', async (t) => {
  const complete = fixture('complete.md');
  const list =
    '- [ ] Bug fix\n- [ ] New feature\n- [ ] Breaking change\n- [ ] Documentation\n' +
    '- [ ] Refactoring (no behavior change)\n- [x] Build or CI\n';
  for (const lines of QUOTE_ACCEPTED) {
    await t.test(`accepts ${JSON.stringify(lines)}`, async () => {
      assert.deepEqual(await check(edit(complete, list, lines)), PASS_LOG);
    });
  }
  for (const lines of QUOTE_REJECTED) {
    await t.test(`rejects ${JSON.stringify(lines)}`, async () => {
      const log = await check(edit(complete, list, lines));
      assert.deepEqual(log.error, [TYPE_OF_CHANGE]);
    });
  }
});

test('trivial fix counts a ticked box in a block quote', async (t) => {
  const trivial = fixture('trivial-fix.md');
  await t.test('accepts the box in a quote', async () => {
    assert.deepEqual(await check(edit(trivial, '- [x] Trivial fix', '> - [x] Trivial fix')), PASS_LOG);
  });
  await t.test('rejects the box four columns into a quote', async () => {
    const log = await check(edit(trivial, '- [x] Trivial fix', '>     - [x] Trivial fix'));
    assert.deepEqual(log.error, [LINKED_ISSUE]);
  });
});

// A heading line, one to six # and then a space, a tab or nothing, is never
// paragraph text, so it does not continue a paragraph inside a quote or a
// list item: it ends the quote, and it closes the items it is indented less
// than. An item whose text is a heading holds no paragraph either. Each
// expectation is what GitHub's renderer did with the lines on their own (POST
// /markdown, mode gfm, on 2026-12-09).
const HEADING_ACCEPTED = [
  '# Head\n- [x] Build or CI\n',
  '> # Head\n> - [x] Build or CI\n',
  '- # Head\nlazy\n  - [x] Build or CI\n',
  // Seven #, or a # with no space after it, is paragraph text.
  '- Code\n####### x\n    - [x] Build or CI\n',
  '- Code\n#5 more\n    - [x] Build or CI\n',
];
const HEADING_REJECTED = [
  'text\n> - Code\n# Boundary\n>     - [x] Build or CI\n',
  '> - Code\n# Boundary\n>     - [x] Build or CI\n',
  '> - # Head\nlazy\n>     - [x] Build or CI\n',
  '- # Head\nlazy\n    - [x] Build or CI\n',
  '- Code\n# x\n    - [x] Build or CI\n',
  '- Code\n#\n    - [x] Build or CI\n',
  '- Code\n#\tx\n    - [x] Build or CI\n',
];

test('type of change reads a heading as the end of a paragraph', async (t) => {
  const complete = fixture('complete.md');
  const list =
    '- [ ] Bug fix\n- [ ] New feature\n- [ ] Breaking change\n- [ ] Documentation\n' +
    '- [ ] Refactoring (no behavior change)\n- [x] Build or CI\n';
  for (const lines of HEADING_ACCEPTED) {
    await t.test(`accepts ${JSON.stringify(lines)}`, async () => {
      assert.deepEqual(await check(edit(complete, list, lines)), PASS_LOG);
    });
  }
  for (const lines of HEADING_REJECTED) {
    await t.test(`rejects ${JSON.stringify(lines)}`, async () => {
      const log = await check(edit(complete, list, lines));
      assert.deepEqual(log.error, [TYPE_OF_CHANGE]);
    });
  }
});

// A run of = or of -, indented up to three columns and followed only by spaces
// and tabs, on the line after paragraph text in the same container makes that
// text a heading, so the list after it interrupts no paragraph and may start
// at any number. A lazy line, an indented one, or one after anything but
// paragraph text is paragraph text itself. Each expectation is what GitHub's
// renderer did with the lines on their own (POST /markdown, mode gfm, on
// 2026-12-09).
const UNDERLINE_ACCEPTED = [
  'Changes\n===\n2. [x] Build or CI\n',
  'Changes\n=\n2. [x] Build or CI\n',
  'Changes\n   ===\n2. [x] Build or CI\n',
  'Changes\n=== \t\n2. [x] Build or CI\n',
  'Changes\n-\n2. [x] Build or CI\n',
  'Changes\n--\n2. [x] Build or CI\n',
  'Changes\n  -  \n2. [x] Build or CI\n',
  '> Changes\n> ===\n> 2. [x] Build or CI\n',
  '- Changes\n  ===\n  2. [x] Build or CI\n',
  '1. Changes\n   ===\n   2. [x] Build or CI\n',
  '- Changes\n     ===\n     2. [x] Build or CI\n',
  // The quote's paragraph takes the lazy line, and the list after it starts
  // outside the quote, where it interrupts nothing.
  '> Changes\n===\n2. [x] Build or CI\n',
];
const UNDERLINE_REJECTED = [
  'Changes\n    ===\n2. [x] Build or CI\n',
  'Changes\n\t===\n2. [x] Build or CI\n',
  'Changes\n= =\n2. [x] Build or CI\n',
  'Changes\n===x\n2. [x] Build or CI\n',
  '- Changes\n      ===\n  2. [x] Build or CI\n',
  '- Changes\n===\n  2. [x] Build or CI\n',
  'Changes\n===\n===\n2. [x] Build or CI\n',
  '    code\n===\n2. [x] Build or CI\n',
  '# H\n===\n2. [x] Build or CI\n',
];

test('type of change reads an underlined heading as the end of a paragraph', async (t) => {
  const complete = fixture('complete.md');
  const list =
    '- [ ] Bug fix\n- [ ] New feature\n- [ ] Breaking change\n- [ ] Documentation\n' +
    '- [ ] Refactoring (no behavior change)\n- [x] Build or CI\n';
  for (const lines of UNDERLINE_ACCEPTED) {
    await t.test(`accepts ${JSON.stringify(lines)}`, async () => {
      assert.deepEqual(await check(edit(complete, list, lines)), PASS_LOG);
    });
  }
  for (const lines of UNDERLINE_REJECTED) {
    await t.test(`rejects ${JSON.stringify(lines)}`, async () => {
      const log = await check(edit(complete, list, lines));
      assert.deepEqual(log.error, [TYPE_OF_CHANGE]);
    });
  }
});

// A line of = or of - that underlines a ticked item's first paragraph makes
// that text a heading, which GitHub draws without a box. A line that ends the
// paragraph any other way, or that does not reach it, leaves the box drawn.
// Each expectation is what GitHub's renderer did with the lines on their own
// (POST /markdown, mode gfm, on 2026-12-10).
const UNDERLINED_TICK_DROPPED = [
  '- [x] Build or CI\n  ===\n',
  '- [x] Build or CI\n  ---\n',
  '- [x] Build or CI\n  -\n',
  '- [x] Build or CI\n  =\n',
  '- [x] Build or CI\n  --\n',
  '- [x] Build or CI\n     ===\n',
  '- [x] Build or CI\n  more\n  ===\n',
  '- [x] Build or CI\nmore\n  ===\n',
  '1. [x] Build or CI\n   ===\n',
  '- - [x] Build or CI\n    ===\n',
  '> - [x] Build or CI\n>   ===\n',
  '- [ ] Bug fix\n- [x] Build or CI\n  ===\n',
];
const UNDERLINED_TICK_KEPT = [
  '- [x] Build or CI\n---\n',
  '- [x] Build or CI\n===\n',
  '- [x] Build or CI\nmore\n===\n',
  '- [x] Build or CI\n\n  ===\n',
  '- [x] Build or CI\n      ===\n',
  '- [x] Build or CI\n  ===x\n',
  '- [x] Build or CI\n  - - -\n',
  '- [x] Build or CI\n  > ===\n',
  '> - [x] Build or CI\n===\n',
  '- [x] Bug fix\n- [x] Build or CI\n  ===\n',
];

test('type of change drops a box whose text is underlined as a heading', async (t) => {
  const complete = fixture('complete.md');
  const list =
    '- [ ] Bug fix\n- [ ] New feature\n- [ ] Breaking change\n- [ ] Documentation\n' +
    '- [ ] Refactoring (no behavior change)\n- [x] Build or CI\n';
  for (const lines of UNDERLINED_TICK_DROPPED) {
    await t.test(`rejects ${JSON.stringify(lines)}`, async () => {
      const log = await check(edit(complete, list, lines));
      assert.deepEqual(log.error, [TYPE_OF_CHANGE]);
    });
  }
  for (const lines of UNDERLINED_TICK_KEPT) {
    await t.test(`accepts ${JSON.stringify(lines)}`, async () => {
      assert.deepEqual(await check(edit(complete, list, lines)), PASS_LOG);
    });
  }
});

// A box counts once its paragraph ends, and the next section's heading, the
// end of the description, or a line that leaves the box's quote each end it.
test('type of change counts a box whose paragraph the section or its quote ends', async (t) => {
  const complete = fixture('complete.md');
  const section =
    '## Type of change\n<!-- Tick every box that applies. -->\n- [ ] Bug fix\n- [ ] New feature\n' +
    '- [ ] Breaking change\n- [ ] Documentation\n- [ ] Refactoring (no behavior change)\n' +
    '- [x] Build or CI\n\n';
  const rest = edit(complete, section, '');
  for (const lines of ['- [x] Build or CI', '> - [x] Build or CI']) {
    await t.test(`accepts ${JSON.stringify(lines)} right before the next heading`, async () => {
      const body = edit(complete, '- [x] Build or CI\n\n## Area', `${lines}\n## Area`);
      assert.deepEqual(await check(body), PASS_LOG);
    });
    await t.test(`accepts ${JSON.stringify(lines)} at the end of the description`, async () => {
      assert.deepEqual(await check(`${rest}\n## Type of change\n${lines}`), PASS_LOG);
    });
  }
  await t.test('accepts a box in a quote that the next line leaves', async () => {
    const body = edit(complete, '- [x] Build or CI\n', '> - [x] Build or CI\n- [ ] Other\n');
    assert.deepEqual(await check(body), PASS_LOG);
  });
});

// A line of = or of - under a paragraph made only of link reference
// definitions has no text to underline, so it is paragraph text itself, and
// an ordered list after it that does not start at 1 continues that text. A
// line that is not a whole definition is text the line underlines. Each
// expectation is what GitHub's renderer did with the lines on their own
// (POST /markdown, mode gfm, on 2026-12-10).
const DEFINITION_REJECTED = [
  '[ref]: /url\n===\n2. [x] Build or CI\n',
  '[ref]: /url\n---\n2. [x] Build or CI\n',
  '[ref]: /url\n-\n2. [x] Build or CI\n',
  '[ref]: /url\n   ===\n2. [x] Build or CI\n',
  '[ref]: /url\n    ===\n2. [x] Build or CI\n',
  '[ref]: /url\n2. [x] Build or CI\n',
  '   [ref]: /url\n===\n2. [x] Build or CI\n',
  '[ref]: /url\n[other]: /x\n===\n2. [x] Build or CI\n',
  '[ref]:/url\n===\n2. [x] Build or CI\n',
  '[ref]: <url>\n===\n2. [x] Build or CI\n',
  '[ref]: <>\n===\n2. [x] Build or CI\n',
  '[ref]: <u\\>rl>\n===\n2. [x] Build or CI\n',
  '[ref]: /u(r)l\n===\n2. [x] Build or CI\n',
  '[ref]: /u(rl\n===\n2. [x] Build or CI\n',
  '[ref]: /u\\)rl\n===\n2. [x] Build or CI\n',
  '[ref]: /url"title"\n===\n2. [x] Build or CI\n',
  '[ref]: /url "title"\n===\n2. [x] Build or CI\n',
  "[ref]: /url 'title'\n===\n2. [x] Build or CI\n",
  '[ref]: /url (title)\n===\n2. [x] Build or CI\n',
  '[ref]: /url\t"title"\n===\n2. [x] Build or CI\n',
  '[ref]: <url> "title"\n===\n2. [x] Build or CI\n',
  '[ref]: /url ""\n===\n2. [x] Build or CI\n',
  '[ref]: /url "title"   \n===\n2. [x] Build or CI\n',
  '[ref]: /url "ti\\"tle"\n===\n2. [x] Build or CI\n',
  '[ref]: /url "ti\\"\n===\n2. [x] Build or CI\n',
  '[ref]: /url (ti\\(tle)\n===\n2. [x] Build or CI\n',
  '[r\\]f]: /url\n===\n2. [x] Build or CI\n',
  '[r\\[f]: /url\n===\n2. [x] Build or CI\n',
  '- [ref]: /url\n  ===\n  2. [x] Build or CI\n',
  '> [ref]: /url\n> ===\n> 2. [x] Build or CI\n',
];
const DEFINITION_ACCEPTED = [
  '[ref]: /url\nChanges\n===\n2. [x] Build or CI\n',
  'Changes\n[ref]: /url\n===\n2. [x] Build or CI\n',
  '[ref]: /url\n===\n===\n2. [x] Build or CI\n',
  '[ref]: /url\n===\n- [x] Build or CI\n',
  '[ref]: /url\n- [x] Build or CI\n',
  '[ref]: /url\n***\n2. [x] Build or CI\n',
  '[ref]: /url\n- - -\n2. [x] Build or CI\n',
  '[ref] : /url\n===\n2. [x] Build or CI\n',
  '[ref]; /url\n===\n2. [x] Build or CI\n',
  '[]: /url\n===\n2. [x] Build or CI\n',
  '[ \t]: /url\n===\n2. [x] Build or CI\n',
  '\\[ref]: /url\n===\n2. [x] Build or CI\n',
  '[a[b]]: /url\n===\n2. [x] Build or CI\n',
  '[a[b]: /url\n===\n2. [x] Build or CI\n',
  '[^1]: /url\n===\n2. [x] Build or CI\n',
  '[ref]:\n===\n2. [x] Build or CI\n',
  '[ref]: <url\n===\n2. [x] Build or CI\n',
  '[ref]: <u<rl>\n===\n2. [x] Build or CI\n',
  '[ref]: <url>x\n===\n2. [x] Build or CI\n',
  '[ref]: /u)rl\n===\n2. [x] Build or CI\n',
  '[ref]: /u(r))l\n===\n2. [x] Build or CI\n',
  '[ref]: /u\\ rl\n===\n2. [x] Build or CI\n',
  '[ref]: <url>"title"\n===\n2. [x] Build or CI\n',
  '[ref]: /url title\n===\n2. [x] Build or CI\n',
  '[ref]: /url "\n===\n2. [x] Build or CI\n',
  '[ref]: /url "title" x\n===\n2. [x] Build or CI\n',
  '[ref]: /url "title\n===\n2. [x] Build or CI\n',
  "[ref]: /url 'ti'tle'\n===\n2. [x] Build or CI\n",
  '[ref]: /url (ti(tle)\n===\n2. [x] Build or CI\n',
  '[ref]: /url (ti)tle)\n===\n2. [x] Build or CI\n',
  '[ref]: /url *title*\n===\n2. [x] Build or CI\n',
];

test('type of change reads link reference definitions as no text to underline', async (t) => {
  const complete = fixture('complete.md');
  const list =
    '- [ ] Bug fix\n- [ ] New feature\n- [ ] Breaking change\n- [ ] Documentation\n' +
    '- [ ] Refactoring (no behavior change)\n- [x] Build or CI\n';
  for (const lines of DEFINITION_REJECTED) {
    await t.test(`rejects ${JSON.stringify(lines)}`, async () => {
      const log = await check(edit(complete, list, lines));
      assert.deepEqual(log.error, [TYPE_OF_CHANGE]);
    });
  }
  for (const lines of DEFINITION_ACCEPTED) {
    await t.test(`accepts ${JSON.stringify(lines)}`, async () => {
      assert.deepEqual(await check(edit(complete, list, lines)), PASS_LOG);
    });
  }
});

// A list that interrupts a paragraph, on the line after its text in the same
// container, must start with an item that is not empty, and an ordered one
// must start at 1; otherwise the line continues the paragraph. A line that a
// closed item's paragraph or a quote's paragraph would continue only lazily
// is not interrupting one, so any list may start there. Each expectation is
// what GitHub's renderer did with the lines on their own (POST /markdown,
// mode gfm, on 2026-12-09).
const INTERRUPT_ACCEPTED = [
  'Some text\n1. [x] Build or CI\n',
  'Some text\n01. [x] Build or CI\n',
  'Some text\n\n2. [x] Build or CI\n',
  'Some text\n- 2. [x] Build or CI\n',
  'Some text\n*\n  - [x] Build or CI\n',
  '1. a\n2. [x] Build or CI\n',
  '- Some text\n2. [x] Build or CI\n',
  '- a\nlazy\n2. [x] Build or CI\n',
  '> Some text\n2. [x] Build or CI\n',
  '> - a\n2. [x] Build or CI\n',
  '- > a\n  2. [x] Build or CI\n',
  // A block that is not a paragraph ends the paragraph before it, so the
  // list after it interrupts nothing.
  '    code\n2. [x] Build or CI\n',
  'Some text\n> quote\n2. [x] Build or CI\n',
  'Some text\n- > a\n2. [x] Build or CI\n',
  'Some text\n# H\n2. [x] Build or CI\n',
  'Some text\n***\n2. [x] Build or CI\n',
  'Some text\n```\nx\n```\n2. [x] Build or CI\n',
  'Some text\n<pre>x</pre>\n2. [x] Build or CI\n',
  'Some text\n- ```\n  x\n  ```\n  2. [x] Build or CI\n',
  '- a\n-\n  2. [x] Build or CI\n',
  '- # H\n  2. [x] Build or CI\n',
];
const INTERRUPT_REJECTED = [
  'Some text\n2. [x] Build or CI\n',
  'Some text\n2) [x] Build or CI\n',
  'Some text\n0. [x] Build or CI\n',
  'Some text\n2. - [x] Build or CI\n',
  '> Some text\n> 2. [x] Build or CI\n',
  '- Some text\n  2. [x] Build or CI\n',
  '- a\n  lazy\n  2. [x] Build or CI\n',
  // An empty item cannot interrupt a paragraph either, so the indented line
  // after it continues the paragraph; after "-" the text is a heading.
  'Some text\n*\n    - [x] Build or CI\n',
  'Some text\n1.\n    - [x] Build or CI\n',
  'Some text\n-\n    - [x] Build or CI\n',
];

test('type of change applies the rules for a list that interrupts a paragraph', async (t) => {
  const complete = fixture('complete.md');
  const list =
    '- [ ] Bug fix\n- [ ] New feature\n- [ ] Breaking change\n- [ ] Documentation\n' +
    '- [ ] Refactoring (no behavior change)\n- [x] Build or CI\n';
  for (const lines of INTERRUPT_ACCEPTED) {
    await t.test(`accepts ${JSON.stringify(lines)}`, async () => {
      assert.deepEqual(await check(edit(complete, list, lines)), PASS_LOG);
    });
  }
  for (const lines of INTERRUPT_REJECTED) {
    await t.test(`rejects ${JSON.stringify(lines)}`, async () => {
      const log = await check(edit(complete, list, lines));
      assert.deepEqual(log.error, [TYPE_OF_CHANGE]);
    });
  }
});

// A ticked box inside an HTML block is HTML, not a task: GitHub renders the
// raw text. A line opens an HTML block where a list item could start, or as
// an item's text, in one of CommonMark's seven ways, as cmark-gfm reads them:
// <pre, <script, <style or <textarea, in any case, up to a line holding
// </pre>, </script>, </style> or </textarea>; <!-- up to -->; <? up to ?>;
// <! and an uppercase letter up to >; <![CDATA[, in any case, up to ]]>; a
// block tag such as <div>, <details> or </div> up to a blank line; and a line
// that is one complete tag and nothing else, up to a blank line. The last
// kind cannot interrupt a paragraph. The block ends early when its item or
// quote does. Each expectation is what GitHub's renderer did with the lines
// on their own (POST /markdown, mode gfm, on 2026-12-09). Each block that
// an end string ends is closed within its lines: left open, it would run to
// the end of the description and hide Testing as well.
const HTML_REJECTED = [
  '<pre>\n- [x] Build or CI\n</pre>\n',
  '<PRE>\n- [x] Build or CI\n</PRE>\n',
  '<pre class="x">\n- [x] Build or CI\n</pre>\n',
  '<pre\n- [x] Build or CI\n</pre>\n',
  '<pre\t>\n- [x] Build or CI\n</pre>\n',
  '<script>\n- [x] Build or CI\n</script>\n',
  '<style>\n- [x] Build or CI\n</style>\n',
  '<textarea>\n\n- [x] Build or CI\n</textarea>\n',
  '<pre>\nx\n\n- [x] Build or CI\n</pre>\n',
  '<pre>\n- [x] Build or CI\n</pre >\n- [x] Build or CI\n</pre>\n',
  '<?php\n- [x] Build or CI\n?>\n',
  '<?php\n- [x] Build or CI\n? >\n- [x] Build or CI\n?>\n',
  '<!DOCTYPE html\n- [x] Build or CI\n>\n',
  '<![CDATA[\n- [x] Build or CI\n]]>\n',
  '<![cdata[\n- [x] Build or CI\n]]>\n',
  '<div>\n- [x] Build or CI\n</div>\n',
  '<DIV>\n- [x] Build or CI\n',
  '<div\n- [x] Build or CI\n',
  '<div class="a"\n- [x] Build or CI\n',
  '<div\t>\n- [x] Build or CI\n',
  '<div/>\n- [x] Build or CI\n',
  '</div>\n- [x] Build or CI\n',
  '   <div>\n- [x] Build or CI\n',
  '<div>\n  - [x] Build or CI\n',
  '<details>\n<summary>Changes</summary>\n- [x] Build or CI\n</details>\n',
  '<details open>\n- [x] Build or CI\n',
  '<summary>Changes</summary>\n- [x] Build or CI\n',
  '<hr />\n- [x] Build or CI\n',
  '<td>\n- [x] Build or CI\n',
  '<h1>\n- [x] Build or CI\n',
  'Some text\n<div>\n- [x] Build or CI\n',
  'Some text\n<pre>\n- [x] Build or CI\n</pre>\n',
  'Some text\n<textarea>\n- [x] Build or CI\n</textarea>\n',
  'Some text\n<source>\n- [x] Build or CI\n',
  // A line that is one complete tag.
  '<img src="x.png">\n- [x] Build or CI\n',
  '<img src="x.png" />\n- [x] Build or CI\n',
  '<img src="x.png">\t \n- [x] Build or CI\n',
  '<IMG SRC="x">\n- [x] Build or CI\n',
  "<a href='x' title=y data-x>\n- [x] Build or CI\n",
  '<img a = "b">\n- [x] Build or CI\n',
  '<img a />\n- [x] Build or CI\n',
  '<img/>\n- [x] Build or CI\n',
  '<img src="">\n- [x] Build or CI\n',
  '<img\tsrc="x">\n- [x] Build or CI\n',
  '<img _a:b.c-d>\n- [x] Build or CI\n',
  "<img a='b\"c'>\n- [x] Build or CI\n",
  '<a>\n- [x] Build or CI\n',
  '<x-1>\n- [x] Build or CI\n',
  '<divx>\n- [x] Build or CI\n',
  '<del>\n- [x] Build or CI\n',
  '<scripts>\n- [x] Build or CI\n',
  '<pre/>\n- [x] Build or CI\n',
  '</span>\n- [x] Build or CI\n',
  '</a >\n- [x] Build or CI\n',
  '- a\n<img src="x">\n- [x] Build or CI\n',
  '> text\n<custom-x>\n- [x] Build or CI\n',
  // Inside a list item or a quote.
  '- <pre>\n  - [x] Build or CI\n  </pre>\n',
  '- a\n  <div>\n  - [x] Build or CI\n',
  '- a\n\n  <img src="x">\n  - [x] Build or CI\n',
  '> <pre>\n> - [x] Build or CI\n> </pre>\n',
  '> <div>\n> - [x] Build or CI\n',
];
const HTML_ACCEPTED = [
  // The block ends on the line holding its end, the first line included.
  '<pre>x</pre>\n- [x] Build or CI\n',
  '<pre>\nx\n</pre>\n- [x] Build or CI\n',
  '<pre>\n- [x] Build or CI\nx </PRE> y\n- [x] Build or CI\n',
  '<style>\n- [x] Build or CI\n</pre>\n- [x] Build or CI\n',
  '<textarea>\n- [x] Build or CI\n</textarea>\n- [x] Build or CI\n',
  '<?php ?>\n- [x] Build or CI\n',
  '<!DOCTYPE html>\n- [x] Build or CI\n',
  '<![CDATA[x]]>\n- [x] Build or CI\n',
  // A blank line ends a block tag's block and a lone tag's.
  '<div>\n\n- [x] Build or CI\n\n</div>\n',
  '<div>\n  \n- [x] Build or CI\n',
  '<details>\n<summary>Changes</summary>\n\n- [x] Build or CI\n\n</details>\n',
  '<a href="x">\n\n- [x] Build or CI\n',
  // <pre/> is not <pre followed by a space or >, so it is a lone tag, which a
  // blank line ends.
  '<pre/>\n\n- [x] Build or CI\n',
  // Not an HTML block: a lowercase letter after <!, a tag that is not
  // complete or has text after it, or a lone tag after paragraph text.
  '<!doctype html\n- [x] Build or CI\n>\n',
  '<!x\n- [x] Build or CI\n>\n',
  '<span\n- [x] Build or CI\n',
  '<img src="x"\n- [x] Build or CI\n',
  '<img src="x.png"> text\n- [x] Build or CI\n',
  '<img src="a" alt="b>\n- [x] Build or CI\n',
  '<img src=a=b>\n- [x] Build or CI\n',
  '<img a=b\'c>\n- [x] Build or CI\n',
  '<img a=`b`>\n- [x] Build or CI\n',
  '<img a=>\n- [x] Build or CI\n',
  '<img a\n- [x] Build or CI\n',
  '<img / >\n- [x] Build or CI\n',
  '<img a="b"c="d">\n- [x] Build or CI\n',
  '</img a>\n- [x] Build or CI\n',
  '</ a>\n- [x] Build or CI\n',
  '<1x>\n- [x] Build or CI\n',
  '<my:tag>\n- [x] Build or CI\n',
  '<div:x>\n- [x] Build or CI\n',
  '    <div>\n- [x] Build or CI\n',
  'Some text\n<img src="x.png">\n- [x] Build or CI\n',
  'Some text\n<search>\n- [x] Build or CI\n',
  '> a\n> <img src="x">\n> - [x] Build or CI\n',
  // The block ends with its item or quote.
  '- <pre>\n- [x] Build or CI\n',
  '- <div>\n- [x] Build or CI\n',
  '- <div>\nfoo\n- [x] Build or CI\n',
  '> <pre>\n- [x] Build or CI\n',
  '> <div>\n\n> - [x] Build or CI\n',
];

test('type of change ignores a ticked box inside an HTML block', async (t) => {
  const complete = fixture('complete.md');
  const list =
    '- [ ] Bug fix\n- [ ] New feature\n- [ ] Breaking change\n- [ ] Documentation\n' +
    '- [ ] Refactoring (no behavior change)\n- [x] Build or CI\n';
  for (const lines of HTML_REJECTED) {
    await t.test(`rejects ${JSON.stringify(lines)}`, async () => {
      const log = await check(edit(complete, list, lines));
      assert.deepEqual(log.error, [TYPE_OF_CHANGE]);
    });
  }
  for (const lines of HTML_ACCEPTED) {
    await t.test(`accepts ${JSON.stringify(lines)}`, async () => {
      assert.deepEqual(await check(edit(complete, list, lines)), PASS_LOG);
    });
  }
});

test('trivial fix ignores a ticked box inside an HTML block', async (t) => {
  // The box follows the Related: line, which a block tag or <pre> may
  // interrupt; the fixture's text after "Trivial fix" stays on the box's line,
  // after the </pre> that ends the block there.
  const trivial = fixture('trivial-fix.md');
  for (const lines of ['<pre>\n- [x] Trivial fix</pre>', '<div>\n- [x] Trivial fix']) {
    await t.test(`rejects ${JSON.stringify(lines)}`, async () => {
      const log = await check(edit(trivial, '- [x] Trivial fix', lines));
      assert.deepEqual(log.error, [LINKED_ISSUE]);
    });
  }
});

// A ticked box inside a fenced code block is code, not a task: GitHub renders
// no box for it, at the top level or inside a list item. A fence opens with
// three or more backticks or tildes, indented no more than a list item could
// be at that point, with no other backtick later on a backtick fence's
// line, and closes at a line of at least as many of the same
// character, indented up to three columns past its container, with only
// spaces after. A fence inside a list item ends when the item does. Each
// expectation is what GitHub's renderer did with the lines on their own (POST
// /markdown, mode gfm, on 2026-12-04).
const FENCE_REJECTED = [
  '- Code changes\n    ~~~text\n    - [x] Build or CI\n    ~~~\n',
  '```\n- [x] Build or CI\n```\n',
  '~~~\n- [x] Build or CI\n~~~\n',
  '````\n```\n- [x] Build or CI\n````\n',
  '```\n~~~\n- [x] Build or CI\n```\n',
  '```\n```x\n- [x] Build or CI\n```\n',
  '```\n    ```\n- [x] Build or CI\n```\n',
  '   ```\n- [x] Build or CI\n```\n',
  '- ```\n  - [x] Build or CI\n  ```\n',
  '- Code\n  - CI\n```\nx\n```\n    - [x] Build or CI\n',
  '- - ```\n    - [x] Build or CI\n    ```\n',
  '~~~a`b\n- [x] Build or CI\n~~~\n',
  '```text\n- [x] Build or CI\n```\n',
];
const FENCE_ACCEPTED = [
  '```\nexample\n```\n- [x] Build or CI\n',
  '```\nexample\n`````\n- [x] Build or CI\n',
  '```\nexample\n   ```\n- [x] Build or CI\n',
  '```\nexample\n```   \n- [x] Build or CI\n',
  '``\n- [x] Build or CI\n',
  '    ```\n- [x] Build or CI\n',
  '- Code changes\n    ~~~\n    example\n    ~~~\n    - [x] Build or CI\n',
  '- Code\n  ```\n- [x] Build or CI\n',
  '- ```\n  x\n  ```\n  - [x] Build or CI\n',
  '- ```\n- [x] Build or CI\n',
  // A backtick fence's opening line holds no other backtick; with one, the
  // line is inline code and opens nothing.
  '```Build or CI```\n- [x] Build or CI\n',
  '```example`literal\n- [x] Build or CI\n',
  '- ```a`b\n  - [x] Build or CI\n',
];

test('type of change ignores a ticked box inside fenced code', async (t) => {
  const complete = fixture('complete.md');
  const list =
    '- [ ] Bug fix\n- [ ] New feature\n- [ ] Breaking change\n- [ ] Documentation\n' +
    '- [ ] Refactoring (no behavior change)\n- [x] Build or CI\n';
  for (const lines of FENCE_REJECTED) {
    await t.test(`rejects ${JSON.stringify(lines)}`, async () => {
      const log = await check(edit(complete, list, lines));
      assert.deepEqual(log.error, [TYPE_OF_CHANGE]);
    });
  }
  for (const lines of FENCE_ACCEPTED) {
    await t.test(`accepts ${JSON.stringify(lines)}`, async () => {
      assert.deepEqual(await check(edit(complete, list, lines)), PASS_LOG);
    });
  }
  // A fence left open runs to the end of the description, so the headings
  // after it are code as well and Testing is missing too, as GitHub rendered
  // the whole description on 2026-12-06.
  await t.test('rejects a fence left open, and every section after it', async () => {
    const log = await check(edit(complete, list, '```\n- [x] Build or CI\n'));
    assert.deepEqual(log.error, [TYPE_OF_CHANGE, TESTING]);
  });
});

test('trivial fix ignores a ticked box inside fenced code', async (t) => {
  const trivial = fixture('trivial-fix.md');
  // The rest of the fixture's line follows the replaced text. A closing fence
  // takes nothing after it, so the backtick fence ends with a line break and
  // closes before that text; without it the fence would stay open to the end.
  for (const lines of ['- Exemption\n    ~~~text\n    - [x] Trivial fix\n    ~~~', '```\n- [x] Trivial fix\n```\n']) {
    await t.test(`rejects ${JSON.stringify(lines)}`, async () => {
      const log = await check(edit(trivial, '- [x] Trivial fix', lines));
      assert.deepEqual(log.error, [LINKED_ISSUE]);
    });
  }
});

test('trivial fix counts a ticked box nested in a list', async (t) => {
  // The list starts right after the Related: line, which a list may interrupt.
  const trivial = fixture('trivial-fix.md');
  await t.test('accepts the box nested four columns under a list item', async () => {
    assert.deepEqual(await check(edit(trivial, '- [x] Trivial fix', '- Exemption\n    - [x] Trivial fix')), PASS_LOG);
  });
  await t.test('accepts the box nested on the same line as its parent', async () => {
    assert.deepEqual(await check(edit(trivial, '- [x] Trivial fix', '- - [x] Trivial fix')), PASS_LOG);
  });
  await t.test('rejects the box six columns under a list item', async () => {
    const log = await check(edit(trivial, '- [x] Trivial fix', '- Exemption\n      - [x] Trivial fix'));
    assert.deepEqual(log.error, [LINKED_ISSUE]);
  });
});

test('N/A as the issue fails linked issue only', async () => {
  const log = await check(fixture('na-issue.md'));
  assert.deepEqual(log.error, [LINKED_ISSUE]);
  assert.deepEqual(log.failed, [FAILED]);
});

test('linked issue accepts the documented reference forms only', async (t) => {
  const complete = fixture('complete.md');
  // The template asks for Fixes #N or Closes #N, the keywords GitHub uses to
  // close an issue when the pull request merges; GitHub's other closing
  // keywords count too, and so does Related, each with or without a colon.
  const accepted = [
    'Fixes #612',
    'Closes #612',
    'Related: #612',
    'Related #612',
    'fixes: #612',
    'RELATED:#612',
    'Close #612',
    'closed: #612',
    'Fix #612',
    'FIXED #612',
    'Resolve #612',
    'resolves: #612',
    'Resolved\t#612',
    'Fixes dsx-ai-factory/topograph#612',
    'Closes: https://github.com/dsx-ai-factory/topograph/issues/612',
    'Fixes: dsx-ai-factory/topograph#612',
    'Fixes: https://github.com/dsx-ai-factory/topograph/issues/612',
  ];
  const rejected = [
    'Fixes: 612',
    'Fixes 612',
    'Fixes: #612abc',
    'Fixes: other-org/topograph#612',
    'Fixes: https://github.com/other-org/topograph/issues/612',
    'Fixes: https://github.com/dsx-ai-factory/topograph/pull/612',
    // A keyword runs into the reference with neither a colon nor a space.
    'Fixes#612',
    // Only GitHub's closing keywords and Related count.
    'Fixing #612',
    'Refs #612',
    'Closing: #612',
    // The keyword has to start the line.
    'see Fixes: #12',
    'see Closes #12',
  ];
  for (const line of accepted) {
    await t.test(`accepts ${line}`, async () => {
      assert.deepEqual(await check(edit(complete, 'Fixes: #612', line)), PASS_LOG);
    });
  }
  // The template puts Fixes: on the section's first line and Related: on the
  // second. Partial work leaves Fixes: empty and fills in Related:, so a
  // reference on any line of the section counts, not only on the first.
  await t.test('accepts Related: #612 under an empty Fixes:', async () => {
    const body = edit(edit(complete, 'Fixes: #612 <!--', 'Fixes: <!--'), 'Related: <!--', 'Related: #612 <!--');
    assert.match(body, /^Fixes: <!--[^\n]*-->\nRelated: #612 <!--/m);
    assert.deepEqual(await check(body), PASS_LOG);
  });
  for (const line of rejected) {
    await t.test(`rejects ${line}`, async () => {
      const log = await check(edit(complete, 'Fixes: #612', line));
      assert.deepEqual(log.error, [LINKED_ISSUE]);
    });
  }
});

// The template as it is on main, filled in the way its comments ask: the
// issue number after Fixes, which closes the issue when the pull request
// merges. If the template changes its Linked issue lines, edit() fails here
// rather than the test passing on a body nobody would write.
test('template filled in as its comments ask passes', async () => {
  let body = readFileSync(TEMPLATE, 'utf8');
  body = edit(body, '## Summary\n', '## Summary\nAdds a check.\n');
  body = edit(body, 'Fixes <!-- #123 -->', 'Fixes #612');
  body = edit(body, '- [ ] Build or CI', '- [x] Build or CI');
  body = edit(body, '## Testing\n', '## Testing\nRan the tests.\n');
  assert.deepEqual(await check(body), PASS_LOG);
  assert.deepEqual((await check(edit(body, 'Fixes #612', 'Closes #612'))).error, []);
  assert.deepEqual((await check(edit(body, 'Fixes #612', 'Fixes'))).error, [LINKED_ISSUE]);
});

test('null body fails all four rules', async () => {
  // GitHub sends `body: null` for an empty description, and the runner turns
  // a null expression into an empty string, so BODY arrives as ''. A step
  // whose env: block lost BODY would leave it unset; both must fail cleanly.
  for (const env of [{ BODY: '' }, {}]) {
    const log = await check(null, { env });
    assert.deepEqual(log.error, ALL_FOUR, `env ${JSON.stringify(env)}`);
    assert.deepEqual(log.failed, [FAILED], `env ${JSON.stringify(env)}`);
  }
});

test('old template fails with all four messages', async () => {
  // A body pasted from the two-section template that preceded this one, with
  // an issue line and ticked boxes outside the sections the rules read.
  const body = fixture('old-template.md');
  assert.match(body, /^Fixes: #612$/m);
  assert.match(body, /^- \[x\] /m);
  const log = await check(body);
  assert.deepEqual(log.error, ALL_FOUR);
  assert.deepEqual(log.failed, [FAILED]);
});

test('heading match is case and whitespace tolerant', async () => {
  let body = fixture('complete.md');
  body = edit(body, '## Summary\n', '## summary\n');
  body = edit(body, '## Linked issue\n', '## Linked issue  \n');
  body = edit(body, '## Type of change\n', '##   TYPE OF CHANGE\t\n');
  body = edit(body, '## Testing\n', '## testing \n');
  assert.deepEqual(await check(body), PASS_LOG);
});

test('sections are read by heading', async (t) => {
  const complete = fixture('complete.md');
  const template = readFileSync(TEMPLATE, 'utf8');
  const everyPart = 'A summary.\nFixes: #612\n- [x] Bug fix\nRan the tests.\n';

  await t.test('a section with another name is ignored', async () => {
    assert.deepEqual(await check(`${complete}\n## Notes\nAnything.\n`), PASS_LOG);
    const log = await check(`${template}\n## Notes\n${everyPart}`);
    assert.deepEqual(log.error, ALL_FOUR);
  });

  await t.test('sections in another order are still found', async () => {
    const reversed = complete.split(/^(?=## )/m).reverse().join('');
    assert.match(reversed, /^## Checklist\n[\s\S]*\n## Testing\n[\s\S]*\n## Type of change\n[\s\S]*\n## Summary\n/);
    assert.deepEqual(await check(reversed), PASS_LOG);
  });

  await t.test('a repeated heading adds to the same section', async () => {
    // A second, empty Testing section keeps what the first one holds, and a
    // second, filled one counts when the first is empty.
    assert.deepEqual(await check(`${complete}\n## Testing\n`), PASS_LOG);
    const log = await check(`${template}\n## Testing\nRan the tests.\n`);
    assert.deepEqual(log.error, [SUMMARY, LINKED_ISSUE, TYPE_OF_CHANGE]);
  });

  await t.test('text before the first heading belongs to no section', async () => {
    const log = await check(`${everyPart}\n${template}`);
    assert.deepEqual(log.error, ALL_FOUR);
  });

  await t.test('a ### subheading is text in its section', async () => {
    const body = edit(
      complete,
      '<!-- What this PR changes and why, in a few sentences a reviewer can follow without opening the diff. -->\n',
      '### Why\n',
    );
    assert.deepEqual(await check(body), PASS_LOG);
  });
});

// A "## " line inside a fenced code block is code, not a heading, so it
// neither starts a section nor fills one. A fence that a list item holds ends
// at the first line indented less than the item's text, so a heading at
// column 0 after it is a heading. A fence left open at the top level runs to
// the end of the description. Each expectation is what GitHub's renderer did
// with the whole description (POST /markdown, mode gfm, on 2026-12-06).
test('a heading inside fenced code is not a heading', async (t) => {
  const complete = fixture('complete.md');
  const summary = 'reviewer can read the change without opening the diff first.\n';
  const example = (body, lines) => edit(body, summary, `${summary}\n${lines}`);

  const hidden = [
    '```markdown\n## Type of change\n- [ ] Bug fix\n```\n',
    '~~~\n## Type of change\n- [ ] Bug fix\n~~~\n',
    '   ```\n## Type of change\n- [ ] Bug fix\n   ```\n',
    '````\n```\n## Type of change\n- [ ] Bug fix\n````\n',
  ];
  for (const lines of hidden) {
    await t.test(`an example section leaves the real one alone: ${JSON.stringify(lines)}`, async () => {
      assert.deepEqual(await check(example(complete, lines)), PASS_LOG);
    });
  }

  await t.test('an example section does not fill a missing one', async () => {
    const noTesting = edit(complete, "`node --test '.github/tests/**/*.test.mjs'` passes.\n", '');
    let log = await check(example(noTesting, '```markdown\n## Testing\nRan the tests.\n```\n'));
    assert.deepEqual(log.error, [TESTING]);
    const noIssue = edit(complete, 'Fixes: #612 <!-- #123 if this PR closes the issue -->\n', '');
    log = await check(example(noIssue, '```\n## Linked issue\nFixes: #612\n```\n'));
    assert.deepEqual(log.error, [LINKED_ISSUE]);
  });

  for (const lines of ['- Example:\n  ```\n  - [ ] Bug fix\n', '- Example:\n\n   ```\n', '    ```\n']) {
    await t.test(`a fence a list item holds, or indented code, ends at a heading: ${JSON.stringify(lines)}`, async () => {
      assert.deepEqual(await check(example(complete, lines)), PASS_LOG);
    });
  }

  await t.test('a fence left open hides every heading after it', async () => {
    const log = await check(example(complete, '```\n'));
    assert.deepEqual(log.error, [LINKED_ISSUE, TYPE_OF_CHANGE, TESTING]);
  });
});

// A "## " line inside an HTML block is HTML, not a heading. A block tag's
// block ends at a blank line, so a heading right after its last line is still
// inside it; <pre> runs to its </pre>, and left open, to the end. Each
// expectation is what GitHub's renderer did with the whole description (POST
// /markdown, mode gfm, on 2026-12-09).
test('a heading inside an HTML block is not a heading', async (t) => {
  const complete = fixture('complete.md');
  await t.test('a heading right after a block tag is inside its block', async () => {
    const log = await check(edit(complete, '## Testing\n', '<details>\n## Testing\n'));
    assert.deepEqual(log.error, [TESTING]);
  });
  await t.test('a blank line ends the block before the heading', async () => {
    assert.deepEqual(await check(edit(complete, '## Testing\n', '<div>\n\n## Testing\n')), PASS_LOG);
  });
  // The check removes HTML comments first, so only a <!-- with no --> after
  // it anywhere is left to open a block, which runs to the end.
  await t.test('a comment left open hides the box after it', async () => {
    const body =
      '## Summary\nAdds a check.\n\n## Linked issue\nFixes #612\n\n## Testing\nRan the tests.\n\n' +
      '## Type of change\n<!--\n- [x] Build or CI\n';
    assert.deepEqual((await check(body)).error, [TYPE_OF_CHANGE]);
    assert.deepEqual(await check(body.replace('<!--\n', '')), PASS_LOG);
  });
  await t.test('a <pre> left open hides every heading after it', async () => {
    const log = await check(edit(complete, '- [x] Build or CI\n', '<pre>\n- [x] Build or CI\n'));
    assert.deepEqual(log.error, [TYPE_OF_CHANGE, TESTING]);
  });
});

// A section heading is ## then a space or a tab, after up to three spaces,
// and GitHub drops a closing run of # that a space or a tab precedes. Four
// spaces or a tab before it make indented code. A heading indented as far as
// the text of an open list item is inside that item, not a section, and so is
// one inside a fence that the item holds. Each expectation is what GitHub's
// renderer did with the whole description (POST /markdown, mode gfm, on
// 2026-12-15).
test('a section heading may be indented or closed with #', async (t) => {
  const complete = fixture('complete.md');
  const passing = [
    ['closing hashes', '## Summary\n', '## Summary ##\n'],
    ['closing hashes then spaces', '## Linked issue\n', '## Linked issue ###  \n'],
    ['one space before', '## Summary\n', ' ## Summary\n'],
    ['three spaces before', '## Summary\n', '   ## Summary\n'],
    ['both', '## Linked issue\n', '  ## Linked issue #\n'],
    // The Area list's last item stays open across the blank line before
    // Testing, with its text at column 2.
    ['less indented than an open item', '## Testing\n', ' ## Testing\n'],
    ['less indented than an item whose text starts at column 4', '## Testing\n', '1.  Note.\n   ## Testing\n'],
  ];
  for (const [name, from, to] of passing) {
    await t.test(`a heading counts with ${name}: ${JSON.stringify(to)}`, async () => {
      assert.deepEqual(await check(edit(complete, from, to)), PASS_LOG);
    });
  }

  const failing = [
    ['hashes with no space before them are text', '## Summary\n', '## Summary##\n', [SUMMARY]],
    ['four spaces make indented code', '## Summary\n', '    ## Summary\n', [SUMMARY]],
    ['a tab makes indented code', '## Summary\n', '\t## Summary\n', [SUMMARY]],
    ['indented as far as an open item is in the item', '## Testing\n', '  ## Testing\n', [TESTING]],
    [
      'inside a fence an item holds is code',
      '## Testing\n',
      '- Example:\n  ```\n  ## Testing\n  Ran the tests.\n  ```\n',
      [TESTING],
    ],
  ];
  for (const [name, from, to, errors] of failing) {
    await t.test(`a heading ${name}: ${JSON.stringify(to)}`, async () => {
      assert.deepEqual((await check(edit(complete, from, to))).error, errors);
    });
  }
});

test('crlf body behaves like lf', async () => {
  const crlf = fixture('crlf-complete.md');
  // Guard the fixture itself: if git or an editor rewrote it to LF, this test
  // would compare LF with LF and prove nothing.
  assert.ok(crlf.includes('\r\n'), 'crlf-complete.md has no CRLF line ending');
  assert.doesNotMatch(crlf, /[^\r]\n|^\n/, 'crlf-complete.md has a bare LF line ending');
  assert.equal(crlf.replaceAll('\r\n', '\n'), fixture('complete.md'));
  assert.deepEqual(await check(crlf), PASS_LOG);

  const template = readFileSync(TEMPLATE, 'utf8').replaceAll('\n', '\r\n');
  const log = await check(template);
  assert.deepEqual(log.error, ALL_FOUR);
  assert.deepEqual(log.failed, [FAILED]);
});

test('adversarial heading line finishes fast', { timeout: 5000 }, async () => {
  // Each line after Summary is "##", 20000 spaces and a short tail. The
  // second and third tails put a character that \s matches and . does not
  // (U+2028, a bare \r) between two letters, so a heading pattern whose
  // quantifiers can share the spaces, such as /^##\s+(.+?)\s*$/, tries every
  // way to split them before it fails. The first tail starts with U+2028,
  // which that pattern's \s+ takes along with the spaces, so it matches at
  // once.
  const spaces = ' '.repeat(20000);
  const body = `## Summary\nx\n##${spaces}\u2028a b\n##${spaces}a\u2028b\n##${spaces}a\rb\n`;

  const { ms, log, calls } = await checkWithDeadline(body, 1000);

  assert.ok(ms < 1000, `the check took ${ms} ms`);
  assert.deepEqual(calls, []);
  assert.deepEqual(log.error, [LINKED_ISSUE, TYPE_OF_CHANGE, TESTING]);
});

test('deeply nested list finishes fast', { timeout: 5000 }, async () => {
  // 200 items, each nested two columns under the one before, then 10000 lazy
  // continuation lines, which keep all 200 open. Every lazy line makes the
  // scan look for its parent among the open items, so a scan that repeats
  // work per open item, or a pattern that backtracks over the indentation,
  // shows up here. The body is about 60000 characters, inside GitHub's limit
  // for a description. It ticks no box: GitHub's renderer stops nesting
  // somewhere past 100 levels (it still rendered a box nested 100 deep, and
  // none nested 199 deep, on 2026-12-04), which the scan does not model.
  const nested = Array.from({ length: 200 }, (_, depth) => `${' '.repeat(2 * depth)}- item\n`).join('');
  const lazy = 'x\n'.repeat(10000);
  const body = `## Summary\nx\n## Type of change\n${nested}${lazy}`;

  const { ms, log, calls } = await checkWithDeadline(body, 1000);

  assert.ok(ms < 1000, `the check took ${ms} ms`);
  assert.deepEqual(calls, []);
  assert.deepEqual(log.error, [LINKED_ISSUE, TYPE_OF_CHANGE, TESTING]);
});

test('long line of nested markers finishes fast', { timeout: 5000 }, async () => {
  // 16000 list items nested in one another on one line, then 16000 lazy
  // lines that keep all of them open: about 64000 characters, close to the
  // most a description can hold. A horizontal rule check that rescans the
  // rest of the line at each marker took about 1100 ms on this body, against
  // 10 to 20 ms for the scan (measured on 2026-12-04).
  const body = `## Summary\nx\n## Type of change\n${'- '.repeat(16000)}x\n${'y\n'.repeat(16000)}`;

  const { ms, log, calls } = await checkWithDeadline(body, 500);

  assert.ok(ms < 500, `the check took ${ms} ms`);
  assert.deepEqual(calls, []);
  assert.deepEqual(log.error, [LINKED_ISSUE, TYPE_OF_CHANGE, TESTING]);
});

test('long line of nested quotes finishes fast', { timeout: 5000 }, async () => {
  // Two lines of 30000 nested quotes each, about 60000 characters; the
  // second line runs through the quotes the first one opened. A scan that
  // called itself once per quote would exhaust the stack on this body, and
  // one that rescanned the line for rules per quote would repeat 30000
  // passes over it. It ticks no box: GitHub's renderer stops nesting near 100
  // levels (it rendered a box under 98 quotes and none under 99 on
  // 2026-12-07), which the scan does not model.
  const body = `## Summary\nx\n## Type of change\n${'>'.repeat(30000)} x\n${'>'.repeat(30000)} y\n`;

  const { ms, log, calls } = await checkWithDeadline(body, 500);

  assert.ok(ms < 500, `the check took ${ms} ms`);
  assert.deepEqual(calls, []);
  assert.deepEqual(log.error, [LINKED_ISSUE, TYPE_OF_CHANGE, TESTING]);
});

test('long HTML tag line finishes fast', { timeout: 5000 }, async () => {
  // Two lines of 20000 attributes, about 80000 characters each, whose tags
  // never finish: the first has no >, the second ends in = with no value. A
  // scan that went back over the attributes before each one would take
  // quadratic time on them. Neither is a complete tag, so the box between
  // them is a list item that interrupts the first line's paragraph.
  const body =
    `## Summary\nx\n## Type of change\n<img${' a=b'.repeat(20000)}\n- [x] Build or CI\n` +
    `<img${' a '.repeat(20000)}=\n`;

  const { ms, log, calls } = await checkWithDeadline(body, 500);

  assert.ok(ms < 500, `the check took ${ms} ms`);
  assert.deepEqual(calls, []);
  assert.deepEqual(log.error, [LINKED_ISSUE, TESTING]);
});

test('injection text is data', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'pr-description-injection-'));
  try {
    const marker = join(dir, 'pwned');
    const body = fixture('injection.md').replaceAll('<marker>', marker);
    const payloads = [`$(touch ${marker})`, `\`touch ${marker}\``];
    for (const text of [...payloads, '${{ secrets.GITHUB_TOKEN }}', '::set-output name=x::y']) {
      assert.ok(body.includes(text), `injection.md does not contain ${text}`);
    }

    // Positive control: a shell that runs a payload creates the marker where
    // this test looks for it. Without it, a marker directory the test cannot
    // write to would make a script that shells out look harmless.
    for (const payload of payloads) {
      execFileSync('sh', ['-c', `true ${payload}`]);
      assert.equal(existsSync(marker), true, `sh ran ${payload} but ${marker} does not exist`);
      rmSync(marker);
    }
    assert.equal(existsSync(marker), false, `${marker} exists before the run`);

    const log = await check(body);

    assert.equal(existsSync(marker), false, `${marker} was created`);
    assert.deepEqual(log, PASS_LOG);
    assert.deepEqual(Object.values(log).flat().filter((entry) => entry.includes('::')), []);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('bot author is skipped', async () => {
  const log = await check(readFileSync(TEMPLATE, 'utf8'), { userType: 'Bot' });
  assert.deepEqual(log, {
    info: [],
    warning: [],
    error: [],
    notice: ['Skipped: pull request opened by a bot account.'],
    failed: [],
    summary: [],
  });
});

test('check is reported as "PR description"', () => {
  // main-enforced matches required checks by this name.
  assert.equal(loadWorkflow(WORKFLOW).jobs['pr-description'].name, 'PR description');
});

test('permissions are empty', () => {
  const workflow = loadWorkflow(WORKFLOW);
  assert.deepEqual(workflow.permissions, {});
  assert.deepEqual(workflow.jobs['pr-description'].permissions, {});
});

test('runs upstream on every event that changes the body or the head', () => {
  const workflow = loadWorkflow(WORKFLOW);
  assert.deepEqual(workflow.on, {
    pull_request_target: { types: ['opened', 'edited', 'reopened', 'synchronize'], branches: ['main'] },
  });
  assert.deepEqual(workflow.concurrency, {
    group: '${{ github.workflow }}-${{ github.event.pull_request.number }}',
    'cancel-in-progress': true,
  });
  assert.equal(workflow.jobs['pr-description'].if, "github.repository == 'dsx-ai-factory/topograph'");
  // The body reaches the script only through this env entry; the fixture
  // tests above set BODY directly, so this pins what the runner passes.
  assert.deepEqual(extractStep(WORKFLOW, 'pr-description', 'check').env, {
    BODY: '${{ github.event.pull_request.body }}',
  });
});
