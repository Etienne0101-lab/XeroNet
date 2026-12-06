/* NGP-FI node UI — plain fetch() polling every 5 s, no framework, no
   build step, no external fonts or CDN (the page must work with all
   uplinks down). A failed fetch renders its section as "unavailable
   (daemon state: <error>)" — never a stale value presented as live;
   each section shows its updated_at. */
(function () {
  'use strict';

  function el(id) { return document.getElementById(id); }
  function section(id) { return document.querySelector('#' + id + ' .body'); }
  function updated(id, ts) {
    var u = document.querySelector('#' + id + ' .updated');
    if (u) u.textContent = ts ? ('updated: ' + ts) : '';
  }
  function unavailable(id, err) {
    section(id).textContent = 'unavailable (daemon state: ' + err + ')';
  }
  function esc(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
    });
  }

  function get(path) {
    return fetch(path).then(function (resp) {
      return resp.json().then(function (env) {
        if (!resp.ok) throw new Error(env.message || ('HTTP ' + resp.status));
        return env;
      });
    });
  }

  function renderHealth(env) {
    var d = env.data || {};
    var html = '<p>overall: <strong>' + esc(d.overall || '?') + '</strong> ' +
      '(provisioned: ' + esc(String(d.provisioned)) + ')</p><ul>';
    (d.nodes || []).forEach(function (n) {
      html += '<li>' + esc(n.id) + ' (' + esc(n.role) + '): <strong>' + esc(n.state) +
        '</strong> — ' + esc(n.detail || '') + '</li>';
    });
    section('health').innerHTML = html + '</ul>';
    updated('health', (d.updated_at || ''));
  }

  function renderUplink(env) {
    var d = env.data || {};
    var html = '<p>active: <strong>' + esc(d.active || '?') + '</strong> via ' +
      esc(d.p1_source || '?') + ' — ' + esc(String(d.transitions || 0)) +
      ' transition(s), DTN ' + (d.dtn_enabled ? 'enabled' : 'disabled') + '</p><ul>';
    (d.tiers || []).forEach(function (t) {
      html += '<li>' + esc(t.tier) + ' (' + esc(t.name || '') + '): ' + esc(t.health) +
        ' — latency ' + esc(String(t.latency_ms)) + ' ms</li>';
    });
    section('uplink').innerHTML = html + '</ul>';
  }

  function renderOptimizer(env) {
    var d = env.data || {};
    if (!d.enabled && !d.candidates) { section('optimizer').textContent = 'optimizer disabled / no state yet'; return; }
    var html = '<p>enabled: ' + esc(String(d.enabled)) + ' — decision: ' +
      esc(d.decision || '—') + ' — selected: ' + esc(d.selected_ssid || 'none') + '</p><ul>';
    (d.candidates || []).forEach(function (c) {
      html += '<li>' + esc(c.ssid) + ' (' + esc(c.kind) + '): score ' + esc(String(c.score)) +
        ' — ' + (c.eligible ? 'eligible' : 'INELIGIBLE: ' + esc(c.reason || '')) +
        ' — ' + esc(String(c.signal_dbm)) + ' dBm, ' + esc(String(c.latency_ms)) +
        ' ms, portal ' + esc(c.portal) + '</li>';
    });
    section('optimizer').innerHTML = html + '</ul>';
    updated('optimizer', d.updated_at || '');
  }

  function renderDTN(env) {
    var d = env.data || {};
    var html = '<p>total: <strong>' + esc(String(d.total || 0)) + '</strong> — oldest ' +
      esc(d.oldest_id || '—') + ' (' + esc(String(d.oldest_age_s || 0)) + 's) — enqueued ' +
      esc(String(d.enqueued_total || 0)) + ', flushed ' + esc(String(d.flushed_total || 0)) + '</p><ul>';
    (d.bundles || []).forEach(function (b) {
      html += '<li>' + esc(b.id) + ' (' + esc(b.priority) + '): ' + esc(String(b.bytes)) +
        ' bytes → ' + esc(b.destination) + '</li>';
    });
    section('dtn').innerHTML = html + '</ul>';
  }

  function renderDeadmesh(env) {
    var d = env.data || {};
    section('deadmesh').textContent = d.active
      ? ('ACTIVE on ' + d.listening + ' (tier ' + (d.tier || '?') + ', ' + (d.sessions || 0) + ' session(s))')
      : 'inactive';
  }

  function renderAlerts(env) {
    var d = env.data || {};
    var firing = d.firing || [];
    if (firing.length === 0) { section('alerts').textContent = 'no alerts firing'; return; }
    var html = '<ul>';
    firing.forEach(function (a) {
      html += '<li><strong>' + esc(a.alert) + '</strong> (' + esc(a.severity) + ') since ' +
        esc(a.since) + ' — ' + esc(a.detail || '') + '</li>';
    });
    section('alerts').innerHTML = html + '</ul>';
    updated('alerts', d.updated_at || '');
  }

  function refresh() {
    get('/api/v1/version').then(function (env) {
      el('header-info').textContent = 'version ' + (env.data.version || '?') + ' — ' +
        (env.data.os || '') + '/' + (env.data.arch || '');
    }).catch(function (e) { el('header-info').textContent = 'unavailable (daemon state: ' + e.message + ')'; });
    get('/api/v1/health').then(renderHealth).catch(function (e) { unavailable('health', e.message); });
    get('/api/v1/uplink/status').then(renderUplink).catch(function (e) { unavailable('uplink', e.message); });
    get('/api/v1/optimizer/status').then(renderOptimizer).catch(function (e) { unavailable('optimizer', e.message); });
    get('/api/v1/dtn/queue').then(renderDTN).catch(function (e) { unavailable('dtn', e.message); });
    get('/api/v1/deadmesh/status').then(renderDeadmesh).catch(function (e) { unavailable('deadmesh', e.message); });
    get('/api/v1/alerts').then(renderAlerts).catch(function (e) { unavailable('alerts', e.message); });
  }

  function post(path, body) {
    return fetch(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body || {})
    }).then(function (resp) {
      return resp.json().then(function (env) {
        if (!resp.ok) throw new Error(env.message || ('HTTP ' + resp.status));
        return env;
      });
    });
  }

  function wire(id, fn) {
    var b = el(id);
    if (!b) return;
    b.addEventListener('click', function () {
      if (!window.confirm('Are you sure?')) return;
      fn().then(function (env) {
        el('action-result').textContent = env.message || 'done';
        refresh();
      }).catch(function (e) {
        el('action-result').textContent = 'failed: ' + e.message;
      });
    });
  }

  wire('failover-p2', function () { return post('/api/v1/uplink/failover', { tier: 'p2' }); });
  wire('failover-p1', function () { return post('/api/v1/uplink/failover', { tier: 'p1' }); });
  wire('dtn-flush', function () { return post('/api/v1/dtn/flush', {}); });

  refresh();
  setInterval(refresh, 5000);
})();
