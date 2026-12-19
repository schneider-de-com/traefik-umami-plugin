package traefik_umami_plugin

// Kept as a constant so this also works with Traefik's interpreted Go plugins.
// The official Umami tracker handles transmission; this adapter only adds event data.
const viewportScript = `
(function () {
  'use strict';
  var script = document.currentScript;
  if (!script || window.__traefikUmamiViewport) return;
  if (script.dataset.dnt === 'true' &&
      (navigator.doNotTrack === '1' || navigator.globalPrivacyControl === true)) return;
  window.__traefikUmamiViewport = true;
  function start() {
  if (!window.umami || typeof window.umami.track !== 'function') return;

  var paths = JSON.parse(script.dataset.paths || '[]') || [];
  var excluded = JSON.parse(script.dataset.excluded || '[]') || [];
  var id = '';
  if (script.dataset.device === 'true') {
    try {
      var key = 'traefik-umami:' + script.getAttribute('src');
      id = localStorage.getItem(key) || '';
      if (!id && window.crypto && typeof window.crypto.randomUUID === 'function') {
        id = window.crypto.randomUUID();
        localStorage.setItem(key, id);
      }
    } catch (error) {
      // Storage may be disabled; anonymous tracking still works.
      id = '';
    }
  }

  function matches(path, prefixes) {
    return prefixes.some(function (prefix) {
      prefix = prefix.replace(/\/+$/, '');
      return path === prefix || path.indexOf(prefix + '/') === 0;
    });
  }

  var lastPath = null;
  var pending = false;
  function track() {
    pending = false;
    var path = location.pathname;
    if (path === lastPath) return;
    lastPath = path;
    if ((paths.length && !matches(path, paths)) || matches(path, excluded)) return;
    var segments = path.split('/').filter(Boolean);
    var data = {
      dashboard: segments[0] || '/',
      view: segments.slice(1).join('/') || 'default',
      viewport: window.innerWidth + 'x' + window.innerHeight,
      viewport_width: window.innerWidth,
      viewport_height: window.innerHeight,
      screen: window.screen.width + 'x' + window.screen.height,
      pixel_ratio: window.devicePixelRatio || 1,
      orientation: window.innerWidth >= window.innerHeight ? 'landscape' : 'portrait'
    };
    if (id) data.device_id = id;
    try {
      var result = window.umami.track(function (props) {
        var payload = Object.assign({}, props, {
          name: script.dataset.event || 'page_view', url: path, referrer: '', title: '', data: data
        });
        if (id) payload.id = id;
        return payload;
      });
      if (result && typeof result.catch === 'function') result.catch(function () {});
    } catch (error) {
      // Analytics failures must not break navigation.
    }
  }

  function schedule() {
    if (!pending) {
      pending = true;
      window.requestAnimationFrame(track);
    }
  }

  ['pushState', 'replaceState'].forEach(function (name) {
    var original = history[name];
    history[name] = function () {
      var result = original.apply(this, arguments);
      schedule();
      return result;
    };
  });
  window.addEventListener('popstate', schedule);
  window.addEventListener('pageshow', function (event) {
    if (event.persisted) {
      lastPath = null;
      schedule();
    }
  });
  schedule();
  }

  // Both external scripts are async: an unavailable Umami must not delay
  // DOMContentLoaded or the application's initialization.
  if (window.umami && typeof window.umami.track === 'function') {
    start();
  } else {
    var tracker = document.querySelector('script[data-traefik-umami-tracker]');
    if (tracker) tracker.addEventListener('load', start, {once: true});
  }
})();
`
