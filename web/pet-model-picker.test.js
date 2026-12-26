'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const picker = require('./static/pet/pet-model-picker.js');

test('petFilterTextModels filters out image and embedding models', () => {
  const models = [
    { id: 'p1/gpt-4o', kind: 'text', provider: 'Alpha', type: 'provider' },
    { id: 'p1/default-text', provider: 'Alpha', type: 'provider' },
    { id: 'p1/flux', kind: 'image', provider: 'Alpha', type: 'provider' },
    { id: 'p1/embed-3', kind: 'embedding', provider: 'Alpha', type: 'provider' },
    { id: 'fast-combo', type: 'combo', provider: 'fallback' },
    { id: 'local/qwen', providerId: 'local-engine', provider: 'Local', type: 'provider' },
  ];
  const filtered = picker.petFilterTextModels(models);
  assert.deepEqual(
    filtered.map((m) => m.id),
    ['p1/gpt-4o', 'p1/default-text', 'fast-combo', 'local/qwen']
  );
});

test('petResolveModel enforces 3-tier fallback and flags invalid configured model', () => {
  const models = [
    { id: 'p1/gpt-4o', kind: 'text', provider: 'Alpha', type: 'provider' },
    { id: 'p1/claude', kind: 'text', provider: 'Alpha', type: 'provider' },
    { id: 'p1/img', kind: 'image', provider: 'Alpha', type: 'provider' },
  ];
  const quickslots = [
    { id: 'qs1', name: 'Main', order: 1, disabled: false, models: ['p1/claude'], selectedIndex: 0 },
  ];

  // 1. 显式配置且合法
  assert.deepEqual(
    picker.petResolveModel('p1/gpt-4o', models, quickslots),
    { model: 'p1/gpt-4o', source: 'configured', invalidConfigured: false }
  );

  // 2. 自动跟随 -> 优先活跃文本 QuickSlot
  const autoRes = picker.petResolveModel('', models, quickslots);
  assert.equal(autoRes.model, 'p1/claude');
  assert.equal(autoRes.source, 'quickslot');
  assert.equal(autoRes.invalidConfigured, false);

  // 3. 已配置但失效（或为非文本模型）-> 标记 invalidConfigured 并回退
  const badRes = picker.petResolveModel('p1/img', models, quickslots);
  assert.equal(badRes.model, 'p1/claude');
  assert.equal(badRes.source, 'quickslot');
  assert.equal(badRes.invalidConfigured, true);

  // 4. 无 QuickSlot -> 回退首个文本模型
  const fbRes = picker.petResolveModel('p1/missing', models, []);
  assert.equal(fbRes.model, 'p1/gpt-4o');
  assert.equal(fbRes.source, 'fallback');
  assert.equal(fbRes.invalidConfigured, true);

  // 5. 全空
  const noneRes = picker.petResolveModel('p1/missing', [], []);
  assert.deepEqual(noneRes, { model: '', source: 'none', invalidConfigured: true });
});

test('buildPickerGroups separates QuickSlots, Combos, Local Engine, and Providers', () => {
  const models = [
    { id: 'p1/gpt-4o', kind: 'text', provider: 'OpenAI', providerId: 'p1', type: 'provider' },
    { id: 'p1/img', kind: 'image', provider: 'OpenAI', providerId: 'p1', type: 'provider' },
    { id: 'combo-fast', provider: 'fallback', type: 'combo' },
    { id: 'local/llama', provider: 'Local Engine', providerId: 'local-engine', type: 'provider' },
  ];
  const quickslots = [
    { id: 'qs1', name: 'Daily', order: 1, disabled: false, models: ['p1/gpt-4o'], selectedIndex: 0 },
  ];
  const groups = picker.buildPickerGroups(models, quickslots, 'qs1');
  assert.deepEqual(
    groups.map((g) => g.key),
    ['quickslots', 'combos', 'local-engine', 'provider:OpenAI']
  );
  assert.equal(groups[3].items.length, 1);
  assert.equal(groups[3].items[0].value, 'p1/gpt-4o');
});

test('pet-model-picker overlay z-index sits between #modal-overlay and security layers', () => {
  const css = fs.readFileSync(path.join(__dirname, 'static/style-settings.css'), 'utf8');
  const m = css.match(/\.pet-model-picker-overlay\s*\{[^}]*z-index\s*:\s*(\d+)/);
  assert.ok(m, '.pet-model-picker-overlay z-index rule must exist');
  const z = Number(m[1]);
  assert.ok(z > 1200, `z-index ${z} must be above #modal-overlay (50) and .pet-overlay-char (1200)`);
  assert.ok(z < 9999, `z-index ${z} must be strictly below #login-overlay (9999) and #harness-approval-layer (12000)`);
});
