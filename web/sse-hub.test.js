'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');

const hubMod = require('./static/sse-hub.js');

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms));
}

test('sse-hub coalesces multiple topics into a single /api/events EventSource and closes on pagehide', async () => {
  const created = [];
  class FakeES {
    constructor(url, opts) {
      this.url = url;
      this.opts = opts;
      this.readyState = 1;
      this.closed = false;
      this.listeners = {};
      created.push(this);
    }
    addEventListener(type, fn) {
      this.listeners[type] = this.listeners[type] || [];
      this.listeners[type].push(fn);
    }
    emit(type, data) {
      for (const fn of this.listeners[type] || []) {
        fn({ data });
      }
    }
    close() {
      this.closed = true;
      this.readyState = 2;
    }
  }

  const winListeners = {};
  const env = {
    EventSource: FakeES,
    addEventListener(ev, fn) {
      winListeners[ev] = winListeners[ev] || [];
      winListeners[ev].push(fn);
    },
  };

  const hub = hubMod.createHub(env);
  const gotMonitor = [];
  const gotPet = [];
  const gotApprovals = [];

  hub.subscribe('monitor', { onEvent: (e, d) => gotMonitor.push([e, d]) });
  hub.subscribe('pet', { onEvent: (e, d) => gotPet.push([e, d]) });
  hub.subscribe('approvals', { onEvent: (e, d) => gotApprovals.push([e, d]) });

  await sleep(50);

  assert.equal(created.length, 1, 'must coalesce into exactly 1 EventSource');
  assert.equal(created[0].url, '/api/events?topics=approvals%2Cmonitor%2Cpet');

  created[0].emit('monitor:event', '{"type":"usage-updated"}');
  created[0].emit('pet:state', '{"baseAnimation":"idle"}');
  created[0].emit('approvals:approval-required', '{"type":"approval-required"}');

  assert.deepEqual(gotMonitor, [['event', '{"type":"usage-updated"}']]);
  assert.deepEqual(gotPet, [['state', '{"baseAnimation":"idle"}']]);
  assert.deepEqual(gotApprovals, [['approval-required', '{"type":"approval-required"}']]);

  // Simulate pagehide (Ctrl+F5 / navigation)
  assert.ok(winListeners.pagehide && winListeners.pagehide.length > 0);
  winListeners.pagehide.forEach((fn) => fn());
  assert.equal(created[0].closed, true, 'pagehide must immediately close EventSource');
});

test('sse-hub shares a single EventSource across two tabs via BroadcastChannel + navigator.locks', async () => {
  const created = [];
  class FakeES {
    constructor(url) {
      this.url = url;
      this.readyState = 1;
      this.closed = false;
      this.listeners = {};
      created.push(this);
    }
    addEventListener(type, fn) {
      this.listeners[type] = this.listeners[type] || [];
      this.listeners[type].push(fn);
    }
    emit(type, data) {
      for (const fn of this.listeners[type] || []) fn({ data });
    }
    close() {
      this.closed = true;
      this.readyState = 2;
    }
  }

  // Shared in-memory BroadcastChannel bus
  const peers = new Set();
  class FakeBC {
    constructor() {
      this.onmessage = null;
      peers.add(this);
    }
    postMessage(data) {
      for (const p of peers) {
        if (p !== this && typeof p.onmessage === 'function') {
          p.onmessage({ data });
        }
      }
    }
    close() {
      peers.delete(this);
    }
  }

  // Shared mutex simulating navigator.locks.request
  let lockHeld = false;
  const waiters = [];
  const fakeLocks = {
    request(_name, cb) {
      return new Promise((resolve, reject) => {
        const run = () => {
          lockHeld = true;
          Promise.resolve(cb()).then((v) => {
            lockHeld = false;
            const next = waiters.shift();
            if (next) next();
            resolve(v);
          }, (err) => {
            lockHeld = false;
            const next = waiters.shift();
            if (next) next();
            reject(err);
          });
        };
        if (!lockHeld) run();
        else waiters.push(run);
      });
    },
  };

  const tab1 = hubMod.createHub({ EventSource: FakeES, BroadcastChannel: FakeBC, navigator: { locks: fakeLocks } });
  const tab2 = hubMod.createHub({ EventSource: FakeES, BroadcastChannel: FakeBC, navigator: { locks: fakeLocks } });

  const tab1Events = [];
  const tab2Events = [];

  tab1.subscribe('monitor', { onEvent: (e, d) => tab1Events.push([e, d]) });
  await sleep(50);
  tab2.subscribe('monitor', { onEvent: (e, d) => tab2Events.push([e, d]) });
  await sleep(50);

  assert.equal(created.length, 1, 'two tabs must share 1 single EventSource');
  assert.equal(tab1._isLeader(), true);
  assert.equal(tab2._isLeader(), false);

  created[0].emit('monitor:event', '{"type":"usage-updated","version":1}');
  assert.deepEqual(tab1Events, [['event', '{"type":"usage-updated","version":1}']]);
  assert.deepEqual(tab2Events, [['event', '{"type":"usage-updated","version":1}']]);

  // Closing leader tab1 hands over leadership to tab2
  tab1.close();
  await sleep(60);
  assert.equal(created[0].closed, true);
  assert.equal(tab2._isLeader(), true, 'tab2 must take over leadership after tab1 closes');
  assert.equal(created.length, 2, 'new leader tab2 opens replacement EventSource');

  tab2.close();
});
