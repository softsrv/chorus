import assert from 'node:assert/strict';
import { execFile, execFileSync } from 'node:child_process';
import { readFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { documentedPolicy, maxBodyBytes, run } from './main-review-policy.mjs';

// Keep the API fixtures independent of changes to the real documented values.
const declaration = 'GitHub review policy for `main`: 0 required approving reviews; code-owner review not required; no configured required reviewers.';
const readme = `# Chorus\n\n## Review\n\n${declaration}\n`;
const adr = `# ADR 0004\n\n## Decision\n\n4. **Branch protection and review gates:**\n   - ${declaration}\n\n## Consequences\n`;

function changeApprovals(doc) {
  return doc.replace(declaration, declaration.replace(/: \d+ required/, ': 1 required'));
}

describe('documented main review policy', () => {
  it('reads matching policy lines from the real README Review and ADR 0004 item 4', async () => {
    const trackedDocs = await Promise.all([
      readFile(new URL('../../README.md', import.meta.url), 'utf8'),
      readFile(new URL('../../docs/adr/0004-ci-and-image-pipeline.md', import.meta.url), 'utf8'),
    ]);
    assert.doesNotThrow(() => documentedPolicy(...trackedDocs));
    assert.deepEqual(documentedPolicy(readme, adr), {
      approvals: 0, codeOwners: false, requiredReviewers: false,
    });
  });

  for (const [name, index, heading, line] of [
    ['README Review', 0, '## Review', declaration],
    ['ADR 0004 item 4', 1, '4. **Branch protection and review gates:**', `   - ${declaration}`],
  ]) {
    it(`ignores HTML comments when reading ${name}`, () => {
      const docs = [readme, adr];
      const original = docs[index];
      const expected = documentedPolicy(...docs);
      for (const replacement of [`<!-- ${line} -->`, `<!--\n${line}\n-->`, `<!--\n${line}`]) {
        docs[index] = original.replace(line, replacement);
        assert.throws(() => documentedPolicy(...docs), { message: `${name}: expected exactly one valid GitHub review policy line` });
      }
      docs[index] = original.replace(heading, `<!--\n${heading}\n-->`);
      assert.throws(() => documentedPolicy(...docs), { message: `${name}: expected exactly one review section` });
      docs[index] = original.replace(line, `<!--\n${heading}\n${line}\n## Hidden boundary\n-->\n${line}`);
      assert.deepEqual(documentedPolicy(...docs), expected);
    });
  }

  it('rejects missing, duplicated and contradictory policy lines', () => {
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

async function withServer(respond, use) {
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
    return await use({ apiBase: `http://127.0.0.1:${server.address().port}`, requests });
  } finally {
    await new Promise((resolve) => {
      server.close(resolve);
      server.closeAllConnections();
    });
  }
}

const runOptions = (apiBase, overrides) => ({
  repository: 'example/chorus', token: fakeToken, documents: [readme, adr], apiBase, timeoutMs: 2_000, ...overrides,
});

async function verify(t, respond, overrides) {
  return withServer(respond, async ({ apiBase, requests }) => {
    const log = t.mock.method(console, 'log', () => {});
    const error = t.mock.method(console, 'error', () => {});
    const exit = await run(runOptions(apiBase, overrides));
    return {
      exit, requests,
      stdout: log.mock.calls.map((call) => call.arguments.join(' ')).join('\n'),
      stderr: error.mock.calls.map((call) => call.arguments.join(' ')).join('\n'),
    };
  });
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

  // Valid JSON padded with whitespace: without the cap it would parse and match.
  const paddedRules = (bytes) => {
    const json = JSON.stringify([pullRequest()]);
    return json + ' '.repeat(bytes - Buffer.byteLength(json));
  };
  for (const [label, framing] of [['Content-Length', 'length'], ['chunked', 'chunked']]) {
    it(`rejects an oversized 200 body (${label}) without echoing it`, async (t) => {
      const result = await verify(t, (_request, response) => {
        const body = Buffer.from(paddedRules(maxBodyBytes + 1));
        response.writeHead(200, framing === 'length' ? { 'Content-Length': body.length } : {});
        if (framing === 'length') return response.end(body);
        for (let i = 0; i < body.length; i += 64 * 1024) response.write(body.subarray(i, i + 64 * 1024));
        response.end();
      });
      assertCannotVerify(result, new RegExp(`^Cannot verify main review policy: GitHub branch-rules response exceeds ${maxBodyBytes} bytes$`));
    });
  }

  it('accepts a 200 body of exactly the byte cap', async (t) => {
    const result = await verify(t, (_request, response) => {
      response.writeHead(200, { 'Content-Type': 'application/json' });
      response.end(paddedRules(maxBodyBytes));
    });
    assert.equal(result.exit, 0);
    assert.equal(result.stderr, '');
  });

  it('keeps two concurrent verifications independent', async (t) => {
    const pending = [];
    const answers = {
      '/repos/example/chorus/rules/branches/main?per_page=100': [pullRequest()],
      '/repos/example/other/rules/branches/main?per_page=100': [pullRequest({ required_approving_review_count: 2 })],
    };
    await withServer((request, response) => {
      // Hold every response until both requests are in flight, then answer in reverse order.
      pending.push(() => jsonRules(answers[request.url])(request, response));
      if (pending.length === 2) pending.reverse().forEach((answer) => answer());
    }, async ({ apiBase, requests }) => {
      const log = t.mock.method(console, 'log', () => {});
      const error = t.mock.method(console, 'error', () => {});
      const exits = await Promise.all([
        run(runOptions(apiBase)),
        run(runOptions(apiBase, { repository: 'example/other' })),
      ]);
      assert.deepEqual(exits, [0, 1]);
      assert.equal(requests.length, 2);
      assert.equal(log.mock.calls.length, 1);
      assert.match(log.mock.calls[0].arguments.join(' '), /matches GitHub branch rules/);
      assert.equal(error.mock.calls.length, 1);
      assert.match(error.mock.calls[0].arguments.join(' '), /required_approving_review_count: expected 0, actual 2/);
    });
  });

  for (const [label, sourceBytes, valid] of [
    ['valid multibyte UTF-8', Buffer.from('é�'), true],
    ['invalid UTF-8 byte', Buffer.from([0xff]), false],
    ['incomplete UTF-8 sequence', Buffer.from([0xe2, 0x82]), false],
  ]) {
    it(`handles ${label} in an otherwise matching 200 body`, async (t) => {
      // A replacement decoder would let the malformed cases parse and match.
      const [before, after] = JSON.stringify([{ ...pullRequest(), ruleset_source: 'RAW_FIXTURE' }]).split('RAW_FIXTURE');
      const body = Buffer.concat([Buffer.from(`${before}RAW_FIXTURE`), sourceBytes, Buffer.from(after)]);
      const result = await verify(t, (_request, response) => {
        response.writeHead(200, { 'Content-Type': 'application/json', 'Content-Length': body.length });
        response.end(body);
      });
      if (valid) {
        assert.equal(result.exit, 0);
        assert.equal(result.stderr, '');
      } else {
        assertCannotVerify(result, /^Cannot verify main review policy: GitHub branch-rules request or body read failed$/);
      }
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

function assertWorkflow(workflow) {
  const guard = 'main-review-policy';
  assert.deepEqual(workflow.on, { push: { branches: ['main'] }, pull_request: null }, 'CI triggers');
  assert.deepEqual(workflow.permissions, { contents: 'read' }, 'CI token permissions');
  assert.ok(!Object.hasOwn(workflow, 'env'), 'no inherited workflow credentials or shell environment');
  assert.deepEqual(workflow.defaults, { run: { shell: 'bash' } }, 'CI shell defaults');

  // Pin the small guard job using an allowlist: additional keys or steps can
  // change when or how it runs (including shell, condition and error handling).
  const job = workflow.jobs[guard];
  assert.deepEqual(job, {
    'runs-on': 'ubuntu-26.04',
    'timeout-minutes': 2,
    steps: [
      { uses: 'actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1', with: { 'persist-credentials': false } },
      { uses: 'actions/setup-node@8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce', with: { 'node-version-file': '.nvmrc' } },
      {
        name: 'Verify documented main review policy',
        run: 'node .github/scripts/main-review-policy.mjs',
        env: { GITHUB_TOKEN: '${{ github.token }}' },
      },
    ],
  }, 'guard must run directly and unconditionally with only the built-in token');

  const dependencies = (job) => [job?.needs ?? []].flat();
  for (const [name, otherJob] of Object.entries(workflow.jobs)) {
    assert.ok(!dependencies(otherJob).includes(guard), `${name} must not need ${guard}`);
  }
  for (const [name, expected] of Object.entries({
    ci: ['lint', 'go-lint', 'unit', 'integration', 'systest'],
    'docker-build-push': ['ci'],
    deploy: ['docker-build-push'],
  })) {
    assert.deepEqual(dependencies(workflow.jobs[name]).sort(), expected.sort(), `${name} dependencies`);
  }
  assert.ok(workflow.jobs.unit.steps.some((step) => step.run === 'make test-ci-scripts' &&
    !Object.hasOwn(step, 'if') && !Object.hasOwn(step, 'continue-on-error')), 'unit runs the offline script tests');
}

it('main-review-policy is unconditional and outside the required CI and shipping graph', () => {
  const yq = fileURLToPath(new URL('../../bin/yq', import.meta.url));
  assert.equal(process.env.YQ, yq, 'run make test-ci-scripts to install and use the pinned yq in ./bin');
  const release = process.env.YQ_VERSION ?? '';
  assert.match(release, /^4\.\d+\.\d+$/, 'Make must supply the exact pinned yq v4 release');
  const version = execFileSync(yq, ['--version'], { encoding: 'utf8' });
  assert.equal(version.trim(), `yq (https://github.com/mikefarah/yq/) version v${release}`);
  const workflow = JSON.parse(execFileSync(yq, ['-o=json', '.', '../workflows/ci.yml'], {
    cwd: new URL('.', import.meta.url), encoding: 'utf8',
  }));
  assertWorkflow(workflow);

  const job = (workflow) => workflow.jobs['main-review-policy'];
  const verifier = (workflow) => job(workflow).steps[2];
  for (const [label, change, diagnostic] of [
    ['missing guard', (w) => delete w.jobs['main-review-policy'], /guard must run directly/],
    ['wrong trigger', (w) => delete w.on.pull_request, /CI triggers/],
    ['write token', (w) => { w.permissions.contents = 'write'; }, /CI token permissions/],
    ['workflow credentials', (w) => { w.env = { GITHUB_TOKEN: '${{ secrets.CUSTOM_TOKEN }}' }; }, /inherited workflow credentials/],
    ['job condition', (w) => { job(w).if = 'false'; }, /guard must run directly/],
    ['step condition', (w) => { verifier(w).if = 'false'; }, /guard must run directly/],
    ['job error masking', (w) => { job(w)['continue-on-error'] = true; }, /guard must run directly/],
    ['step error masking', (w) => { verifier(w)['continue-on-error'] = true; }, /guard must run directly/],
    ['shell error masking', (w) => { verifier(w).run += ' || true'; }, /guard must run directly/],
    ['stored token', (w) => { verifier(w).env.GITHUB_TOKEN = '${{ secrets.CUSTOM_TOKEN }}'; }, /guard must run directly/],
    ['checkout credential', (w) => { job(w).steps[0].with.token = '${{ secrets.CUSTOM_TOKEN }}'; }, /guard must run directly/],
    ['guard needs lint', (w) => { job(w).needs = 'lint'; }, /guard must run directly/],
    ['ci needs guard', (w) => w.jobs.ci.needs.push('main-review-policy'), /ci must not need/],
    ['unrelated job needs guard', (w) => { w.jobs['docker-build-only'].needs = 'main-review-policy'; }, /docker-build-only must not need/],
    ['ci loses a check', (w) => w.jobs.ci.needs.pop(), /ci dependencies/],
    ['Docker push gains a dependency', (w) => { w.jobs['docker-build-push'].needs = ['ci', 'unit']; }, /docker-build-push dependencies/],
    ['deploy changes dependency', (w) => { w.jobs.deploy.needs = 'ci'; }, /deploy dependencies/],
    ['missing CI test invocation', (w) => { w.jobs.unit.steps = []; }, /unit runs the offline script tests/],
  ]) {
    const variant = structuredClone(workflow);
    change(variant);
    assert.throws(() => assertWorkflow(variant), diagnostic, label);
  }
});
