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
