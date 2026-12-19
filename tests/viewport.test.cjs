const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const test = require('node:test');
const source = fs.readFileSync('viewport.go', 'utf8').split('`')[1];

function boot(options = {}) {
  const events = [], frames = [], listeners = {}, storage = options.storage || new Map();
  let clock = 0, timeout, interval;
  const location = { pathname: '/dashboard/home' };
  let uuid = options.uuid || 'random-profile';
  const window = {
    innerWidth: 402, innerHeight: 874, screen: {width: 430, height: 932},
    devicePixelRatio: 3, crypto: {randomUUID: () => uuid},
    umami: {track: cb => events.push(cb({url: '/?secret', referrer: '/?secret', title: 'secret title'}))},
    requestAnimationFrame: fn => frames.push(fn),
    performance: {now: () => clock, getEntriesByType: () => [{type: options.nav || "navigate"}]},
    setTimeout: fn => { timeout = fn; return 1; }, clearTimeout: () => { timeout = null; },
    setInterval: fn => { interval = fn; },
    addEventListener: (name, fn) => listeners[name] = fn,
  };
  const history = {
    pushState: (_a, _b, path) => location.pathname = path,
    replaceState: (_a, _b, path) => location.pathname = path,
  };
  let trackerLoad;
  const tracker = window.umami;
  if (options.delayed) delete window.umami;
  const ctx = {window, history, location, navigator: {doNotTrack: options.dnt || '0'},
    document: {hidden:false, addEventListener:(name, fn) => listeners[name] = fn, querySelector: () => ({addEventListener: (_name, cb) => trackerLoad = cb}), currentScript: {dataset: {paths: '["/dashboard"]', excluded:'["/dashboard/private"]', event:'dashboard_view', device:'true', dnt:'true'}, getAttribute: () => '/_umami/client.js'}},
    localStorage: {getItem: key => storage.get(key), setItem: (key,value) => storage.set(key,value), removeItem: key => storage.delete(key)}};
  vm.runInNewContext(source, ctx);
  const flush = () => { while(frames.length) frames.shift()(); };
  flush();
  return {events, history, location, listeners, window, flush, ctx, storage, advance: ms => { clock += ms; }, nextUUID: value => { uuid = value; }, tick: () => interval(), settle: () => { if(timeout) timeout(); }, loadTracker: () => { window.umami = tracker; trackerLoad(); flush(); }};
}

test('initial view, SPA navigation, deduplication, exclusion and back', () => {
  const b = boot();
  assert.equal(b.events.length, 1);
  assert.equal(b.events[0].name, 'dashboard_view');
  assert.equal(b.events[0].url, '/dashboard/home');
  assert.equal(b.events[0].referrer, '');
  assert.equal(b.events[0].title, '');
  assert.equal(b.events[0].data.viewport, '402x874');
  assert.equal(b.events[0].data.dashboard_path, '/dashboard/home');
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

test('profile ID persists across reload; another origin has its own ID', () => {
  const first = boot();
  const next = boot({storage:first.storage, uuid:'different-random'});
  const other = boot({uuid:'other-origin'});
  assert.equal(first.events[0].id, next.events[0].id);
  assert.notEqual(first.events[0].id, other.events[0].id);
});
test('async tracker load leaves application unaffected and records once ready', () => {
  const b = boot({delayed:true});
  assert.equal(b.events.length, 0);
  b.history.pushState(null, '', '/dashboard/later');
  b.loadTracker();
  assert.equal(b.events.length, 1);
  assert.equal(b.events[0].url, '/dashboard/later');
});

test('reload, routes, history and BFCache restoration are identified', () => {
  const b = boot({nav:'reload'});
  assert.equal(b.events[0].data.navigation_type, 'reload');
  b.history.pushState(null, '', '/dashboard/next'); b.flush();
  assert.equal(b.events[1].data.navigation_type, 'route');
  b.location.pathname = '/dashboard/home'; b.listeners.popstate(); b.flush();
  assert.equal(b.events[2].data.navigation_type, 'back_forward');
  b.listeners.pageshow({persisted:true}); b.flush();
  assert.equal(b.events[3].data.navigation_type, 'restore');
});

test('visible time excludes hidden intervals, is separate from view counts', () => {
  const b = boot();
  b.advance(1200);
  b.ctx.document.hidden = true; b.listeners.visibilitychange();
  b.advance(60000); b.tick();
  assert.equal(b.events.length, 2);
  assert.equal(b.events[1].name, 'visible_duration');
  assert.equal(b.events[1].data.visible_ms, 1200);
  b.ctx.document.hidden = false; b.listeners.visibilitychange(); b.settle();
  b.advance(700); b.history.pushState(null, '', '/dashboard/next'); b.flush();
  assert.equal(b.events[2].url, '/dashboard/home');
  assert.equal(b.events[2].data.visible_ms, 700);
  assert.equal(b.events[3].name, 'dashboard_view');
  b.advance(1000); b.listeners.pagehide(); b.listeners.pagehide();
  assert.equal(b.events.filter(e => e.name === 'dashboard_view').length, 2);
  assert.equal(b.events.filter(e => e.name === 'visible_duration').length, 3);
});

test('resize is debounced and separate; includes breakpoint and orientation', () => {
  const b = boot();
  b.window.innerWidth = 800; b.listeners.resize();
  b.window.innerWidth = 1100; b.listeners.resize();
  b.settle();
  assert.equal(b.events.length, 2);
  assert.equal(b.events[1].name, 'viewport_change');
  assert.equal(b.events[1].data.breakpoint, 'large');
  assert.equal(b.events[1].data.orientation, 'landscape');
  b.listeners.resize(); b.settle();
  assert.equal(b.events.length, 2);
});

test('expired ID is rotated and clearing storage resets it', () => {
  const storage = new Map([['traefik-umami:/_umami/client.js', JSON.stringify({id:'old',expires:1})]]);
  const b = boot({storage, uuid:'new'});
  assert.equal(b.events[0].id, 'new');
});

test('always-open kiosk rotates expired and cleared device IDs on next event', () => {
  const b = boot();
  const key = 'traefik-umami:/_umami/client.js';
  b.storage.set(key, JSON.stringify({id:'old',expires:1}));
  b.nextUUID('rotated'); b.advance(1000); b.tick();
  assert.equal(b.events.at(-1).id, 'rotated');
  b.storage.delete(key); b.nextUUID('cleared');
  b.history.pushState(null, '', '/dashboard/next'); b.flush();
  assert.equal(b.events.at(-1).id, 'cleared');
});
