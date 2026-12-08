import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { describe, it } from 'node:test';
import { documentedPolicy } from './main-review-policy.mjs';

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
    assert.throws(() => documentedPolicy( readme, adr.replace(declaration, `${declaration}\n   - ${declaration}`)), /exactly one/);
    assert.throws(() => documentedPolicy(readme.replace(declaration, `${declaration} GitHub also requires a CODEOWNER approval.`), adr), /valid GitHub review policy/);
    assert.throws(() => documentedPolicy(changeApprovals(readme), adr), /disagree/);
  });
});
