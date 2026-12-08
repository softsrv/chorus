import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { readFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { describe, it } from 'node:test';
import { documentedPolicy, run } from './main-review-policy.mjs';

const [readme, adr] = await Promise.all([
  readFile(new URL('../../README.md', import.meta.url), 'utf8'),
  readFile(new URL('../../docs/adr/0004-ci-and-image-pipeline.md', import.meta.url), 'utf8'),
]);
const declaration = /^GitHub review policy for `main`: .+$/m.exec(readme)?.[0];

function changeApprovals(doc) {
  return doc.replace(declaration, declaration.replace(/: \d+ required/, ': 1 required'));
}

describe('documented main review policy', () => {
  it('reads the real README Review and ADR 0004 item 4', () => {
    assert.deepEqual(documentedPolicy(readme, adr), {
      approvals: 0, codeOwners: false, requiredReviewers: false,
    });
  });

  it('rejects missing, duplicated and contradictory policy lines', () => {
    assert.ok(declaration);
    assert.throws(() => documentedPolicy(readme.replace(declaration, ''), adr), /README Review/);
    assert.throws(() => documentedPolicy(readme.replace(declaration, `${declaration}\n${declaration}`), adr), /exactly one/);
    assert.throws(() => documentedPolicy(readme, adr.replace(declaration, `${declaration}\n   - ${declaration}`)), /exactly one/);
    assert.throws(() => documentedPolicy(readme.replace(declaration, `${declaration} GitHub also requires a CODEOWNER approval.`), adr), /valid GitHub review policy/);
    assert.throws(() => documentedPolicy(changeApprovals(readme), adr), /disagree/);
  });
});

const fakeToken = 'fixture-bearer-not-a-credential';
const mainRulesPath = '/repos/example/chorus/rules/branches/main?per_page=100';
const pullRequest = (overrides = {}) => ({
  type: 'pull_request', ruleset_source_type: 'Repository', ruleset_source: 'example/chorus', ruleset_id: 42,
  parameters: { required_approving_review_count: 0, require_code_owner_review: false, ...overrides },
});
const reviewer = { reviewer: { id: 1, type: 'Team' }, file_patterns: ['**'], minimum_approvals: 1 };
const deletion = { type: 'deletion', ruleset_source_type: 'Repository', ruleset_source: 'example/chorus', ruleset_id: 42 };

function jsonRules(rules) {
  return (_request, response) => {
    response.writeHead(200, { 'Content-Type': 'application/json' });
    response.end(JSON.stringify(rules));
  };
}

async function verify(t, respond, overrides) {
  const requests = [];
  const server = createServer((request, response) => {
    requests.push({ method: request.method, path: request.url, auth: request.headers.authorization });
    respond(request, response);
  });
  await new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(0, '127.0.0.1', resolve);
  });
  try {
    const log = t.mock.method(console, 'log', () => {});
    const error = t.mock.method(console, 'error', () => {});
    const exit = await run({
      repository: 'example/chorus', token: fakeToken,
      apiBase: `http://127.0.0.1:${server.address().port}`, timeoutMs: 2_000, ...overrides,
    });
    return {
      exit, requests,
      stdout: log.mock.calls.map((call) => call.arguments.join(' ')).join('\n'),
      stderr: error.mock.calls.map((call) => call.arguments.join(' ')).join('\n'),
    };
  } finally {
    await new Promise((resolve) => {
      server.close(resolve);
      server.closeAllConnections();
    });
  }
}

describe('live main rules comparison', () => {
  for (const [label, rules] of [
    ['omitted required_reviewers', [deletion, pullRequest()]],
    ['empty required_reviewers', [pullRequest({ required_reviewers: [] })]],
  ]) {
    it(`matches with ${label}`, async (t) => {
      const result = await verify(t, jsonRules(rules));
      assert.equal(result.exit, 0);
      assert.match(result.stdout, /matches GitHub branch rules/);
      assert.equal(result.stderr, '');
    });
  }

  for (const [label, rules, difference] of [
    ['approval count', [pullRequest({ required_approving_review_count: 2 })], /required_approving_review_count: expected 0, actual 2/],
    ['code-owner requirement', [pullRequest({ require_code_owner_review: true })], /require_code_owner_review: expected false, actual true/],
    ['configured reviewers', [pullRequest({ required_reviewers: [reviewer] })], /required_reviewers present: expected false, actual true/],
    ['later pull request rule', [pullRequest(), pullRequest({ required_approving_review_count: 3, require_code_owner_review: true, required_reviewers: [reviewer] })], /actual 3; require_code_owner_review: expected false, actual true; configured required_reviewers present: expected false, actual true/],
    ['empty rules', [], /expected an active pull_request rule; actual: none/],
    ['no pull request rule among other rules', [deletion], /expected an active pull_request rule; actual: none/],
  ]) {
    it(`reports drift for ${label}`, async (t) => {
      const result = await verify(t, jsonRules(rules));
      assert.equal(result.exit, 1);
      assert.match(result.stderr, /^Main review policy drift:/);
      assert.match(result.stderr, difference);
      assert.match(result.stderr, /Settings > Rules/);
      assert.equal(result.stdout, '');
    });
  }

  it('uses a coordinated docs change as the expectation rather than fixed defaults', async (t) => {
    const result = await verify(t, jsonRules([pullRequest()]), { documents: [changeApprovals(readme), changeApprovals(adr)] });
    assert.equal(result.exit, 1);
    assert.match(result.stderr, /required_approving_review_count: expected 1, actual 0/);
  });
});

