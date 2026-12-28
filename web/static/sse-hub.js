// sse-hub.js — Unified multiplexed SSE hub (/api/events) with cross-tab
// leader election (BroadcastChannel + navigator.locks) so all TinyLab tabs in
// the same browser origin share a single HTTP/1.1 SSE connection.
(function (root, factory) {
  var api = factory(root);
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.TinyLabSSEHub = api;
  }
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this), function (win) {
  'use strict';

  var CHANNEL_NAME = 'tinylab-sse-hub-v1';
  var LOCK_NAME = 'tinylab-sse-hub-leader-v1';
  var VALID_TOPICS = { monitor: true, pet: true, console: true, approvals: true };
  var NAMED_EVENTS = [
    ['monitor', 'connected'],
    ['monitor', 'event'],
    ['pet', 'state'],
    ['console', 'line'],
    ['approvals', 'approval-required'],
    ['approvals', 'approval-resolved'],
  ];

  function createHub(env) {
    env = env || win || {};
    var tabId = 'tab_' + Math.random().toString(36).slice(2, 10) + '_' + Date.now().toString(36);
    var subscribers = {}; // topic -> Array<listener>
    var peerTopics = {};  // peerTabId -> { topics: Array<string>, ts: number }

    var isLeader = false;
    var connected = false;
    var closed = false;
    var es = null;
    var activeTopicsKey = '';
    var PEER_HEARTBEAT_MS = 20000;
    var PEER_TTL_MS = 75000;
    var syncTimer = null;
    var reconnectTimer = null;
    var peerHeartbeatTimer = null;
    var reconnectDelay = 1000;
    var channel = null;
    var releaseLock = null;
    var electionStarted = false;

    function localTopicList() {
      var list = [];
      var keys = Object.keys(subscribers);
      for (var i = 0; i < keys.length; i++) {
        var t = keys[i];
        if (VALID_TOPICS[t] && subscribers[t] && subscribers[t].length > 0) {
          list.push(t);
        }
      }
      list.sort();
      return list;
    }

    function unionTopicList() {
      var set = {};
      var own = localTopicList();
      for (var i = 0; i < own.length; i++) set[own[i]] = true;
      var now = Date.now();
      var peerIds = Object.keys(peerTopics);
      for (var j = 0; j < peerIds.length; j++) {
        var pid = peerIds[j];
        var entry = peerTopics[pid];
        if (!entry || (now - entry.ts) > PEER_TTL_MS) {
          delete peerTopics[pid];
          continue;
        }
        for (var k = 0; k < entry.topics.length; k++) {
          if (VALID_TOPICS[entry.topics[k]]) set[entry.topics[k]] = true;
        }
      }
      var out = Object.keys(set);
      out.sort();
      return out;
    }

    function dispatchEvent(topic, eventName, data) {
      var list = subscribers[topic];
      if (!list || !list.length) return;
      var snap = list.slice();
      for (var i = 0; i < snap.length; i++) {
        var l = snap[i];
        if (l && typeof l.onEvent === 'function') {
          try { l.onEvent(eventName, data); } catch (_) {}
        }
      }
    }

    function dispatchStatus(isOpen) {
      connected = !!isOpen;
      var keys = Object.keys(subscribers);
      for (var i = 0; i < keys.length; i++) {
        var list = subscribers[keys[i]];
        if (!list || !list.length) continue;
        var snap = list.slice();
        for (var j = 0; j < snap.length; j++) {
          var l = snap[j];
          if (!l) continue;
          try {
            if (isOpen && typeof l.onOpen === 'function') l.onOpen();
            else if (!isOpen && typeof l.onError === 'function') l.onError();
          } catch (_) {}
        }
      }
    }

    function postMsg(msg) {
      if (!channel) return;
      try { channel.postMessage(msg); } catch (_) {}
    }

    function closeES() {
      if (reconnectTimer) {
        clearTimeout(reconnectTimer);
        reconnectTimer = null;
      }
      if (es) {
        try { es.close(); } catch (_) {}
        es = null;
      }
      activeTopicsKey = '';
      connected = false;
    }

    function connectLeaderES(topics) {
      if (closed || !isLeader) return;
      var ES = env.EventSource || (typeof EventSource !== 'undefined' ? EventSource : null);
      if (!ES) return;

      if (!topics.length) {
        closeES();
        return;
      }

      var key = topics.join(',');
      if (es && activeTopicsKey === key && es.readyState !== 2) {
        return;
      }

      closeES();
      activeTopicsKey = key;
      var url = '/api/events?topics=' + encodeURIComponent(key);
      var current;
      try {
        current = new ES(url, { withCredentials: true });
      } catch (_) {
        current = new ES(url);
      }
      es = current;

      current.onopen = function () {
        if (es !== current || closed) return;
        reconnectDelay = 1000;
        if (reconnectTimer) {
          clearTimeout(reconnectTimer);
          reconnectTimer = null;
        }
        dispatchStatus(true);
        postMsg({ kind: 'status', tabId: tabId, connected: true });
      };

      for (var i = 0; i < NAMED_EVENTS.length; i++) {
        (function (topic, evName) {
          var wireName = topic + ':' + evName;
          current.addEventListener(wireName, function (ev) {
            if (es !== current || closed) return;
            var payload = ev && ev.data != null ? ev.data : '';
            dispatchEvent(topic, evName, payload);
            postMsg({ kind: 'event', tabId: tabId, topic: topic, event: evName, data: payload });
          });
        })(NAMED_EVENTS[i][0], NAMED_EVENTS[i][1]);
      }

      current.onerror = function () {
        if (es !== current) return;
        try { current.close(); } catch (_) {}
        es = null;
        activeTopicsKey = '';
        dispatchStatus(false);
        postMsg({ kind: 'status', tabId: tabId, connected: false });
        if (!closed && isLeader && !reconnectTimer) {
          var wait = reconnectDelay;
          reconnectDelay = Math.min(30000, reconnectDelay * 2);
          reconnectTimer = setTimeout(function () {
            reconnectTimer = null;
            if (!closed && isLeader) {
              connectLeaderES(unionTopicList());
            }
          }, wait);
        }
      };
    }

    function scheduleSync() {
      if (closed) return;
      if (syncTimer) return;
      syncTimer = setTimeout(function () {
        syncTimer = null;
        if (closed) return;
        var own = localTopicList();
        if (isLeader) {
          connectLeaderES(unionTopicList());
        } else {
          postMsg({ kind: 'topics', tabId: tabId, topics: own });
        }
      }, 25);
    }

    function ensureTransport() {
      if (electionStarted || closed) return;
      electionStarted = true;

      var BC = env.BroadcastChannel || (typeof BroadcastChannel !== 'undefined' ? BroadcastChannel : null);
      var nav = env.navigator || (typeof navigator !== 'undefined' ? navigator : null);
      var locks = nav && nav.locks && typeof nav.locks.request === 'function' ? nav.locks : null;

      if (BC && locks) {
        try {
          channel = new BC(CHANNEL_NAME);
          channel.onmessage = function (ev) {
            var msg = ev && ev.data;
            if (!msg || msg.tabId === tabId || closed) return;
            if (msg.kind === 'event') {
              if (!isLeader) dispatchEvent(msg.topic, msg.event, msg.data);
            } else if (msg.kind === 'status') {
              if (!isLeader) dispatchStatus(!!msg.connected);
            } else if (msg.kind === 'who') {
              postMsg({ kind: 'topics', tabId: tabId, topics: localTopicList() });
            } else if (msg.kind === 'topics') {
              if (isLeader) {
                peerTopics[msg.tabId] = {
                  topics: Array.isArray(msg.topics) ? msg.topics : [],
                  ts: Date.now(),
                };
                scheduleSync();
              }
            } else if (msg.kind === 'bye') {
              if (peerTopics[msg.tabId]) {
                delete peerTopics[msg.tabId];
                if (isLeader) scheduleSync();
              }
            }
          };

          // Announce our topics immediately to any existing leader and keep alive via heartbeat.
          postMsg({ kind: 'topics', tabId: tabId, topics: localTopicList() });
          if (!peerHeartbeatTimer) {
            peerHeartbeatTimer = setInterval(function () {
              if (closed || isLeader) return;
              var own = localTopicList();
              if (own.length > 0) {
                postMsg({ kind: 'topics', tabId: tabId, topics: own });
              }
            }, PEER_HEARTBEAT_MS);
          }

          locks.request(LOCK_NAME, function () {
            return new Promise(function (resolve) {
              releaseLock = resolve;
              if (closed) {
                resolve();
                return;
              }
              isLeader = true;
              if (peerHeartbeatTimer) {
                clearInterval(peerHeartbeatTimer);
                peerHeartbeatTimer = null;
              }
              postMsg({ kind: 'who', tabId: tabId });
              scheduleSync();
            });
          }).catch(function () {
            if (!closed && !isLeader) {
              isLeader = true;
              scheduleSync();
            }
          });
          return;
        } catch (_) {
          // Fall through to single-tab mode.
        }
      }

      isLeader = true;
      scheduleSync();
    }

    function subscribe(topic, listener) {
      if (!VALID_TOPICS[topic] || !listener) return function () {};
      if (closed) closed = false;
      if (!subscribers[topic]) subscribers[topic] = [];
      if (subscribers[topic].indexOf(listener) < 0) {
        subscribers[topic].push(listener);
      }
      ensureTransport();
      scheduleSync();
      if (connected && typeof listener.onOpen === 'function') {
        try { listener.onOpen(); } catch (_) {}
      }
      return function unsubscribe() {
        var list = subscribers[topic];
        if (!list) return;
        var idx = list.indexOf(listener);
        if (idx >= 0) list.splice(idx, 1);
        scheduleSync();
      };
    }

    function close() {
      closed = true;
      if (syncTimer) {
        clearTimeout(syncTimer);
        syncTimer = null;
      }
      if (peerHeartbeatTimer) {
        clearInterval(peerHeartbeatTimer);
        peerHeartbeatTimer = null;
      }
      closeES();
      postMsg({ kind: 'bye', tabId: tabId });
      if (channel) {
        try { channel.close(); } catch (_) {}
        channel = null;
      }
      if (releaseLock) {
        try { releaseLock(); } catch (_) {}
        releaseLock = null;
      }
      isLeader = false;
      electionStarted = false;
    }

    function isConnected() {
      return connected;
    }

    if (env && typeof env.addEventListener === 'function') {
      env.addEventListener('beforeunload', close);
      env.addEventListener('pagehide', close);
    }

    return {
      subscribe: subscribe,
      close: close,
      isConnected: isConnected,
      _getActiveTopics: function () { return unionTopicList(); },
      _isLeader: function () { return isLeader; },
    };
  }

  var defaultHub = createHub(win);
  defaultHub.createHub = createHub;
  return defaultHub;
});
