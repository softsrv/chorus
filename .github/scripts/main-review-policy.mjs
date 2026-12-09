import { readFile } from 'node:fs/promises';
import { pathToFileURL } from 'node:url';

const policyPrefix = 'GitHub review policy for `main`:';
const policyLine = /^GitHub review policy for `main`: (0|[1-9]\d*) required approving reviews; code-owner review (required|not required); (no configured required reviewers|configured required reviewers present)\.$/;

function ownedSection(document, start, end, name) {
  // Remove comments before finding section boundaries: a comment can span a heading.
  const visible = document.replace(/<!--[\s\S]*?(?:-->|$)/g, (comment) => comment.replace(/[^\r\n]/g, ''));
  const lines = visible.split(/\r?\n/);
  const starts = lines.flatMap((line, i) => start.test(line) ? [i] : []);
  if (starts.length !== 1) throw new Error(`${name}: expected exactly one review section`);
  const section = lines.slice(starts[0] + 1);
  const next = section.findIndex((line) => end.test(line));
  return next === -1 ? section : section.slice(0, next);
}

function readPolicy(lines, name) {
  const declarations = lines.filter((line) => line.trimStart().startsWith(policyPrefix));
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

const isObject = (value) => value !== null && typeof value === 'object' && !Array.isArray(value);
const isCount = (value) => Number.isSafeInteger(value) && value >= 0;

function validReviewer(entry) {
  return isObject(entry) && Array.isArray(entry.file_patterns) &&
    entry.file_patterns.every((pattern) => typeof pattern === 'string') &&
    isCount(entry.minimum_approvals) && isObject(entry.reviewer) &&
    entry.reviewer.type === 'Team' && isCount(entry.reviewer.id);
}

function effectiveReviewPolicy(rules) {
  if (!Array.isArray(rules) || !rules.every((rule) => isObject(rule) && typeof rule.type === 'string' && rule.type.length)) {
    throw new Error('branch rules must be an array of typed rule objects');
  }
  const pullRequests = rules.filter((rule) => rule.type === 'pull_request');
  if (!pullRequests.length) return null;

  // Across active rulesets, the strictest count and any owner/team requirement apply.
  const effective = { approvals: 0, codeOwners: false, requiredReviewers: false };
  for (const { parameters } of pullRequests) {
    if (!isObject(parameters)) throw new Error('invalid pull_request parameters');
    const { required_approving_review_count: approvals, require_code_owner_review: codeOwners } = parameters;
    const reviewers = Object.hasOwn(parameters, 'required_reviewers') ? parameters.required_reviewers : [];
    if (!isCount(approvals)) throw new Error('invalid pull_request required_approving_review_count');
    if (typeof codeOwners !== 'boolean') throw new Error('invalid pull_request require_code_owner_review');
    if (!Array.isArray(reviewers) || !reviewers.every(validReviewer)) throw new Error('invalid pull_request required_reviewers');
    effective.approvals = Math.max(effective.approvals, approvals);
    effective.codeOwners ||= codeOwners;
    effective.requiredReviewers ||= reviewers.length > 0;
  }
  return effective;
}

function reviewDrift(expected, rules) {
  const actual = effectiveReviewPolicy(rules);
  if (!actual) return 'expected an active pull_request rule; actual: none';
  const fields = {
    approvals: 'required_approving_review_count',
    codeOwners: 'require_code_owner_review',
    requiredReviewers: 'configured required_reviewers present',
  };
  return Object.entries(fields)
    .filter(([key]) => expected[key] !== actual[key])
    .map(([key, field]) => `${field}: expected ${expected[key]}, actual ${actual[key]}`)
    .join('; ');
}

function loadDocuments() {
  return Promise.all([
    loadDocument('../../README.md', 'README.md'),
    loadDocument('../../docs/adr/0004-ci-and-image-pipeline.md', 'ADR 0004'),
  ]);
}

// GitHub's branch-rules snapshot is a few KiB; anything past this cap is not a
// snapshot this check can trust, so it fails closed instead of buffering it.
export const maxBodyBytes = 1024 * 1024;
const bodyTooLarge = `GitHub branch-rules response exceeds ${maxBodyBytes} bytes`;

class BodyTooLarge extends Error {}

async function readBoundedText(body) {
  if (!body) return '';
  const reader = body.getReader();
  const chunks = [];
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return new TextDecoder('utf-8', { fatal: true }).decode(Buffer.concat(chunks));
    size += value.byteLength;
    if (size > maxBodyBytes) {
      await reader.cancel().catch(() => {});
      throw new BodyTooLarge(bodyTooLarge);
    }
    chunks.push(value);
  }
}

async function fetchRules({ repository, token, apiBase, timeoutMs }) {
  if (!token || !/^[\x21-\x7e]+$/.test(token)) throw new Error('missing or invalid GITHUB_TOKEN');
  if (!/^[\w.-]+\/[\w.-]+$/.test(repository ?? '') || repository.split('/').some((part) => part === '.' || part === '..')) {
    throw new Error('missing or invalid GITHUB_REPOSITORY');
  }
  const url = new URL(`/repos/${repository}/rules/branches/main?per_page=100`, apiBase);
  const signal = AbortSignal.timeout(timeoutMs);
  let response;
  let body;
  try {
    response = await fetch(url, {
      headers: { Authorization: `Bearer ${token}`, Accept: 'application/vnd.github+json', 'X-GitHub-Api-Version': '2026-03-10' },
      redirect: 'manual',
      signal,
    });
    if (response.status === 200 && !response.headers.has('link') && !response.headers.has('content-range')) {
      body = await readBoundedText(response.body);
    } else {
      await response.body?.cancel();
    }
  } catch (error) {
    if (error instanceof BodyTooLarge) throw new Error(bodyTooLarge);
    throw new Error(signal.aborted ? `GitHub branch-rules request/body timed out after ${timeoutMs} ms` : 'GitHub branch-rules request or body read failed');
  }
  if (response.status !== 200) throw new Error(`GitHub branch-rules API returned HTTP ${response.status}; expected 200`);
  if (body === undefined) throw new Error('GitHub branch-rules response is paginated or partial; expected a complete snapshot');
  try {
    return JSON.parse(body);
  } catch {
    throw new Error('GitHub branch-rules response is not valid JSON');
  }
}

// The CLI uses the defaults; tests can exercise the same path with a local HTTP server.
export async function run({
  repository = process.env.GITHUB_REPOSITORY,
  token = process.env.GITHUB_TOKEN,
  apiBase = 'https://api.github.com',
  timeoutMs = 15_000,
  documents,
} = {}) {
  try {
    const expected = documentedPolicy(...(documents ?? await loadDocuments()));
    const drift = reviewDrift(expected, await fetchRules({ repository, token, apiBase, timeoutMs }));
    if (drift) {
      console.error(`Main review policy drift: ${drift}. Check Settings > Rules > Rulesets and the documented main review policy.`);
      return 1;
    }
    console.log('Main review policy matches GitHub branch rules.');
    return 0;
  } catch (error) {
    console.error(`Cannot verify main review policy: ${error.message}`);
    return 1;
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  process.exitCode = await run();
}
