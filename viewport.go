package traefik_umami_plugin

// Kept as a constant for Traefik's interpreted Go plugins. Umami owns transport;
// this adapter adds route, display and visible-time measurements only.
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
    function profileID() {
      if (script.dataset.device !== 'true') return '';
      try {
        var key = 'traefik-umami:' + script.getAttribute('src');
        var epoch = Date.now();
        var saved;
        try { saved = JSON.parse(localStorage.getItem(key) || 'null'); } catch (ignored) {}
        if (saved && typeof saved.id === 'string' && saved.expires > epoch) return saved.id;
        if (window.crypto && typeof window.crypto.randomUUID === 'function') {
          var id = window.crypto.randomUUID();
          localStorage.setItem(key, JSON.stringify({id: id, expires: epoch + 90 * 86400000}));
          return id;
        }
      } catch (error) {
        // Unavailable storage must not break analytics.
      }
      return '';
    }

    function matches(path, prefixes) {
      return prefixes.some(function (prefix) {
        prefix = prefix.replace(/\/+$/, '');
        return path === prefix || path.indexOf(prefix + '/') === 0;
      });
    }
    function allowed(path) {
      try { path = decodeURIComponent(path); } catch (error) { return false; }
      return (!paths.length || matches(path, paths)) && !matches(path, excluded);
    }
    function measure(path) {
      var segments = path.split('/').filter(Boolean);
      var width = window.innerWidth, height = window.innerHeight;
      return {
        dashboard_path: path,
        dashboard: segments[0] || '/',
        view: segments.slice(1).join('/') || 'default',
        viewport: width + 'x' + height,
        viewport_width: width,
        viewport_height: height,
        screen: window.screen.width + 'x' + window.screen.height,
        pixel_ratio: window.devicePixelRatio || 1,
        orientation: width >= height ? 'landscape' : 'portrait',
        breakpoint: width < 600 ? 'small' : width < 1024 ? 'medium' : width < 1440 ? 'large' : 'extra_large'
      };
    }
    function emit(name, path, data) {
      var id = profileID();
      if (id) data.device_id = id;
      try {
        var result = window.umami.track(function (props) {
          var payload = Object.assign({}, props, {
            name: name, url: path, referrer: '', title: '', data: data
          });
          if (id) payload.id = id;
          return payload;
        });
        if (result && typeof result.catch === 'function') result.catch(function () {});
      } catch (error) {
        // Analytics failures must not break navigation.
      }
    }

    var viewEvent = script.dataset.event || 'page_view';
    var lastPath = null, current = null, visibleSince = null, pending = false;
    var navigation = 'initial', resizeTimer;
    var entries = window.performance && window.performance.getEntriesByType &&
      window.performance.getEntriesByType('navigation');
    if (entries && entries.length) {
      if (entries[0].type === 'reload') navigation = 'reload';
      else if (entries[0].type === 'back_forward') navigation = 'back_forward';
    }
    function now() { return window.performance.now(); }
    function beginVisible() {
      if (current && !document.hidden && visibleSince === null) visibleSince = now();
    }
    function finishVisible() {
      if (visibleSince === null || !current) return;
      var duration = Math.min(300000, Math.max(0, Math.round(now() - visibleSince)));
      visibleSince = null;
      if (duration > 0) emit('visible_duration', lastPath,
        Object.assign({}, current, {visible_ms: duration}));
    }
    function track() {
      pending = false;
      var path = location.pathname;
      if (path === lastPath && navigation !== 'restore') return;
      finishVisible();
      lastPath = path;
      current = allowed(path) ? measure(path) : null;
      if (current) emit(viewEvent, path, Object.assign({}, current, {navigation_type: navigation}));
      navigation = 'route';
      beginVisible();
    }
    function schedule(type) {
      if (!pending || type !== 'route') navigation = type;
      if (!pending) {
        pending = true;
        window.requestAnimationFrame(track);
      }
    }
    function resize() {
      window.clearTimeout(resizeTimer);
      resizeTimer = window.setTimeout(function () {
        if (!current || lastPath !== location.pathname || document.hidden) return;
        var next = measure(lastPath);
        if (next.viewport === current.viewport && next.screen === current.screen &&
            next.pixel_ratio === current.pixel_ratio) return;
        finishVisible();
        current = next;
        emit('viewport_change', lastPath, Object.assign({}, current));
        beginVisible();
      }, 250);
    }

    ['pushState', 'replaceState'].forEach(function (name) {
      var original = history[name];
      history[name] = function () {
        var result = original.apply(this, arguments);
        schedule('route');
        return result;
      };
    });
    window.addEventListener('popstate', function () { schedule('back_forward'); });
    window.addEventListener('resize', resize);
    document.addEventListener('visibilitychange', function () {
      if (document.hidden) finishVisible();
      else {
        beginVisible();
        resize();
      }
    });
    window.addEventListener('pagehide', finishVisible);
    window.addEventListener('pageshow', function (event) {
      if (event.persisted) schedule('restore');
    });
    // Report long visible intervals without confusing them with page views;
    // no background events or idle/activity surveillance.
    window.setInterval(function () { finishVisible(); beginVisible(); }, 60000);
    schedule(navigation);
  }

  if (window.umami && typeof window.umami.track === 'function') {
    start();
  } else {
    var tracker = document.querySelector('script[data-traefik-umami-tracker]');
    if (tracker) tracker.addEventListener('load', start, {once: true});
  }
})();
`