function assertCannotVerify(result, diagnostic) {
  assert.equal(result.exit, 1);
  assert.equal(result.stdout, '');
  assert.match(result.stderr, /^Cannot verify main review policy:/);
  assert.match(result.stderr, diagnostic);
  assert.ok(!result.stderr.includes(fakeToken));
  assert.ok(!result.stderr.includes('RAW_FIXTURE'));
  assert.doesNotMatch(result.stderr, /Authorization:|Bearer /i);
}

describe('authenticated request and verification failures', () => {
  it('sends the bearer token in a GET for main', async (t) => {
    const result = await verify(t, jsonRules([pullRequest()]));
    assert.equal(result.exit, 0);
    assert.deepEqual(result.requests, [{ method: 'GET', path: mainRulesPath, auth: `Bearer ${fakeToken}` }]);
  });

  it('exits nonzero without a token through the direct CLI', async () => {
    const { fileURLToPath } = await import('node:url');
    const script = fileURLToPath(new URL('./main-review-policy.mjs', import.meta.url));
    const result = await new Promise((resolve) => {
      execFile(process.execPath, [script], {
        env: { ...process.env, GITHUB_TOKEN: '', GITHUB_REPOSITORY: 'example/chorus' }, timeout: 5_000,
      }, (error, stdout, stderr) => resolve({ exit: error?.code ?? 0, stdout, stderr }));
    });
    assertCannotVerify(result, /missing or invalid GITHUB_TOKEN/);
  });

  for (const status of [302, 403, 404, 429, 500, 206]) {
    it(`rejects HTTP ${status} without following redirects or logging the response`, async (t) => {
      const result = await verify(t, (request, response) => {
        if (request.url === '/redirect-target') return jsonRules([pullRequest()])(request, response);
        response.writeHead(status, { Location: '/redirect-target' });
        response.end(`RAW_FIXTURE ${fakeToken}`);
      });
      assertCannotVerify(result, new RegExp(`HTTP ${status}`));
      assert.equal(result.requests.length, 1);
    });
  }

  for (const headers of [{ Link: '</next>; rel="next"' }, { 'Content-Range': 'items 0-0/5' }]) {
    it(`rejects an incomplete 200 with ${Object.keys(headers)[0]}`, async (t) => {
      const result = await verify(t, (_request, response) => {
        response.writeHead(200, headers);
        response.end(JSON.stringify([pullRequest()]));
      });
      assertCannotVerify(result, /paginated or partial/);
    });
  }

  it('fails on a transport error', async (t) => {
    const result = await verify(t, (request) => request.socket.destroy());
    assertCannotVerify(result, /request or body read failed/);
  });

  it('fails when a 200 body terminates before its declared length', async (t) => {
    const result = await verify(t, (_request, response) => {
      const body = JSON.stringify([pullRequest()]);
      response.writeHead(200, { 'Content-Length': Buffer.byteLength(body) + 20, Connection: 'close' });
      response.end(body);
    });
    assertCannotVerify(result, /request or body read failed/);
  });

  for (const haveHeaders of [false, true]) {
    it(`times out waiting for ${haveHeaders ? 'the remainder of the 200 body' : 'response headers'}`, { timeout: 3_000 }, async (t) => {
      const result = await verify(t, (_request, response) => {
        if (haveHeaders) {
          response.writeHead(200, { 'Content-Type': 'application/json' });
          response.write('[');
        }
      }, { timeoutMs: 500 });
      assertCannotVerify(result, /request\/body timed out after 500 ms/);
      assert.equal(result.requests.length, 1);
    });
  }

  it('rejects malformed JSON without echoing it', async (t) => {
    const result = await verify(t, (_request, response) => response.end(`RAW_FIXTURE ${fakeToken}`));
    assertCannotVerify(result, /not valid JSON/);
  });

  for (const [rules, error] of [
    [{}, /array of typed rule objects/],
    [[pullRequest(), null], /array of typed rule objects/],
    [[{ type: 'pull_request' }], /invalid pull_request parameters/],
    [[pullRequest({ required_approving_review_count: '0' })], /invalid pull_request required_approving_review_count/],
    [[pullRequest({ require_code_owner_review: undefined })], /invalid pull_request require_code_owner_review/],
    [[pullRequest({ required_reviewers: null })], /invalid pull_request required_reviewers/],
    [[pullRequest({ required_reviewers: [{ ...reviewer, reviewer: null }] })], /invalid pull_request required_reviewers/],
  ]) {
    it(`rejects a malformed snapshot: ${JSON.stringify(rules)}`, async (t) => {
      assertCannotVerify(await verify(t, jsonRules(rules)), error);
    });
  }

  it('fails before any network read if a policy document is malformed', async (t) => {
    const result = await verify(t, jsonRules([pullRequest()]), { documents: [readme, adr.replace(declaration, `RAW_FIXTURE ${fakeToken}`)] });
    assertCannotVerify(result, /ADR 0004 item 4: expected exactly one valid/);
    assert.deepEqual(result.requests, []);
  });
});
