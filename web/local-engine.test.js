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
      className: '',
      classList: { add() {}, remove() {}, contains() { return false; } },
      getAttribute() { return ''; },
      querySelector() { return null; }
    };
  }
  return elements[id];
}

const sandbox = {
  console,
  requestAnimationFrame(fn) { fn(); },
  document: {
    getElementById: element,
    querySelector() { return null; },
    querySelectorAll() { return []; },
    addEventListener() {}
  },
  window: { __settings: {} },
  providersCache: [],
  providerDetailCache: null,
  currentProviderId: null,
  t(key) { return key; },
  escapeHtml(value) {
    return String(value == null ? '' : value).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  },
  escapeForJsString(value) { return String(value == null ? '' : value).replace(/['\\]/g, '\\$&'); },
  emptyState(message) { return '<div class="empty">' + message + '</div>'; },
  toast() {},
  confirm() { return true; },
  closeModalOverlay() {},
  renderStepperHtml() { return ''; }
};
sandbox.globalThis = sandbox;
vm.createContext(sandbox);
vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/providers.js'), 'utf8'), sandbox);
vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/local-engine.js'), 'utf8'), sandbox);

// 1. LocalEngine providers are excluded from the Providers card list
const ordinaryA = { id: 'a', name: 'A', prefix: 'a', apiType: 'openai-compatible', isActive: true };
const ordinaryB = { id: 'b', name: 'B', prefix: 'b', apiType: 'openai-compatible', isActive: true };
const legacyLocal = { id: 'prov1', name: 'LocalEngine', prefix: 'prov1', apiType: 'local-engine', isActive: true };
const visible = sandbox.visibleProviders([ordinaryA, legacyLocal, ordinaryB]);
assert.deepStrictEqual(Array.from(visible, p => p.id), ['a', 'b']);

sandbox.providersCache = [ordinaryA, legacyLocal, ordinaryB];
element('provider-list').innerHTML = '';
sandbox.renderProviderList();
const cardsHtml = element('provider-list').innerHTML;
assert(cardsHtml.includes('>A</span>'));
assert(cardsHtml.includes('>B</span>'));
assert(!cardsHtml.includes('LocalEngine'));
assert(!cardsHtml.includes('prov1'));

(async () => {
  // 2. Modal fetches /api/local-engines and renders multiple engines on different ports
  const calls = [];
  sandbox.fetch = async (url, init) => {
    calls.push({ url, method: init.method, body: init.body });
    if (url === '/api/local-engines' && init.method === 'GET') {
      return {
        ok: true,
        status: 200,
        statusText: 'OK',
        text: async () => JSON.stringify({
          enabled: true,
          controlEnabled: true,
          readOnly: false,
          engines: [
            {
              id: 'strata-qwen4',
              spec: {
                id: 'strata-qwen4',
                executable: 'C:\\Strata\\.venv\\Scripts\\python.exe',
                workingDir: 'C:\\Strata',
                host: '127.0.0.1',
                port: 8080,
                exclusiveGroup: 'gpu-3080ti',
                args: ['server.py', '--port', '8080'],
                env: { CUDA_VISIBLE_DEVICES: '1' },
                requiredPaths: ['C:\\Strata\\strata.json'],
                allowedOverrides: ['--model'],
                healthCheck: { type: 'http', path: '/v1/models', timeoutSec: 180, intervalMs: 1000, expectedStatus: 200 },
                profiles: { fast: { args: ['--fast'] } }
              },
              instance: { engineId: 'strata-qwen4', state: 'ready', endpoint: '127.0.0.1:8080' }
            },
            {
              id: 'embed-server',
              spec: { id: 'embed-server', executable: 'embed.exe', host: '127.0.0.1', port: 8081 },
              instance: { engineId: 'embed-server', state: 'stopped', endpoint: '127.0.0.1:8081' }
            }
          ]
        })
      };
    }
    return { ok: true, status: 200, statusText: 'OK', text: async () => '{"ok":true}' };
  };

  await sandbox.refreshLocalEngineModal();
  const bodyHtml = element('le-modal-body').innerHTML;
  assert(bodyHtml.includes('strata-qwen4'));
  assert(bodyHtml.includes('localengine/strata-qwen4'));
  assert(!bodyHtml.includes('provider: <span class="code">prov1'));
  assert(bodyHtml.includes('local-engine-item-toggle'));
  assert(bodyHtml.includes('127.0.0.1:8080'));
  assert(bodyHtml.includes('embed-server'));
  assert(bodyHtml.includes('127.0.0.1:8081'));
  assert.strictEqual(element('local-engine-toggle').checked, true);

  // 2b. Per-engine toggle calls PUT /api/local-engines/{id}/enabled
  await sandbox.toggleLocalEngineItem('strata-qwen4', false, {});
  const toggleCall = calls.find(c => c.method === 'PUT' && c.url === '/api/local-engines/strata-qwen4/enabled');
  assert(toggleCall, 'expected PUT /api/local-engines/strata-qwen4/enabled');
  assert.deepStrictEqual(JSON.parse(toggleCall.body), { enabled: false });

  // 2c. Call view prefills unified localengine/<id>
  sandbox.openLocalEngineCallView('strata-qwen4');
  assert(element('le-modal-body').innerHTML.includes('localengine/strata-qwen4'));

  // 3. Edit form populates all API fields and saves via PUT /api/local-engines/{id}
  sandbox.openLocalEngineForm('strata-qwen4');
  const formHtml = element('le-modal-body').innerHTML;
  assert(formHtml.includes('strata-qwen4'));
  assert(formHtml.includes('CUDA_VISIBLE_DEVICES=1'));
  assert(formHtml.includes('/v1/models'));

  element('le-id').value = 'strata-qwen4';
  element('le-exe').value = 'C:\\Strata\\.venv\\Scripts\\python.exe';
  element('le-workdir').value = 'C:\\Strata';
  element('le-host').value = '127.0.0.1';
  element('le-port').value = '8080';
  element('le-group').value = 'gpu-3080ti';
  element('le-timeout').value = '180';
  element('le-upstream-model').value = 'qwen4-35b-a3b';
  element('le-args').value = 'server.py\n--port\n8080';
  element('le-env').value = 'CUDA_VISIBLE_DEVICES=1\nFOO=bar';
  element('le-req-paths').value = 'C:\\Strata\\strata.json';
  element('le-overrides').value = '--model, --ctx-size';
  element('le-hc-type').value = 'http';
  element('le-hc-path').value = '/v1/models';
  element('le-hc-timeout').value = '180';
  element('le-hc-interval').value = '1000';
  element('le-hc-status').value = '200';
  element('le-profiles').value = '{"fast":{"args":["--fast"]}}';

  await sandbox.saveLocalEngineForm();
  const putCall = calls.find(c => c.method === 'PUT' && c.url === '/api/local-engines/strata-qwen4');
  assert(putCall, 'expected PUT /api/local-engines/strata-qwen4');
  const savedSpec = JSON.parse(putCall.body);
  assert.strictEqual(savedSpec.port, 8080);
  assert.strictEqual(savedSpec.upstreamModel, 'qwen4-35b-a3b');
  assert.deepStrictEqual(savedSpec.args, ['server.py', '--port', '8080']);
  assert.deepStrictEqual(savedSpec.env, { CUDA_VISIBLE_DEVICES: '1', FOO: 'bar' });
  assert.deepStrictEqual(savedSpec.allowedOverrides, ['--model', '--ctx-size']);
  assert.strictEqual(savedSpec.healthCheck.expectedStatus, 200);

  // 4. Lifecycle and call errors toast instead of rejecting unhandled
  const errorToasts = [];
  sandbox.toast = (message, type) => { if (type === 'error') errorToasts.push(message); };
  sandbox.fetch = async () => ({
    ok: false,
    status: 409,
    statusText: 'Conflict',
    text: async () => '{"error":"busy","details":{"hint":"retry with forceSwitch=true"}}'
  });
  element('local-engine-start-profile').value = '';
  element('local-engine-start-model').value = '';
  element('local-engine-start-overrides').value = '';
  element('local-engine-start-force').checked = false;
  await sandbox.startLocalEngine('strata-qwen4');
  await sandbox.stopLocalEngine('strata-qwen4');
  await sandbox.stopAllLocalEngines();
  element('local-engine-call-endpoint').value = '/v1/chat/completions';
  element('local-engine-call-method').value = 'POST';
  element('local-engine-call-body').value = '{broken json';
  await sandbox.callLocalEngineApi();
  assert.strictEqual(errorToasts.length, 4);
  assert(errorToasts[0].includes('forceSwitch=true'));

  console.log('local-engine frontend checks passed');
})().catch(err => { console.error(err); process.exitCode = 1; });
