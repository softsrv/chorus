import { test } from 'node:test';
import assert from 'node:assert/strict';
import { addDays, dateRangeText, localToday, sortVacations, tripDays, vacationStatus } from '../app/js/util.js';

test('localToday reads the date in the household time zone', () => {
  const now = new Date('2026-12-02T03:30:00Z');
  assert.equal(localToday('UTC', now), '2026-12-02');
  assert.equal(localToday('America/Chicago', now), '2026-12-01');
  assert.equal(localToday('Asia/Tokyo', new Date('2026-12-31T16:00:00Z')), '2027-01-01');
});

test('localToday falls back to the device date for an unknown zone', () => {
  assert.match(localToday('Not/A_Zone'), /^\d{4}-\d{2}-\d{2}$/);
});

test('addDays crosses months, years and DST without drifting', () => {
  assert.equal(addDays('2026-12-30', 3), '2027-01-02');
  assert.equal(addDays('2026-03-07', 2), '2026-03-09');
  assert.equal(addDays('2026-03-01', -1), '2026-02-28');
  assert.equal(addDays('nope', 1), '');
});

test('tripDays counts both ends', () => {
  assert.equal(tripDays('2026-12-20', '2026-12-20'), 1);
  assert.equal(tripDays('2026-12-28', '2027-01-03'), 7);
  assert.equal(tripDays('2026-12-28', '2026-12-27'), 0);
  assert.equal(tripDays('', '2026-12-27'), 0);
});

test('dateRangeText adds years only when the trip leaves this year', () => {
  assert.doesNotMatch(dateRangeText('2026-12-20', '2026-12-27', '2026-12-02'), /2026/);
  assert.match(dateRangeText('2026-12-28', '2027-01-03', '2026-12-02'), /2026.*2027/);
  assert.doesNotMatch(dateRangeText('2026-12-20', '2026-12-20', '2026-12-02'), /–/);
});

test('vacationStatus names now, soon and past', () => {
  const v = { start_date: '2026-12-10', end_date: '2026-12-12' };
  assert.deepEqual(vacationStatus(v, '2026-12-09'), { when: 'soon', text: 'Starts tomorrow' });
  assert.deepEqual(vacationStatus(v, '2026-12-02'), { when: 'soon', text: 'Starts in 8 days' });
  assert.deepEqual(vacationStatus(v, '2026-12-10'), { when: 'now', text: 'Away now · 3 days left' });
  assert.deepEqual(vacationStatus(v, '2026-12-12'), { when: 'now', text: 'Last day' });
  assert.deepEqual(vacationStatus(v, '2026-12-13'), { when: 'past', text: 'Finished' });
});

test('sortVacations puts current first, then upcoming, then the latest finished', () => {
  const today = '2026-12-15';
  const items = [
    { id: 'old', start_date: '2026-11-01', end_date: '2026-11-03' },
    { id: 'later', start_date: '2027-01-05', end_date: '2027-01-06' },
    { id: 'recent', start_date: '2026-12-01', end_date: '2026-12-04' },
    { id: 'now', start_date: '2026-12-14', end_date: '2026-12-16' },
    { id: 'next', start_date: '2026-12-20', end_date: '2026-12-21' },
  ];
  assert.deepEqual(sortVacations(items, today).map((v) => v.id), ['now', 'next', 'later', 'recent', 'old']);
});
