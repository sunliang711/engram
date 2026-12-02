const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const htmlSource = fs.readFileSync(path.join(__dirname, '../ui/index.html'), 'utf8');
const i18nSource = fs.readFileSync(path.join(__dirname, '../ui/i18n.js'), 'utf8');
const appSource = fs.readFileSync(path.join(__dirname, '../ui/app.js'), 'utf8');

function migrationHarness(locale = 'zh-CN') {
  const nodes = new Map();
  const submitHandlers = new Map();
  const state = {
    tenants: [{ id: 't1', name: 'default' }],
    migInspect: null,
    revealedTokens: { old: 'val' },
    safekeepSettings: { base_url: 'https://old.example.com', has_api_key: true },
  };
  let refreshed = 0;
  let toast = null;

  const $ = id => {
    if (!nodes.has(id)) {
      const classes = new Set(['hidden']);
      nodes.set(id, {
        id,
        value: '',
        textContent: '',
        innerHTML: '',
        disabled: false,
        checked: false,
        files: [],
        options: [],
        dataset: {},
        classList: {
          add(name) { classes.add(name); },
          remove(name) { classes.delete(name); },
          toggle(name, value) { if (value) classes.add(name); else classes.delete(name); },
          contains(name) { return classes.has(name); },
        },
        addEventListener() {},
        querySelectorAll() { return []; },
      });
    }
    return nodes.get(id);
  };

  const i18nContext = vm.createContext({
    window: { matchMedia: () => ({ matches: false }) },
    document: { documentElement: { dataset: {} }, querySelectorAll: () => [] },
    navigator: { language: locale },
    location: { search: `?lang=${locale}`, href: `http://localhost/?lang=${locale}` },
    URL,
    URLSearchParams,
    localStorage: { getItem: () => null, setItem: () => {} },
  });
  vm.runInContext(i18nSource, i18nContext);
  const { t } = i18nContext.window.EngramI18n;

  function FormError(message, fieldId) {
    this.message = message;
    this.fieldId = fieldId;
  }

  let nextResponse = null;
  const context = vm.createContext({
    $,
    t,
    state,
    FormData: function FormData() {
      this.fields = [];
      this.append = (k, v) => this.fields.push([k, v]);
    },
    FormError,
    document: {
      querySelector: () => null,
      querySelectorAll: () => [],
    },
    escapeHtml: s => String(s),
    formatDate: s => String(s || ''),
    onSubmit(id, fn) { submitHandlers.set(id, fn); },
    adminFetch: async () => nextResponse,
    readResponseText: async resp => resp.bodyText,
    parseResponseData: text => JSON.parse(text),
    formatApiError: (_resp, _data, fallback) => fallback,
    showToast(msg, isErr) { toast = { msg, isErr: !!isErr }; },
    refreshAllData: async () => { refreshed++; },
  });

  const blockStart = appSource.indexOf('  function selectedMigrationExportMode()');
  const blockEnd = appSource.indexOf('  // Audit Center & Scheduled Tasks');
  vm.runInContext(appSource.slice(blockStart, blockEnd), context);

  return {
    $,
    state,
    submitHandlers,
    context,
    setNextResponse(obj) {
      nextResponse = { ok: true, status: 200, bodyText: JSON.stringify(obj) };
    },
    getRefreshed: () => refreshed,
    getToast: () => toast,
  };
}

test('HTML and i18n describe SafeKeep settings inside full-system migration', () => {
  assert.match(htmlSource, /SafeKeep 备份网关配置/);
  assert.match(i18nSource, /"包含全部知识、租户、成员、权限、客户端密钥与 SafeKeep 备份网关配置；不含管理员登录密码。"/);
  assert.match(i18nSource, /"含 SafeKeep 配置": "includes SafeKeep settings"/);
  assert.match(i18nSource, /"已还原 \{0\} 个租户、\{1\} 个项目、\{2\} 条知识、\{3\} 个密钥与 SafeKeep 配置。"/);
});

test('renderMigrationInspect displays SafeKeep indicator only when present in system snapshot', () => {
  for (const [locale, expected] of [['zh-CN', '含 SafeKeep 配置'], ['en', 'includes SafeKeep settings']]) {
    const h = migrationHarness(locale);
    h.state.migInspect = {
      format: 'engram-system-snapshot',
      encrypted: true,
      exported_at: '2026-12-02T08:00:00Z',
      needs_passphrase: false,
      counts: { tenants: 1, projects: 2, memories: 3, memory_revisions: 4, principals: 1, api_tokens: 2, safekeep_settings: 1 },
      tenants: [],
    };
    h.context.renderMigrationInspect();
    assert.ok(h.$('mig-import-inspect-box').innerHTML.includes(expected), `expected ${expected} in ${locale}`);

    h.state.migInspect.counts.safekeep_settings = 0;
    h.context.renderMigrationInspect();
    assert.equal(h.$('mig-import-inspect-box').innerHTML.includes(expected), false);
  }
});

test('system snapshot import resets cached safekeepSettings and summarizes restored SafeKeep config', async () => {
  for (const [locale, expectedSnippet] of [['zh-CN', '与 SafeKeep 配置'], ['en', 'and SafeKeep settings']]) {
    const h = migrationHarness(locale);
    const file = { name: 'snapshot.zip', size: 100, lastModified: 1 };
    h.$('mig-import-file').files = [file];
    h.$('mig-import-confirm').checked = true;
    h.state.migInspect = {
      format: 'engram-system-snapshot',
      fileKey: 'snapshot.zip:100:1',
      needs_passphrase: false,
    };
    h.setNextResponse({
      status: 'restored',
      format: 'engram-system-snapshot',
      counts: { tenants: 1, projects: 2, memories: 3, api_tokens: 4, safekeep_settings: 1 },
    });

    await h.submitHandlers.get('migration-import-form')({ preventDefault() {} });
    assert.equal(h.state.safekeepSettings, null);
    assert.equal(h.getRefreshed(), 1);
    assert.ok(h.$('mig-import-result-summary').textContent.includes(expectedSnippet), `expected ${expectedSnippet} in ${locale}`);
  }
});
