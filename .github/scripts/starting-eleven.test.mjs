import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { delimiter, dirname, join } from 'node:path';
import { test } from 'node:test';

const script = new URL('../../.qb/starting-eleven.sh', import.meta.url);

function evaluator(provenance, status = 0) {
  return `console.log(JSON.stringify({ provenance: ${JSON.stringify(provenance)}, args: process.argv.slice(2), tool: process.argv[1] }));\nprocess.exitCode = ${status};\n`;
}

function fixture(t) {
  const root = mkdtempSync(join(tmpdir(), 'starting-eleven-'));
  t.after(() => rmSync(root, { force: true, recursive: true }));
  const repo = join(root, 'repo');
  mkdirSync(join(repo, '.qb'), { recursive: true });
  const git = (...args) => execFileSync('git', args, { cwd: repo, encoding: 'utf8' }).trim();
  git('init', '-q');
  git('config', 'user.name', 'Starting Eleven fixture');
  git('config', 'user.email', 'fixture@example.invalid');
  copyFileSync(script, join(repo, '.qb', 'starting-eleven.sh'));

  function commit(message, parents, files = {}) {
    for (const [name, contents] of Object.entries(files)) writeFileSync(join(repo, '.qb', name), contents);
    git('add', '.qb');
    const tree = git('write-tree');
    return git('commit-tree', tree, '-m', message, ...parents.flatMap(sha => ['-p', sha]));
  }

  function run(head, inputs) {
    git('checkout', '--detach', '-q', head);
    const env = {
      ...process.env,
      PATH: `${dirname(process.execPath)}${delimiter}${process.env.PATH}`,
      TMPDIR: root,
    };
    for (const key of ['EVENT_NAME', 'PR_HEAD', 'MG_BASE', 'BEFORE', 'DEFAULT_BRANCH', 'RUNNER_TEMP', 'GITHUB_OUTPUT', 'GITHUB_ACTION_PATH']) {
      delete env[key];
    }
    const result = spawnSync('bash', ['.qb/starting-eleven.sh'], {
      cwd: repo, env: { ...env, ...inputs }, encoding: 'utf8', timeout: 10_000,
    });
    assert.ifError(result.error);
    assert.equal(result.signal, null);
    return result;
  }

  return { root, commit, run };
}

function assertVerdict(result, base, provenance, status = 0) {
  assert.equal(result.status, status, result.stderr);
  const verdict = JSON.parse(result.stdout);
  assert.equal(verdict.provenance, provenance);
  assert.deepEqual(verdict.args, ['.', '--eval', base, '--block']);
  return verdict.tool;
}

test('pull request uses its verified first parent and returns the base evaluator’s blocking verdict', t => {
  const { commit, run } = fixture(t);
  const common = commit('common', [], { 'ai-readiness.mjs': evaluator('common') });
  const first = commit('base advances', [common], { 'ai-readiness.mjs': evaluator('first parent', 23) });
  const second = commit('PR head', [common], { 'ai-readiness.mjs': evaluator('PR head') });
  const merge = commit('synthetic PR merge', [first, second]);

  assertVerdict(run(merge, { EVENT_NAME: 'pull_request', PR_HEAD: second }), first, 'first parent', 23);
});

test('merge group uses the verified event base, not its immediate parent or checkout', t => {
  const { commit, run } = fixture(t);
  const base = commit('event base', [], { 'ai-readiness.mjs': evaluator('event base') });
  const first = commit('queue advances', [base], { 'ai-readiness.mjs': evaluator('first parent') });
  const head = commit('queue head', [first], { 'ai-readiness.mjs': evaluator('checkout') });

  assertVerdict(run(head, { EVENT_NAME: 'merge_group', MG_BASE: base }), base, 'event base');
});

function assertRejected(result, diagnostic) {
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, diagnostic);
  // Every fixture evaluator writes an invocation record if it runs.
  assert.equal(result.stdout, '');
}

test('pull request rejects a payload head that is not the second parent', t => {
  const { commit, run } = fixture(t);
  const first = commit('base', [], { 'ai-readiness.mjs': evaluator('base') });
  const second = commit('PR head', [first], { 'ai-readiness.mjs': evaluator('PR head') });
  const head = commit('merge', [first, second]);

  assertRejected(run(head, { EVENT_NAME: 'pull_request', PR_HEAD: first }), /HEAD\^2 is .* but pull_request\.head\.sha is/);
});

test('merge group rejects an absent, unavailable, or non-ancestor event base', t => {
  const { commit, run } = fixture(t);
  const root = commit('root', [], { 'ai-readiness.mjs': evaluator('root') });
  const other = commit('other branch', [root], { 'ai-readiness.mjs': evaluator('other branch') });
  const head = commit('queue head', [root], { 'ai-readiness.mjs': evaluator('checkout') });

  assertRejected(run(head, { EVENT_NAME: 'merge_group' }), /merge_group\.base_sha is absent/);
  assertRejected(run(head, { EVENT_NAME: 'merge_group', MG_BASE: '1'.repeat(root.length) }), /merge_group\.base_sha .* cannot be fetched/);
  assertRejected(run(head, { EVENT_NAME: 'merge_group', MG_BASE: other }), /merge_group\.base_sha .* is not an ancestor of HEAD/);
});

test('a principles-only base cannot borrow the checkout evaluator', t => {
  const { commit, run } = fixture(t);
  const base = commit('principles only', [], { 'principles.json': '{}' });
  const head = commit('checkout adds its own evaluator', [base], { 'ai-readiness.mjs': evaluator('checkout') });

  assertRejected(run(head, { EVENT_NAME: 'merge_group', MG_BASE: base }), /\.qb\/principles\.json is on the base branch without \.qb\/ai-readiness\.mjs/);
});

test('the initial-install base can use the evaluator bundled beside the script', t => {
  const { commit, run } = fixture(t);
  const base = commit('before installation', []);
  const head = commit('installation', [base], { 'ai-readiness.mjs': evaluator('bundled') });

  assertVerdict(run(head, { EVENT_NAME: 'merge_group', MG_BASE: base }), base, 'bundled');
});

for (const useRunnerTemp of [true, false]) {
  for (const status of [0, 23]) {
    test(`cleans scratch under ${useRunnerTemp ? 'RUNNER_TEMP' : 'TMPDIR'} on evaluator exit ${status}`, t => {
      const { root, commit, run } = fixture(t);
      const temp = useRunnerTemp ? join(root, 'caller temp') : root;
      if (useRunnerTemp) mkdirSync(temp);
      const sentinel = join(temp, 'keep.txt');
      writeFileSync(sentinel, 'caller-owned');
      const before = readdirSync(temp).sort();
      const base = commit('base', [], { 'ai-readiness.mjs': evaluator('base', status) });
      const head = commit('queue head', [base]);

      const result = run(head, {
        EVENT_NAME: 'merge_group', MG_BASE: base, ...(useRunnerTemp ? { RUNNER_TEMP: temp } : {}),
      });
      const tool = assertVerdict(result, base, 'base', status);
      const scratch = dirname(tool);
      assert.equal(dirname(scratch), temp, 'the evaluator ran in a private directory under the expected temp root');
      assert.equal(existsSync(scratch), false, 'the private directory was removed');
      assert.equal(readFileSync(sentinel, 'utf8'), 'caller-owned');
      assert.deepEqual(readdirSync(temp).sort(), before);
    });
  }
}
