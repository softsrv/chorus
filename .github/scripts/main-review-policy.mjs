import { readFile } from 'node:fs/promises';

const policyPrefix = 'GitHub review policy for `main`:';
const policyLine = /^GitHub review policy for `main`: (0|[1-9]\d*) required approving reviews; code-owner review (required|not required); (no configured required reviewers|configured required reviewers present)\.$/;

function ownedSection(document, start, end, name) {
  const lines = document.split(/\r?\n/);
  const starts = lines.flatMap((line, i) => start.test(line) ? [i] : []);
  if (starts.length !== 1) throw new Error(`${name}: expected exactly one review section`);
  const section = lines.slice(starts[0] + 1);
  const next = section.findIndex((line) => end.test(line));
  return next === -1 ? section : section.slice(0, next);
}

function readPolicy(lines, name) {
  const declarations = lines.filter((line) => line.startsWith(policyPrefix));
  const match = declarations.length === 1 && policyLine.exec(declarations[0]);
  if (!match || !Number.isSafeInteger(Number(match[1]))) {
    throw new Error(`${name}: expected exactly one valid GitHub review policy line`);
  }
  return {
    approvals: Number(match[1]),
    codeOwners: match[2] === 'required',
    requiredReviewers: match[3] === 'configured required reviewers present',
  };
}

export function documentedPolicy(readme, adr) {
  const expected = readPolicy(ownedSection(readme, /^## Review\s*$/, /^#{1,2}\s/, 'README Review'), 'README Review');
  const recorded = readPolicy(ownedSection(adr, /^4\. \*\*Branch protection and review gates:\*\*\s*$/, /^(?:\d+\. |#{1,2}\s)/, 'ADR 0004 item 4')
    .map((line) => line.replace(/^   - /, '')), 'ADR 0004 item 4');
  if (Object.keys(expected).some((key) => expected[key] !== recorded[key])) {
    throw new Error('README Review and ADR 0004 item 4 disagree on GitHub review policy');
  }
  return expected;
}

async function loadDocument(path, name) {
  try {
    return await readFile(new URL(path, import.meta.url), 'utf8');
  } catch {
    throw new Error(`cannot read ${name}`);
  }
}

function loadDocuments() {
  return Promise.all([
    loadDocument('../../README.md', 'README.md'),
    loadDocument('../../docs/adr/0004-ci-and-image-pipeline.md', 'ADR 0004'),
  ]);
}
