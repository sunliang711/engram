const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const source = fs.readFileSync(path.join(__dirname, '../ui/select.js'), 'utf8');
const context = vm.createContext({ Intl, Date });
vm.runInContext(source.slice(source.indexOf('  function formatTimezoneOffset('), source.indexOf('  // 自定义界面共用')), context);

test('timezone offsets show signs, fractional hours, and daylight saving for the supplied date', () => {
  const winter = new Date('2026-12-05T12:00:00Z');
  const summer = new Date('2026-07-05T12:00:00Z');
  for (const [timezone, date, expected] of [
    ['UTC', winter, 'UTC +0'],
    ['Asia/Singapore', winter, 'UTC +8'],
    ['Asia/Kolkata', winter, 'UTC +5:30'],
    ['Asia/Kathmandu', winter, 'UTC +5:45'],
    ['America/St_Johns', winter, 'UTC -3:30'],
    ['America/New_York', winter, 'UTC -5'],
    ['America/New_York', summer, 'UTC -4'],
    ['Europe/London', winter, 'UTC +0'],
    ['Europe/London', summer, 'UTC +1'],
  ]) assert.equal(context.formatTimezoneOffset(timezone, date), expected, timezone);
  assert.equal(context.formatTimezoneOffset('invalid/zone', winter), '—');
});
