const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const source = fs.readFileSync(path.join(__dirname, '../ui/app.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, '../ui/index.html'), 'utf8');
const css = fs.readFileSync(path.join(__dirname, '../ui/styles.css'), 'utf8');

// Run the production create-dialog wiring for repository projects and theme spaces.
function harness() {
  const elements = new Map(), document = { activeElement: null };
  const node = id => {
    const classes = new Set(), listeners = {};
    return {
      id, value: '', textContent: '',
      classList: {
        add: name => classes.add(name), remove: name => classes.delete(name), contains: name => classes.has(name),
        toggle(name, enabled) { if (enabled) classes.add(name); else classes.delete(name); },
      },
      addEventListener(type, callback) { listeners[type] = callback; },
      dispatch(type, event = {}) { listeners[type]({ target: this, ...event }); },
      focus() { document.activeElement = this; },
    };
  };
  const $ = id => {
    if (!elements.has(id)) elements.set(id, node(id));
    return elements.get(id);
  };
  $('project-forms-panel').classList.add('hidden');
  $('proj-kind').value = 'repository';
  const context = vm.createContext({ $, state: {}, document, t: text => text, openProject() {}, openProjectMemories() {} });
  const start = source.indexOf('  // The create dialog serves both kinds');
  const end = source.indexOf('  $("pm-principal").addEventListener');
  assert.ok(start > 0 && end > start, 'create dialog wiring must stay contiguous');
  vm.runInContext(source.slice(start, end), context);
  return { $, document };
}

test('project list offers separate entries for repositories and theme spaces', () => {
  assert.match(html, /<button type="button" id="btn-new-space">新建主题空间<\/button><button type="button" id="btn-new-project">注册代码项目<\/button>/);
  assert.match(css, /#btn-new-project, #btn-new-space,/, 'viewers must not see either create entry');
});

test('new theme space opens the dialog preset to space with matching labels', () => {
  const { $, document } = harness();
  $('btn-new-space').dispatch('click');
  assert.equal($('project-forms-panel').classList.contains('hidden'), false);
  assert.equal($('proj-kind').value, 'space');
  assert.equal($('proj-repo-fields').classList.contains('hidden'), true);
  assert.equal($('register-project-title').textContent, '新建主题空间');
  assert.equal($('btn-submit-create-project').textContent, '新建主题空间');
  assert.equal(document.activeElement, $('proj-name'));

  // Switching the kind inside the dialog updates the labels and repository fields.
  $('proj-kind').value = 'repository';
  $('proj-kind').dispatch('change');
  assert.equal($('proj-repo-fields').classList.contains('hidden'), false);
  assert.equal($('register-project-title').textContent, '注册代码项目');
  assert.equal($('btn-submit-create-project').textContent, '注册代码项目');

  // Cancelling returns focus to the button that opened the dialog.
  $('btn-cancel-project').dispatch('click');
  assert.equal($('project-forms-panel').classList.contains('hidden'), true);
  assert.equal(document.activeElement, $('btn-new-space'));
});

test('register repository project opens the dialog preset to repository', () => {
  const { $, document } = harness();
  $('proj-kind').value = 'space';
  $('btn-new-project').dispatch('click');
  assert.equal($('proj-kind').value, 'repository');
  assert.equal($('proj-repo-fields').classList.contains('hidden'), false);
  assert.equal($('register-project-title').textContent, '注册代码项目');
  const panel = $('project-forms-panel');
  panel.dispatch('click', { target: panel });
  assert.equal(panel.classList.contains('hidden'), true);
  assert.equal(document.activeElement, $('btn-new-project'));
});
