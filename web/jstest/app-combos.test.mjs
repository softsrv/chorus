import { test } from 'node:test';
import assert from 'node:assert/strict';
import { comboQuests } from '../app/js/util.js';

const quests = [{ id: 'a', name: 'Feed the cat' }, { id: 'b', name: 'Make the bed' }, { id: 'c', name: 'Brush teeth' }];

test('comboQuests lists the linked quests in household order', () => {
  const res = comboQuests({ quest_ids: ['c', 'a'] }, quests);
  assert.deepEqual(res.quests.map((q) => q.id), ['a', 'c']);
  assert.equal(res.pays, true);
});

test('comboQuests drops deleted quests and says when a combo can no longer pay', () => {
  const res = comboQuests({ quest_ids: ['a', 'gone'] }, quests);
  assert.deepEqual(res.quests.map((q) => q.id), ['a']);
  assert.equal(res.pays, false);
});

test('comboQuests copes with a missing combo or quest list', () => {
  assert.deepEqual(comboQuests(null, quests), { quests: [], pays: false });
  assert.deepEqual(comboQuests({ quest_ids: ['a', 'b'] }, undefined), { quests: [], pays: false });
});
