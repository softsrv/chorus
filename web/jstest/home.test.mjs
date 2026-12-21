import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  bootFamilyApp, FAMILY_HOUSEHOLD, FAMILY_MEMBER, familyRoutes, installFamilyBrowser, installFamilyFetch,
} from './family-app-boot.mjs';

async function renderHome(t, options) {
  const { $app } = installFamilyBrowser();
  installFamilyFetch(t, familyRoutes(options));
  await bootFamilyApp('#/home');
  return $app.querySelector('main');
}

function headerContent(head) {
  return Array.from(head.childNodes, node => [node.tagName, node.textContent]);
}

test('the populated home header contains only the quest heading above the member tiles', async t => {
  const main = await renderHome(t);
  const head = main.querySelector('.picker-head');
  const grid = main.querySelector('.picker-grid');
  assert.deepEqual(headerContent(head), [['H1', 'Who’s ready for a quest?']]);
  assert.equal(main.childNodes[0], head);
  assert.equal(main.childNodes[1], grid);
  assert.equal(grid.querySelector('button.member-tile').querySelector('.name').textContent, FAMILY_MEMBER.name);
});

for (const [state, name] of [['named', FAMILY_HOUSEHOLD.name], ['unnamed', '']]) {
  test(`the empty home keeps the welcome header and add-family card (${state} household)`, async t => {
    const main = await renderHome(t, { household: { ...FAMILY_HOUSEHOLD, name }, members: [] });
    assert.deepEqual(headerContent(main.querySelector('.picker-head')), [['H1', 'Welcome to QuestParty!'], ['P', name]]);
    assert.equal(main.querySelector('.picker-grid'), null);
    const card = main.querySelector('.empty');
    assert.equal(card.querySelector('strong').textContent, 'No family members yet');
    assert.equal(card.querySelector('p').textContent, 'Add your kids in the grown-ups area and they’ll show up right here.');
    const action = card.querySelector('a');
    assert.equal(action.textContent, 'Add your family');
    assert.equal(action.href, '#/grownups/family');
    assert.equal(main.querySelector('.grownup-door').textContent, name);
  });
}
