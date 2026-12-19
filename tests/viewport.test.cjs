const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const test = require('node:test');
const source = fs.readFileSync('viewport.go', 'utf8').split('`')[1];

function boot(options = {}) {
  const events = [], frames = [], listeners = {}, storage = new Map();
  const location = { pathname: '/dashboard/home' };
  const window = {
    innerWidth: 402, innerHeight: 874, screen: {width: 430, height: 932},
    devicePixelRatio: 3, crypto: {randomUUID: () => 'random-profile'},
    umami: {track: cb => events.push(cb({url: '/?secret', referrer: '/?secret'}))},
    requestAnimationFrame: fn => frames.push(fn),
    addEventListener: (name, fn) => listeners[name] = fn,
  };
  const history = {
    pushState: (_a, _b, path) => location.pathname = path,
    replaceState: (_a, _b, path) => location.pathname = path,
  };
  const ctx = {window, history, location, navigator: {doNotTrack: options.dnt || '0'},
    document: {currentScript: {dataset: {paths: '["/dashboard"]', excluded:'["/dashboard/private"]', event:'dashboard_view', device:'true', dnt:'true'}, getAttribute: () => '/_umami/client.js'}},
    localStorage: {getItem: key => storage.get(key), setItem: (key,value) => storage.set(key,value)}};
  vm.runInNewContext(source, ctx);
  const flush = () => { while(frames.length) frames.shift()(); };
  flush();
  return {events, history, location, listeners, window, flush, ctx};
}

test('initial view, SPA navigation, deduplication, exclusion and back', () => {
  const b = boot();
  assert.equal(b.events.length, 1);
  assert.equal(b.events[0].name, 'dashboard_view');
  assert.equal(b.events[0].url, '/dashboard/home');
  assert.equal(b.events[0].referrer, '');
  assert.equal(b.events[0].data.viewport, '402x874');
  assert.equal(b.events[0].data.screen, '430x932');
  assert.equal(b.events[0].data.device_id, 'random-profile');
  b.history.replaceState(null, '', '/dashboard/home'); b.flush();
  assert.equal(b.events.length, 1);
  b.history.pushState(null, '', '/dashboard/next'); b.flush();
  b.history.pushState(null, '', '/dashboard/private'); b.flush();
  b.history.pushState(null, '', '/dashboard-other'); b.flush();
  assert.equal(b.events.length, 2);
  b.location.pathname = '/dashboard/home'; b.listeners.popstate(); b.flush();
  assert.equal(b.events.length, 3);
  assert.equal(b.events[2].id, b.events[0].id);
  vm.runInNewContext(source,b.ctx); b.flush();
  assert.equal(b.events.length, 3);
});
test('honors DNT', () => assert.equal(boot({dnt:'1'}).events.length, 0));
