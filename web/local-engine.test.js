'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const elements = {};
function element(id) {
  if (!elements[id]) {
    elements[id] = {
      id,
      innerHTML: '',
      textContent: '',
      value: '',
      checked: false,
      style: {},
      classList: { add() {}, remove() {}, contains() { return false; } },
      getAttribute() { return ''; },
      querySelector() { return null; }
    };
  }
  return elements[id];
}

let dialogHtml = '';
const sandbox = {
  console,
  document: {
    getElementById: element,
    querySelector() { return null; },
    querySelectorAll() { return []; },
    addEventListener() {}
  },
  window: {},
  providersCache: [],
  providerDetailCache: null,
  currentProviderId: null,
  t(key) {
    const labels = { httpMethod: 'HTTP method', jsonBody: 'JSON body' };
    return labels[key] || key;
  },
  escapeHtml(value) {
    return String(value == null ? '' : value).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  },
  escapeForJsString(value) { return String(value == null ? '' : value).replace(/['\\]/g, '\\$&'); },
  emptyState(message) { return '<div class="empty">' + message + '</div>'; },
  toast() {},
  openSettingsModal(title, html) { dialogHtml = html; },
  closeModalOverlay() {},
  renderStepperHtml() { return ''; }
};
sandbox.globalThis = sandbox;
vm.createContext(sandbox);
vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/providers.js'), 'utf8'), sandbox);
vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/local-engine.js'), 'utf8'), sandbox);
vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/providers-detail.js'), 'utf8'), sandbox);

const ordinaryA = { id: 'a', name: 'A', prefix: 'a', apiType: 'openai-compatible', isActive: true };
const ordinaryB = { id: 'b', name: 'B', prefix: 'b', apiType: 'openai-compatible', isActive: true };
const local = { id: 'local-id', name: 'LocalEngine', prefix: 'local-id', apiType: 'local-engine', isActive: true, models: [{ id: 'real-model', alias: 'short' }] };
const ordered = sandbox.orderedProviders([ordinaryA, local, ordinaryB]);
assert.deepStrictEqual(Array.from(ordered, p => p.id), ['local-id', 'a', 'b']);
assert.deepStrictEqual([ordinaryA.id, local.id, ordinaryB.id], ['a', 'local-id', 'b']);

sandbox.providersCache = [ordinaryA, local, ordinaryB];
element('provider-list').innerHTML = '';
sandbox.renderProviderList();
const cards = element('provider-list').innerHTML;
assert(cards.indexOf('LocalEngine') < cards.indexOf('>A</span>'));
assert(!cards.includes('provider-prefix-tag">local-id'));
assert(cards.includes('local-engine-provider-card'));

element('detail-models').innerHTML = '';
sandbox.renderLocalEngineModels(local);
const models = element('detail-models').innerHTML;
assert(models.includes('local-id/short'));
assert(models.includes('localEngineCallDialog'));
assert(models.includes('showModelAliasModal'));
assert(models.includes('addModelDetail'));

sandbox.providerDetailCache = local;
sandbox.localEngineCallDialog(local.id, 'real-model', 'short');
assert(dialogHtml.includes('/v1/chat/completions'));
assert(dialogHtml.includes('HTTP method'));
assert(dialogHtml.includes('JSON body'));
assert(dialogHtml.includes('local-id/short'));

(async () => {
  let requested = '';
  sandbox.fetch = async (url, init) => {
    requested = url + '|' + init.method + '|' + (init.headers.Authorization || '');
    return { ok: true, status: 200, statusText: 'OK', text: async () => '{"ok":true,"data":{"engines":[]}}' };
  };
  const result = await sandbox.localEngineHarnessFetch('/engines');
  assert.strictEqual(result.engines.length, 0);
  assert(requested.startsWith('/api/harness/engines|GET|'));

  let bindError = '';
  sandbox.toast = (message, type) => { if (type === 'error') bindError = message; };
  sandbox.apiPost = async () => ({ error: 'invalid engine binding' });
  element('local-engine-bind-id').value = 'missing-engine';
  await sandbox.bindLocalEngineProvider('local-id');
  assert.strictEqual(bindError, 'invalid engine binding');

  let orderToasts = [];
  let orderDetailOpened = false;
  sandbox.providerDetailCache = ordinaryB;
  sandbox.apiPut = async () => ({ error: 'target index 1 is before the local engine providers' });
  sandbox.toast = (message, type) => { orderToasts.push({ message, type }); };
  sandbox.openProviderDetail = () => { orderDetailOpened = true; };
  element('provider-order-input').value = '1';
  await sandbox.changeProviderOrder(ordinaryB.id, 2, 3, '1');
  assert.strictEqual(orderToasts.length, 1);
  assert.strictEqual(orderToasts[0].type, 'error');
  assert.strictEqual(orderToasts[0].message, 'target index 1 is before the local engine providers');
  assert.strictEqual(orderDetailOpened, false);
  assert.strictEqual(element('provider-order-input').value, 2);

  // callLocalEngineApi: invalid JSON reports error toast without throwing
  let callToasts = [];
  sandbox.toast = (message, type) => { callToasts.push({ message, type }); };
  element('local-engine-call-endpoint').value = '/v1/chat/completions';
  element('local-engine-call-method').value = 'POST';
  element('local-engine-call-body').value = '{broken json';
  await sandbox.callLocalEngineApi(local.id, 'real-model');
  assert.strictEqual(callToasts.length, 1);
  assert.strictEqual(callToasts[0].type, 'error');

  // callLocalEngineApi: calling an existing aliased model does NOT duplicate alias as model ID
  let postedModels = [];
  sandbox.providerDetailCache = local;
  sandbox.fetch = async () => ({ ok: true, status: 200, statusText: 'OK', text: async () => '{"ok":true}' });
  sandbox.apiPost = async (url, body) => { postedModels.push({ url, body }); return {}; };
  sandbox.apiGet = async () => ({ providers: [Object.assign({}, local, { baseUrl: 'http://127.0.0.1:19091' })] });
  sandbox.renderDetailModels = () => {};
  element('local-engine-call-body').value = JSON.stringify({ model: 'local-id/short', messages: [] });
  await sandbox.callLocalEngineApi(local.id, 'real-model');
  assert.strictEqual(postedModels.length, 0);
  assert(element('detail-info-summary').innerHTML.includes('Local Engine | '));
  assert(element('detail-info-summary').innerHTML.includes('http://127.0.0.1:19091'));

  // start/stop/stopAll errors toast instead of rejecting unhandled
  let lifecycleErrors = [];
  sandbox.toast = (message, type) => { if (type === 'error') lifecycleErrors.push(message); };
  sandbox.fetch = async () => ({ ok: false, status: 409, statusText: 'Conflict', text: async () => '{"ok":false,"error":{"code":"ENGINE_BUSY","message":"busy"}}' });
  element('local-engine-start-profile').value = '';
  element('local-engine-start-model').value = '';
  element('local-engine-start-overrides').value = '';
  element('local-engine-start-force').checked = false;
  await sandbox.startLocalEngine('engine-1');
  await sandbox.stopLocalEngine('engine-1');
  await sandbox.stopAllLocalEngines();
  assert.strictEqual(lifecycleErrors.length, 3);

  console.log('local-engine frontend checks passed');
})().catch(err => { console.error(err); process.exitCode = 1; });
