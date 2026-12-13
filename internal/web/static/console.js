// mcpkg dashboard: a small client for /api/v1. No framework and no inline
// script (the CSP allows only same-origin script files). Every value from the
// API is inserted as text, never parsed as markup.
//
// Messages have fixed places: a form's error sits right under that form (or
// inside its dialog), and the outcome of a one-click action is a toast at the
// top of the screen.
'use strict';
(function () {
  const app = document.getElementById('app');
  if (!app) return;
  const SITE = document.title.split(' · ').pop() || 'mcpkg';

  /* ---------- API ---------- */

  const sentence = (s) => {
    s = String(s || '').trim();
    if (!s) return 'Something went wrong.';
    const words = { endpoint_url: 'endpoint URL', header_name: 'header name', principal_id: 'member', group_id: 'group',
      gateway_id: 'gateway', connection_id: 'connection', tool_mode: 'tool listing', daily_limit: 'daily limit' };
    s = s.replace(/\b[a-z]+_[a-z_]+\b/g, (w) => words[w] || w);
    s = s[0].toUpperCase() + s.slice(1);
    return /[.!?]$/.test(s) ? s : s + '.';
  };

  async function api(method, path, body) {
    const opts = { method, credentials: 'same-origin', headers: { Accept: 'application/json' } };
    if (method !== 'GET') {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body || {});
    }
    let res;
    try {
      res = await fetch('/api/v1' + path, opts);
    } catch (e) {
      throw new Error('Network error. Check your connection and try again.');
    }
    if (res.status === 204) return null;
    let data = null;
    try { data = await res.json(); } catch (e) { /* not JSON */ }
    if (res.status === 401) {
      location.href = '/signin?next=' + encodeURIComponent(location.pathname);
      throw new Error('Please sign in again.');
    }
    if (!res.ok) throw new Error(sentence((data && data.error) || 'Request failed (HTTP ' + res.status + ')'));
    return data;
  }

  /* ---------- DOM helpers ---------- */

  function h(tag, attrs, ...kids) {
    const el = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v == null || v === false) continue;
      if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
      else if (k === 'class') el.className = v;
      else if (k === 'value') el.value = v;
      else el.setAttribute(k, v === true ? '' : String(v));
    }
    for (const kid of kids.flat(Infinity)) {
      if (kid == null || kid === false) continue;
      el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
    }
    return el;
  }

  const SVG = 'http://www.w3.org/2000/svg';
  const C = (cx, cy, r) => 'M' + (cx - r) + ' ' + cy + 'a' + r + ' ' + r + ' 0 1 0 ' + 2 * r + ' 0a' + r + ' ' + r + ' 0 1 0 ' + -2 * r + ' 0';
  const ICONS = {
    overview: ['M4 4h6v7H4z', 'M14 4h6v4h-6z', 'M14 12h6v8h-6z', 'M4 15h6v5H4z'],
    plug: ['M9 3v5', 'M15 3v5', 'M6 8h12v3a6 6 0 0 1-12 0z', 'M12 17v4'],
    gateway: [C(12, 5, 2.5), 'M12 7.5V15', 'M5 15.5V14a2 2 0 0 1 2-2h10a2 2 0 0 1 2 2v1.5', C(5, 18, 2.5), C(12, 18, 2.5), C(19, 18, 2.5)],
    shield: ['M12 3l7 3v5c0 5-3.5 8.5-7 10-3.5-1.5-7-5-7-10V6z', 'M9 12l2 2 4-4'],
    key: [C(7.5, 15.5, 3.5), 'M10 13l9-9', 'M15.5 7.5l2.5 2.5', 'M18 5l2 2'],
    chart: ['M3 3v18h18', 'M8 16v-5', 'M13 16V7', 'M18 16v-3'],
    settings: ['M4 7h9', 'M17 7h3', C(15, 7, 2), 'M4 17h3', 'M11 17h9', C(9, 17, 2)],
    users: [C(9, 8, 3.5), 'M2.5 20a6.5 6.5 0 0 1 13 0', 'M16 4.6a3.5 3.5 0 0 1 0 6.8', 'M18.5 14.2a6.5 6.5 0 0 1 3 5.8'],
    plus: ['M12 5v14', 'M5 12h14'],
    copy: ['M9 9h11v11H9z', 'M5 15H4V4h11v1'],
    check: ['M5 12.5l4.5 4.5L19 7.5'],
    x: ['M6 6l12 12', 'M18 6L6 18'],
    alert: [C(12, 12, 9), 'M12 7.5V13', 'M12 16.5v.5'],
    info: [C(12, 12, 9), 'M12 11v5.5', 'M12 7.5v.5'],
    ok: [C(12, 12, 9), 'M8.5 12.5l2.5 2.5 4.5-5'],
    chevrons: ['M8 9l4-4 4 4', 'M8 15l4 4 4-4'],
    chevronRight: ['M9 6l6 6-6 6'],
    logout: ['M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4', 'M16 17l5-5-5-5', 'M21 12H9'],
    lock: ['M5 11h14v10H5z', 'M8 11V7a4 4 0 0 1 8 0v4'],
    workspace: ['M3 21h18', 'M5 21V8l7-5 7 5v13', 'M9 21v-6h6v6'],
    activity: ['M3 12h4l3-8 4 16 3-8h4'],
    terminal: ['M4 17l6-5-6-5', 'M12 19h8'],
    apps: ['M4 4h7v7H4z', 'M13 4h7v7h-7z', 'M4 13h7v7H4z', 'M16.5 13v7', 'M13 16.5h7'],
    inbox: ['M3 13h5l2 3h4l2-3h5', 'M5.5 5h13L21 13v6H3v-6z'],
  };
  function icon(name, extra) {
    const s = document.createElementNS(SVG, 'svg');
    const attrs = { viewBox: '0 0 24 24', fill: 'none', stroke: 'currentColor', 'stroke-width': '2', 'stroke-linecap': 'round', 'stroke-linejoin': 'round', 'aria-hidden': 'true', focusable: 'false', class: 'icon' + (extra ? ' ' + extra : '') };
    for (const [k, v] of Object.entries(attrs)) s.setAttribute(k, v);
    for (const d of ICONS[name] || []) {
      const p = document.createElementNS(SVG, 'path');
      p.setAttribute('d', d);
      s.append(p);
    }
    return s;
  }

  // mark draws the round, abstract badge of a workspace or a person: two to
  // four flat shapes in the theme's greys. A hash of the seed picks the shapes,
  // the turn and the tone, so the same workspace or person always gets the same
  // badge. It is decorative: the name is always written next to it.
  const MARKS = [
    [['rect', { x: 0, y: 0, width: 16, height: 32, class: 'm1' }], ['circle', { cx: 16, cy: 16, r: 7, class: 'm2' }]],
    [['circle', { cx: 0, cy: 32, r: 22, class: 'm1' }], ['circle', { cx: 23, cy: 9, r: 4, class: 'm2' }]],
    [['circle', { cx: 12, cy: 12, r: 8, class: 'm2' }], ['circle', { cx: 20, cy: 20, r: 8, class: 'm1' }]],
    [['rect', { x: 0, y: 0, width: 11, height: 32, class: 'm1' }], ['rect', { x: 11, y: 0, width: 10, height: 32, class: 'm2' }]],
    [['path', { d: 'M4 32a12 12 0 0 1 24 0z', class: 'm1' }], ['circle', { cx: 16, cy: 9, r: 4, class: 'm2' }]],
    [['path', { d: 'M0 0h32L0 32z', class: 'm1' }], ['circle', { cx: 22, cy: 22, r: 5, class: 'm2' }]],
    [['circle', { cx: 10, cy: 10, r: 4.5, class: 'm1' }], ['circle', { cx: 22, cy: 22, r: 4.5, class: 'm1' }],
      ['circle', { cx: 22, cy: 10, r: 4.5, class: 'm2' }], ['circle', { cx: 10, cy: 22, r: 4.5, class: 'm2' }]],
    [['path', { d: 'M16 3l13 13-13 13L3 16z', class: 'm1' }], ['circle', { cx: 16, cy: 16, r: 4, class: 'm3' }]],
  ];
  function mark(seed, size) {
    let n = 2166136261;
    for (const ch of String(seed || '?')) n = Math.imul(n ^ ch.codePointAt(0), 16777619) >>> 0;
    const svg = document.createElementNS(SVG, 'svg');
    svg.setAttribute('viewBox', '0 0 32 32');
    svg.setAttribute('focusable', 'false');
    const g = document.createElementNS(SVG, 'g');
    g.setAttribute('transform', 'rotate(' + ((n >>> 3) % 4) * 90 + ' 16 16)');
    for (const [tag, attrs] of MARKS[n % MARKS.length]) {
      const el = document.createElementNS(SVG, tag);
      for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
      g.append(el);
    }
    svg.append(g);
    return h('span', { class: 'avatar mark tone-' + ((n >>> 5) % 3) + (size ? ' ' + size : ''), 'aria-hidden': 'true' }, svg);
  }

  /* ---------- Formatting ---------- */

  const dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' });
  const dateOnly = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium' });
  const dayUTC = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeZone: 'UTC' });
  const numbers = new Intl.NumberFormat();
  const fmtDateTime = (s) => (s ? dateTime.format(new Date(s)) : '—');
  const fmtDate = (s) => (s ? dateOnly.format(new Date(s)) : '—');
  const fmtDay = (s) => (s ? dayUTC.format(new Date(s + 'T00:00:00Z')) : '—');
  const fmtNum = (n) => numbers.format(n || 0);
  const cap = (s) => (s ? String(s)[0].toUpperCase() + String(s).slice(1) : '');
  const plural = (n, word) => n + ' ' + word + (n === 1 ? '' : 's');
  const money = (cents) => 'US$' + (cents / 100).toFixed(0);
  const daysLeft = (s) => Math.max(0, Math.ceil((new Date(s).getTime() - Date.now()) / 86400000));
  const hoursLeft = (s) => {
    const n = Math.round((new Date(s).getTime() - Date.now()) / 3600000);
    return n >= 1 ? plural(n, 'hour') : 'under an hour';
  };
  function ago(s) {
    if (!s) return 'Never';
    const min = (Date.now() - new Date(s).getTime()) / 60000;
    if (min < 1) return 'Just now';
    if (min < 60) return Math.round(min) + ' min ago';
    if (min < 1440) return Math.round(min / 60) + ' h ago';
    if (min < 43200) return plural(Math.round(min / 1440), 'day') + ' ago';
    return fmtDate(s);
  }
  const providerName = (p) => ({ github: 'GitHub', google: 'Google' })[p] || cap(p);
  const planTitle = (p) => (p.state === 'trial' ? 'Free trial' : p.state === 'active' ? 'Active' : 'Lapsed');
  const planKind = (p) => (p.state === 'trial' ? 'accent' : p.state === 'active' ? 'ok' : 'bad');

  /* ---------- Components ---------- */

  const toasts = h('div', { class: 'toasts', 'aria-live': 'polite' });
  document.body.append(toasts);
  function toast(msg, kind) {
    const bad = kind === 'bad';
    const t = h('div', { class: 'toast ' + (bad ? 'bad' : 'ok'), role: bad ? 'alert' : 'status' },
      icon(bad ? 'alert' : 'ok'), h('div', { class: 'toast-msg' }, msg),
      h('button', { type: 'button', class: 'toast-close', 'aria-label': 'Dismiss', onclick: () => t.remove() }, icon('x')));
    toasts.append(t);
    setTimeout(() => t.remove(), bad ? 9000 : 3500);
  }

  // errorBox is the inline error shown right under a form.
  function errorBox() {
    const el = h('div', { class: 'alert bad', role: 'alert', hidden: true });
    return {
      el,
      show(msg) { el.replaceChildren(icon('alert'), h('p', {}, msg)); el.hidden = false; },
      clear() { el.hidden = true; el.replaceChildren(); },
    };
  }

  async function busy(button, fn) {
    if (!button) return fn();
    button.disabled = true;
    button.setAttribute('aria-busy', 'true');
    try { return await fn(); } finally {
      button.disabled = false;
      button.removeAttribute('aria-busy');
    }
  }

  function btn(label, o) {
    o = o || {};
    return h('button', { type: o.type || 'button', class: 'btn' + (o.kind ? ' ' + o.kind : '') + (o.size ? ' ' + o.size : ''), onclick: o.onclick, title: o.title, 'aria-label': o.aria, disabled: o.disabled },
      o.ic ? icon(o.ic) : null, label ? h('span', {}, label) : null);
  }
  const linkBtn = (label, href, kind, ic) => h('a', { class: 'btn ' + (kind || 'secondary') + ' sm', href }, label, ic ? icon(ic) : null);
  const pill = (text, kind, dot) => h('span', { class: 'pill' + (kind ? ' ' + kind : '') + (dot ? ' dot' : '') }, text);
  const muted = (text) => h('span', { class: 'muted' }, text);

  let seq = 0;
  function field(label, control, o) {
    o = o || {};
    if (!control.id) control.id = 'f' + (++seq);
    return h('div', { class: 'field' },
      h('label', { class: 'field-label', for: control.id }, label, o.optional ? h('span', { class: 'opt' }, ' (optional)') : null),
      control, o.hint ? h('p', { class: 'field-hint' }, o.hint) : null);
  }
  const block = (label, node, hint) => h('div', { class: 'field' }, h('span', { class: 'field-label' }, label), node, hint ? h('p', { class: 'field-hint' }, hint) : null);
  const input = (name, attrs) => h('input', Object.assign({ name, class: 'input', autocomplete: 'off' }, attrs || {}));
  function select(name, options, o) {
    o = o || {};
    return h('select', { name, class: 'input', required: o.required },
      o.placeholder != null ? h('option', { value: '' }, o.placeholder) : null,
      options.map(([v, t]) => h('option', { value: v, selected: o.value != null && String(v) === String(o.value) }, t)));
  }
  const radio = (name, value, checked) => h('input', { type: 'radio', name, value, checked });
  const segRadio = (name, value, label, checked) => h('label', {}, radio(name, value, checked), label);
  const choice = (name, value, title, text, checked) => h('label', { class: 'choice' }, radio(name, value, checked), h('span', {}, h('b', {}, title), h('small', {}, text)));

  function copyField(text, what) {
    const code = h('code', { tabindex: '0' }, text);
    const button = h('button', { type: 'button', 'aria-label': 'Copy ' + (what || 'value') }, icon('copy'), h('span', {}, 'Copy'));
    button.addEventListener('click', async () => {
      try {
        await navigator.clipboard.writeText(text);
      } catch (e) {
        const range = document.createRange();
        range.selectNodeContents(code);
        const sel = window.getSelection();
        sel.removeAllRanges();
        sel.addRange(range);
        try { document.execCommand('copy'); } catch (e2) { /* the text stays selected */ }
      }
      button.replaceChildren(icon('check'), h('span', {}, 'Copied'));
      setTimeout(() => button.replaceChildren(icon('copy'), h('span', {}, 'Copy')), 1500);
    });
    return h('div', { class: 'copy-field' }, code, button);
  }

  function dtable(cols, rows, label) {
    return h('div', { class: 'table-scroll', role: label ? 'region' : null, 'aria-label': label, tabindex: label ? '0' : null },
      h('table', { class: 'dtable' },
        h('thead', {}, h('tr', {}, cols.map((c) => h('th', { scope: 'col', class: c.cls }, c.label)))),
        h('tbody', {}, rows.map((r) => h('tr', {}, r.map((cell, i) => h('td', { class: cols[i].cls }, cell)))))));
  }

  function card(o) {
    return h('section', { class: 'card' + (o.cls ? ' ' + o.cls : '') },
      o.title ? h('div', { class: 'card-head' },
        h('div', {}, h('h2', {}, o.title), o.desc ? h('p', {}, o.desc) : null),
        o.actions && o.actions.length ? h('div', { class: 'actions' }, o.actions) : null) : null,
      o.body, o.foot ? h('div', { class: 'card-foot' }, o.foot) : null);
  }
  const cardBody = (...kids) => h('div', { class: 'card-body' }, kids);

  function empty(ic, title, text, action) {
    return h('div', { class: 'empty-box' }, h('span', { class: 'empty-icon' }, icon(ic)), h('h3', {}, title), text ? h('p', {}, text) : null, action || null);
  }
  const stack = (...kids) => h('div', { class: 'stack' }, kids);
  function pageHead(title, desc, actions) {
    return h('div', { class: 'page-head' },
      h('div', {}, h('h1', {}, title), desc ? h('p', {}, desc) : null),
      actions && actions.length ? h('div', { class: 'actions' }, actions) : null);
  }
  const kvRow = (key, ...vals) => h('div', { class: 'kv-row' }, h('dt', {}, key), h('dd', {}, vals));
  function meter(used, limit) {
    const pct = Math.min(100, Math.round((100 * used) / Math.max(1, limit)));
    const bar = h('i');
    bar.style.width = pct + '%';
    return h('div', { class: 'meter' + (pct >= 90 ? ' warn' : ''), role: 'img', 'aria-label': used + ' of ' + limit + ' seats used' }, bar);
  }

  // A small form whose error appears directly under it.
  function inlineForm(controls, label, onSubmit) {
    const err = errorBox();
    const submit = h('button', { type: 'submit', class: 'btn secondary' }, label);
    const form = h('form', { class: 'input-group' }, controls, submit);
    form.addEventListener('submit', async (ev) => {
      ev.preventDefault();
      err.clear();
      try { await busy(submit, () => onSubmit(Object.fromEntries(new FormData(form).entries()))); } catch (e) { err.show(e.message); }
    });
    return h('div', { class: 'inline-wrap' }, form, err.el);
  }

  // openDialog shows a modal form. onSubmit's error appears inside the
  // dialog, above its buttons; returning true keeps the dialog open (after
  // ui.show replaced its content, for example to show a secret once).
  function openDialog(o) {
    const titleId = 'dlg' + (++seq);
    const err = errorBox();
    const submit = o.submit ? h('button', { type: 'submit', class: 'btn' + (o.danger ? ' danger' : '') }, o.submit) : null;
    const cancel = h('button', { type: 'button', class: 'btn secondary' }, submit ? 'Cancel' : 'Close');
    const x = h('button', { type: 'button', class: 'icon-btn modal-close', 'aria-label': 'Close' }, icon('x'));
    const bodyEl = h('div', { class: 'modal-body' }, o.body, err.el);
    const foot = h('div', { class: 'modal-foot' }, cancel, submit);
    const form = h('form', { class: 'modal-form' },
      h('div', { class: 'modal-head' }, h('h2', { id: titleId }, o.title), o.desc ? h('p', {}, o.desc) : null, x), bodyEl, foot);
    const dlg = h('dialog', { class: 'modal' + (o.wide ? ' wide' : ''), 'aria-labelledby': titleId }, form);
    const close = () => { if (dlg.open) dlg.close(); };
    cancel.addEventListener('click', close);
    x.addEventListener('click', close);
    let downOnBackdrop = false;
    dlg.addEventListener('mousedown', (ev) => { downOnBackdrop = ev.target === dlg; });
    dlg.addEventListener('click', (ev) => { if (ev.target === dlg && downOnBackdrop) close(); });
    dlg.addEventListener('close', () => dlg.remove());
    const ui = {
      form, close, error: (m) => err.show(m),
      show(node) {
        bodyEl.replaceChildren(node);
        const done = h('button', { type: 'button', class: 'btn', onclick: close }, 'Done');
        foot.replaceChildren(done);
        done.focus();
      },
    };
    form.addEventListener('submit', async (ev) => {
      ev.preventDefault();
      if (!submit || !o.onSubmit) return;
      err.clear();
      await busy(submit, async () => {
        try {
          const keep = await o.onSubmit(Object.fromEntries(new FormData(form).entries()), ui);
          if (!keep) close();
        } catch (e) {
          err.show(e.message);
        }
      });
    });
    document.body.append(dlg);
    dlg.showModal();
    const first = bodyEl.querySelector('input:not([type=hidden]):not([type=radio]), select, textarea');
    if (first) first.focus();
    return ui;
  }

  function confirmDialog(o) {
    openDialog({
      title: o.title, body: h('p', { class: 'confirm-text' }, o.text), submit: o.confirm, danger: true,
      onSubmit: async () => { await o.run(); await refresh(o.ok); },
    });
  }

  /* ---------- State and routing ---------- */

  const S = { me: null, id: '', d: null, check: null, invites: [] };
  let lastKey = '';

  function findMe(ws) {
    const me = ws.members.find((m) => m.you);
    return me ? me.id : 0;
  }

  // Advanced controls (more gateways, groups, rules and checks) stay out of
  // the way until someone turns them on in Settings (ADR-0007).
  const advanced = () => { try { return localStorage.getItem('mcpkg-advanced') === '1'; } catch (e) { return false; } };
  const setAdvanced = (on) => { try { localStorage.setItem('mcpkg-advanced', on ? '1' : '0'); } catch (e) { /* private mode */ } };

  async function loadWorkspace(id) {
    const base = '/workspaces/' + encodeURIComponent(id);
    const days = S.d && S.d.id === id ? S.d.days : 7;
    const [ws, access, tokens, usage, apps] = await Promise.all([
      api('GET', base), api('GET', base + '/access'), api('GET', base + '/tokens'),
      api('GET', base + '/usage?days=' + days), api('GET', base + '/apps'),
    ]);
    const byID = (list) => Object.fromEntries(list.map((x) => [x.id, x]));
    const d = {
      id, base, days, ws, access, tokens: tokens.tokens || [], usage: usage.rows || [], apps: apps.apps || [],
      manager: ws.role === 'owner' || ws.role === 'admin', auditor: ws.role === 'auditor',
      members: byID(ws.members), conns: byID(access.connections), gws: byID(access.gateways), groups: byID(access.groups),
      meId: findMe(ws),
    };
    d.memberName = (pid) => { const m = d.members[pid]; return m ? m.name || m.email || 'Member ' + pid : 'Former member'; };
    d.memberMark = (pid) => { const m = d.members[pid]; return mark(m ? m.email || m.name || 'member ' + pid : 'former ' + pid); };
    d.connName = (cid) => (d.conns[cid] ? d.conns[cid].name : 'Connection ' + cid);
    d.gwName = (gid) => (d.gws[gid] ? d.gws[gid].name : 'Gateway ' + gid);
    d.groupName = (gid) => (d.groups[gid] ? d.groups[gid].name : 'Group ' + gid);
    // d.gw is the workspace's default gateway: the URL everyone connects with.
    d.gw = ws.gateway ? Object.assign({ name: ws.name, kind: 'shared', connections: [] }, d.gws[ws.gateway.id] || {}, ws.gateway) : null;
    S.d = d;
  }

  // refresh reloads the workspace and redraws the current page.
  async function refresh(msg) {
    if (S.id) await loadWorkspace(S.id);
    render(false);
    if (msg) toast(msg);
  }
  // mutate runs a change; its error is left to the caller (a form shows it inline).
  async function mutate(fn, msg) { await fn(); await refresh(msg); }
  // act runs a one-click change; its error becomes a toast.
  async function act(fn, msg, button) {
    try { await busy(button, () => mutate(fn, msg)); } catch (e) { toast(e.message, 'bad'); }
  }

  function parseHash() {
    const parts = decodeURIComponent(location.hash.slice(1)).split('/');
    return { ws: parts[0] || '', page: parts[1] || 'overview', sub: parts[2] || '' };
  }
  const link = (page, sub) => '#' + encodeURIComponent(S.id) + '/' + page + (sub ? '/' + sub : '');
  const mcpURL = (g) => location.origin + '/mcp/' + g.public_id;
  const sidebar = () => document.getElementById('sidebar');
  const main = () => document.getElementById('main');

  async function route() {
    const r = parseHash();
    try {
      if (!S.me) {
        S.me = await api('GET', '/me');
        S.invites = (await api('GET', '/invites')).invites || [];
      }
      if (r.ws === 'shared') {
        S.id = '';
        S.d = null;
        await renderShared();
        return;
      }
      if (r.ws === 'account') {
        S.id = '';
        S.d = null;
        renderAccount();
        return;
      }
      if (!r.ws || r.ws === 'all') {
        if (!r.ws && !S.me.workspaces.length && S.invites.length) {
          location.replace('#shared');
          return;
        }
        if (!r.ws && S.me.workspaces.length === 1) {
          location.replace('#' + encodeURIComponent(S.me.workspaces[0].id));
          return;
        }
        S.id = '';
        S.d = null;
        renderWorkspaces();
        return;
      }
      if (r.ws !== S.id || !S.d) {
        S.id = r.ws;
        S.check = null;
        showLoading();
        await loadWorkspace(r.ws);
      }
      render(true);
    } catch (e) {
      renderFatal(e);
    }
  }

  const PAGES = {
    overview: ['Overview', pageOverview], connections: ['Servers', pageConnections], people: ['People', pagePeople], gateways: ['Gateways', pageGateways],
    access: ['Access rules', pageAccess], clients: ['Clients', pageClients], usage: ['Usage', pageUsage], settings: ['Settings', pageSettings],
  };

  function render(navigated) {
    const r = parseHash();
    const [title, page] = PAGES[r.page] || PAGES.overview;
    renderSidebar(PAGES[r.page] ? r.page : 'overview');
    const m = main();
    m.replaceChildren(h('div', { class: 'app-inner' }, inviteBanner(), gatewayBar(), page(r.sub)));
    document.title = title + ' · ' + S.d.ws.name + ' · ' + SITE;
    const key = r.ws + '/' + r.page + '/' + r.sub;
    if (navigated && lastKey && key !== lastKey) {
      window.scrollTo(0, 0);
      const h1 = m.querySelector('h1');
      if (h1) { h1.tabIndex = -1; h1.focus(); }
    }
    lastKey = key;
    settled = true;
    continueAdd(); // a server picked on its catalogue page may be waiting for this workspace
  }

  function showLoading() {
    main().replaceChildren(h('div', { class: 'app-inner loading-page', 'aria-busy': 'true' },
      h('span', { class: 'skel skel-title' }), h('span', { class: 'skel skel-line' }), h('span', { class: 'skel skel-card' })));
  }

  function renderFatal(e) {
    const sb = sidebar();
    if (sb && S.me) renderSidebarLite(); else if (sb) sb.replaceChildren();
    main().replaceChildren(h('div', { class: 'app-inner' }, card({
      body: h('div', { class: 'empty-box' }, h('span', { class: 'empty-icon' }, icon('alert')),
        h('h3', {}, 'Couldn’t load this page'), h('p', {}, e.message),
        h('div', { class: 'input-group' }, btn('Try again', { onclick: () => { S.d = null; route(); } }),
          S.me ? h('a', { class: 'btn secondary', href: '#all' }, 'All workspaces') : null)),
    })));
  }

  /* ---------- Sidebar ---------- */

  function accountBlock() {
    const a = S.me.account;
    const out = h('form', { method: 'post', action: '/signout' },
      h('button', { type: 'submit', class: 'icon-btn', 'aria-label': 'Sign out', title: 'Sign out' }, icon('logout')));
    return h('div', { class: 'sb-account' },
      h('a', { class: 'sb-account-link', href: '#account', title: 'Account settings' }, mark(a.email || a.name),
        h('div', { class: 'who-meta' }, h('b', {}, a.name || a.email || 'You'), h('span', {}, a.email || providerName(a.provider)))), out);
  }

  function renderSidebar(page) {
    const d = S.d, ws = d.ws, p = ws.plan;
    const sel = h('select', { 'aria-label': 'Switch workspace' },
      S.me.workspaces.map((w) => h('option', { value: w.id, selected: w.id === d.id }, w.name)),
      h('option', { value: '__all' }, 'All workspaces…'), h('option', { value: '__new' }, 'New workspace…'));
    sel.addEventListener('change', () => {
      const v = sel.value;
      sel.value = d.id;
      if (v === '__all') location.hash = 'all';
      else if (v === '__new') newWorkspaceDialog();
      else if (v !== d.id) location.hash = encodeURIComponent(v);
    });
    const switcher = h('div', { class: 'ws-switch' }, mark(ws.id),
      h('div', { class: 'ws-meta' }, h('b', {}, ws.name), h('span', {}, cap(ws.role) + ' · ' + planTitle(p))), icon('chevrons'), sel);
    const item = (pg, label, ic, count) => h('a', { class: 'nav-link', href: link(pg), 'aria-current': page === pg ? 'page' : null },
      icon(ic), h('span', {}, label), count ? h('span', { class: 'count' }, String(count)) : null);
    const activeTokens = d.tokens.filter((t) => !t.revoked && new Date(t.expires_at).getTime() > Date.now()).length;
    const adv = advanced();
    const nav = h('nav', { class: 'sb-nav', 'aria-label': 'Workspace sections' },
      item('overview', 'Overview', 'overview'),
      h('div', { class: 'nav-group' }, 'Share'),
      item('connections', 'Servers', 'plug', d.access.connections.length),
      item('people', 'People', 'users', d.ws.members.filter((m) => m.kind === 'member').length),
      h('div', { class: 'nav-group' }, 'Use'),
      item('clients', 'Clients', 'key', activeTokens + d.apps.length),
      item('usage', 'Usage', 'chart'),
      adv ? [h('div', { class: 'nav-group' }, 'Advanced'), item('gateways', 'Gateways', 'gateway', d.access.gateways.length), item('access', 'Access rules', 'shield')] : null,
      h('div', { class: 'nav-group' }, 'Workspace'),
      item('settings', 'Settings', 'settings'),
      sharedLink(false));
    const plan = h('div', { class: 'plan-card' },
      h('div', { class: 'plan-title' }, h('span', {}, planTitle(p)),
        p.state === 'trial' ? pill(plural(daysLeft(p.trial_ends_at), 'day') + ' left', 'accent') : null),
      meter(p.seats_used, p.seat_limit), h('span', {}, p.seats_used + ' of ' + p.seat_limit + ' seats used'));
    sidebar().replaceChildren(switcher, nav, h('div', { class: 'sb-bottom' }, plan, accountBlock()));
  }

  // sharedLink is the account-level "Shared with me" page, with a count of
  // invitations waiting.
  function sharedLink(current) {
    const n = (S.invites || []).length;
    return h('a', { class: 'nav-link', href: '#shared', 'aria-current': current ? 'page' : null },
      icon('inbox'), h('span', {}, 'Shared with me'), n ? h('span', { class: 'count', title: plural(n, 'invitation') + ' waiting' }, String(n)) : null);
  }

  function renderSidebarLite(page) {
    const nav = h('nav', { class: 'sb-nav', 'aria-label': 'Workspaces' },
      h('a', { class: 'nav-link', href: '#all', 'aria-current': page ? null : 'page' }, icon('workspace'), h('span', {}, 'All workspaces')),
      sharedLink(page === 'shared'),
      h('a', { class: 'nav-link', href: '#account', 'aria-current': page === 'account' ? 'page' : null }, icon('settings'), h('span', {}, 'Account settings')));
    sidebar().replaceChildren(nav, h('div', { class: 'sb-bottom' }, accountBlock()));
  }

  /* ---------- Workspaces ---------- */

  function renderWorkspaces() {
    renderSidebarLite();
    document.title = 'Workspaces · ' + SITE;
    const list = S.me.workspaces;
    const create = btn('New workspace', { ic: 'plus', onclick: newWorkspaceDialog });
    const body = list.length
      ? h('div', { class: 'ws-grid' }, list.map((w) => h('a', { class: 'card ws-card', href: '#' + encodeURIComponent(w.id) },
        h('div', { class: 'ws-card-top' }, mark(w.id, 'lg'),
          h('div', {}, h('b', {}, w.name), h('span', { class: 'cell-sub' }, cap(w.role)))),
        h('div', { class: 'ws-card-meta' }, pill(planTitle(w.plan), planKind(w.plan)), pill(w.plan.seats_used + ' of ' + w.plan.seat_limit + ' seats')))))
      : card({ body: empty('workspace', 'Create your first workspace', 'A workspace holds your connections, gateways, members and rules. Free for 30 days for up to 10 members; after that, US$5 a month for every 10 members.', btn('New workspace', { ic: 'plus', onclick: newWorkspaceDialog })) });
    main().replaceChildren(h('div', { class: 'app-inner' }, inviteBanner(), stack(
      pageHead('Workspaces', 'Signed in as ' + (S.me.account.name || S.me.account.email) + ' with ' + providerName(S.me.account.provider) + '.', list.length ? [create] : []), body)));
    settled = true;
    continueAdd();
  }

  function newWorkspaceDialog() {
    openDialog({
      title: 'New workspace', desc: 'Free for 30 days for up to 10 members. After that, US$5 a month for every 10 members.',
      body: h('div', { class: 'form-grid' }, field('Name', input('name', { required: true, maxlength: '60', placeholder: 'e.g. Acme Engineering' }))),
      submit: 'Create workspace',
      onSubmit: async (v) => {
        const w = await api('POST', '/workspaces', { name: v.name.trim() });
        S.me = await api('GET', '/me');
        location.hash = encodeURIComponent(w.id);
        toast('Workspace created.');
      },
    });
  }

  /* ---------- Overview ---------- */

  // gatewayBar puts the workspace's gateway URL at the top of every page.
  function gatewayBar() {
    const d = S.d, g = d.gw;
    if (!g) return null;
    return h('div', { class: 'gw-bar' },
      h('span', { class: 'gw-bar-label' }, icon('gateway'), h('span', {}, 'Gateway URL')),
      copyField(g.url, 'gateway URL'),
      h('div', { class: 'gw-bar-actions' }, btn('Connect', { kind: 'secondary', size: 'sm', onclick: connectDialog })));
  }

  function inviteBanner() {
    const n = (S.invites || []).length;
    if (!n) return null;
    return h('div', { class: 'alert info banner' }, icon('info'),
      h('p', {}, h('b', {}, (n === 1 ? 'Someone shared a gateway with you. ' : n + ' gateways were shared with you. ')),
        'Accept within 24 hours: ', h('a', { href: '#shared' }, 'review ' + (n === 1 ? 'the invitation' : 'them')), '.'));
  }

  function connectDialog() {
    const d = S.d, g = d.gw;
    const ui = openDialog({
      title: 'Connect a client', desc: 'Everyone uses this same URL. Each person signs in as themselves, so they get only what was shared with them.',
      body: h('div', { class: 'form-grid' },
        block('Gateway URL', copyField(g.url, 'gateway URL')),
        h('div', { class: 'connect-grid' },
          h('div', {}, h('b', {}, 'claude.ai and Claude Desktop'),
            h('p', { class: 'field-hint' }, 'Settings → Connectors → Add custom connector. Paste the URL, sign in to ' + SITE + ', then click Allow.')),
          h('div', {}, h('b', {}, 'Claude Code, Cursor and others'),
            h('p', { class: 'field-hint' }, 'Create a token and send it as an Authorization: Bearer header.'),
            d.auditor ? null : btn('Create token', { kind: 'secondary', size: 'sm', ic: 'key', onclick: () => { ui.close(); tokenDialog(g); } })))),
    });
  }

  function setupSteps() {
    const d = S.d, a = d.access, inGw = a.connections.filter((c) => d.gw && d.gw.connections.includes(c.id));
    return [
      { done: inGw.length > 0, title: 'Add an MCP server', text: 'Pick one from the catalogue, or add a private server by its URL. It goes into this workspace’s gateway.', label: 'Add server', go: connectionDialog },
      { done: inGw.some((c) => c.status === 'ready'), title: 'Save its credential', text: 'A bearer token or header, or mark it as needing none. It is sealed and never shown again.', label: 'Open servers', href: link('connections') },
      { done: d.tokens.some((t) => !t.revoked) || d.apps.length > 0, title: 'Connect your client', text: 'Add the gateway URL to claude.ai, or create a token for Claude Code or Cursor. As an ' + d.ws.role + ', you can use every tool.', label: 'Connect', go: connectDialog },
      { done: d.ws.members.some((m) => m.kind === 'member' && !m.you) || (d.ws.invites || []).length > 0, title: 'Share with someone', text: 'Their email, the tools they may call, and an optional daily limit. They accept within 24 hours.', label: 'Share', go: () => shareDialog() },
    ];
  }

  function pageOverview() {
    const d = S.d, a = d.access, p = d.ws.plan;
    const ready = a.connections.filter((c) => c.status === 'ready').length;
    const calls = d.usage.reduce((n, u) => n + u.calls, 0);
    const est = d.usage.reduce((n, u) => n + u.est_tokens, 0);
    const out = [pageHead(d.ws.name, cap(d.ws.role) + ' · ' + planTitle(p) + (p.state === 'trial' ? ' until ' + fmtDate(p.trial_ends_at) : ''),
      d.manager ? [btn('Add server', { kind: 'secondary', ic: 'plus', onclick: connectionDialog }), btn('Share', { ic: 'users', onclick: () => shareDialog() })] : [])];
    if (d.manager) {
      const steps = setupSteps();
      const done = steps.filter((s) => s.done).length;
      if (steps.slice(0, 3).some((s) => !s.done)) {
        let firstOpen = true;
        out.push(card({
          title: 'Get started', desc: 'Four steps to your first tool call through ' + SITE + '.',
          actions: [h('span', { class: 'progress-label' }, done + ' of ' + steps.length + ' done')],
          body: h('ol', { class: 'checklist' }, steps.map((s, i) => {
            let action = null;
            if (!s.done && (s.go || s.href)) {
              const kind = firstOpen ? '' : 'secondary';
              action = s.go ? btn(s.label, { kind, size: 'sm', onclick: s.go }) : h('a', { class: 'btn sm ' + kind, href: s.href }, s.label);
            }
            if (!s.done) firstOpen = false;
            return h('li', { class: s.done ? 'done' : null },
              h('span', { class: 'step-dot', 'aria-hidden': 'true' }, s.done ? icon('check') : String(i + 1)),
              h('div', { class: 'step-text' }, h('b', {}, s.title, s.done ? h('span', { class: 'sr-only' }, ' (done)') : null), h('span', {}, s.text)), action);
          })),
        }));
      }
    } else if (!d.auditor) {
      const me = d.ws.members.find((m) => m.you);
      out.push(card({
        title: 'Your access', desc: 'What was shared with you here. Connect with the gateway URL above.',
        actions: [btn('Connect', { size: 'sm', onclick: connectDialog })],
        body: cardBody(h('dl', { class: 'kv-rows' }, kvRow('You can call', accessSummary(me)), me ? kvRow('Calls today', callsCell(me)) : null)),
      }));
    }
    const stat = (ic, hue, label, value, sub) => h('div', { class: 'card stat' },
      h('div', { class: 'stat-label' }, h('span', { class: 'stat-icon hue-' + hue }, icon(ic)), label),
      h('div', { class: 'stat-value' }, String(value)), h('div', { class: 'stat-sub' }, sub));
    out.push(h('div', { class: 'stat-grid' },
      stat('plug', 'indigo', 'Servers', ready + ' / ' + a.connections.length, 'ready to use'),
      stat('users', 'pink', 'People', p.seats_used + ' / ' + p.seat_limit, 'seats used'),
      stat('activity', 'orange', 'Calls', fmtNum(calls), 'last ' + d.days + ' days'),
      stat('chart', 'violet', 'Est. tokens', '~' + fmtNum(est), 'MCP payload, not a bill')));

    const people = d.ws.members.filter((m) => m.kind === 'member');
    const peopleCard = card({
      title: 'People', desc: 'Who can call what through the gateway.', actions: [linkBtn('View all', link('people'), 'ghost', 'chevronRight')],
      body: cardBody(h('div', { class: 'kv-rows' }, people.slice(0, 5).map((m) => h('div', { class: 'gw-mini' },
        h('div', { class: 'gw-mini-top' }, personCell(m)), m.you || d.manager || d.auditor ? accessSummary(m) : null)))),
    });
    const recent = [...d.usage].sort((x, y) => y.day.localeCompare(x.day) || y.calls - x.calls).slice(0, 6);
    const usageCard = card({
      title: 'Recent calls', desc: 'Per day, person and tool.', actions: recent.length ? [linkBtn('View usage', link('usage'), 'ghost', 'chevronRight')] : [],
      body: recent.length
        ? dtable([{ label: 'Tool', cls: 'wrap' }, { label: 'Outcome' }, { label: 'Calls', cls: 'num' }],
          recent.map((u) => [h('div', {}, h('span', { class: 'mono cell-main' }, u.tool),
            h('span', { class: 'cell-sub' }, d.memberName(u.principal_id) + ' · ' + d.connName(u.connection_id) + ' · ' + fmtDay(u.day))),
          outcome(u.state), fmtNum(u.calls)]))
        : empty('activity', 'No calls yet', 'Calls through the gateway appear here as they happen.'),
    });
    out.push(h('div', { class: 'grid-2' }, peopleCard, usageCard));
    return stack(out);
  }

  /* ---------- People and sharing (ADR-0007) ---------- */

  // personCell shows "You" for the signed-in person, with their email.
  function personCell(m) {
    const name = m.name || m.email || 'Member ' + m.id;
    const sub = m.email || (m.you ? name : '');
    return h('span', { class: 'who' }, mark(m.email || name),
      h('span', {}, h('span', { class: 'cell-main' }, m.you ? 'You' : name), sub ? h('span', { class: 'cell-sub' }, sub) : null));
  }

  // toolChips lists shared tools: [{ connection_id, tool }], '' meaning all.
  function toolChips(tools) {
    const d = S.d;
    if (!tools || !tools.length) return muted('Nothing shared yet');
    return h('div', { class: 'chip-row' }, tools.map((t) => h('span', { class: 'chip', title: t.expires_at ? 'Until ' + fmtDateTime(t.expires_at) : null },
      t.tool ? h('code', {}, t.tool) : 'All tools', ' · ' + (t.connection || d.connName(t.connection_id)))));
  }

  function accessSummary(m) {
    if (!m) return muted('—');
    if (m.kind === 'service') return muted('Service credential');
    if (m.role === 'owner' || m.role === 'admin') return pill('Every tool', 'accent');
    if (m.role === 'auditor') return muted('Sees usage; can’t call tools');
    return toolChips(m.tools);
  }

  function callsCell(m) {
    const lim = m.daily_call_limit;
    return h('div', {}, h('span', { class: 'cell-main' }, fmtNum(m.calls_today) + (lim ? ' of ' + fmtNum(lim) : '')),
      h('span', { class: 'cell-sub' }, lim ? 'Resets at 00:00 UTC' : 'No daily limit'));
  }

  function pagePeople() {
    const d = S.d, p = d.ws.plan;
    const actions = [];
    if (d.manager) actions.push(btn('Share', { ic: 'plus', onclick: () => shareDialog() }));
    if (d.manager && advanced()) actions.push(btn('Invite with a role', { kind: 'secondary', onclick: inviteDialog }));
    const visible = (m) => d.manager || d.auditor || m.you;
    const cols = [{ label: 'Person' }, { label: 'Role' }, { label: 'Can call', cls: 'wrap' }, { label: 'Calls today' }];
    if (d.manager) cols.push({ label: '', cls: 'act' });
    const rows = d.ws.members.map((m) => {
      const row = [personCell(m), pill(m.kind === 'service' ? 'Service' : cap(m.role), m.role === 'owner' ? 'accent' : ''),
        visible(m) ? accessSummary(m) : muted('—'), visible(m) && m.kind === 'member' ? callsCell(m) : muted('—')];
      if (d.manager) row.push(personActions(m));
      return row;
    });
    const parts = [card({
      title: 'People', desc: p.seats_used + ' of ' + p.seat_limit + ' seats used. Owners and admins use every tool; everyone else uses what you share with them.',
      body: dtable(cols, rows, 'People'),
    })];
    const invites = d.ws.invites || [];
    if (d.manager && invites.length) {
      parts.push(card({
        title: 'Waiting to accept', desc: 'An invitation is open for 24 hours, and only for its email address. Its seat is held until then.',
        body: dtable([{ label: 'Invited' }, { label: 'Can call', cls: 'wrap' }, { label: 'Daily limit' }, { label: 'Expires' }, { label: '', cls: 'act' }],
          invites.map((i) => [
            i.email ? h('span', { class: 'cell-main' }, i.email) : h('div', {}, h('span', { class: 'cell-main' }, 'Invite link'), h('span', { class: 'cell-sub' }, 'Joins as ' + i.role)),
            i.email ? toolChips(i.tools) : muted('—'),
            i.daily_limit ? fmtNum(i.daily_limit) + ' a day' : muted('No limit'),
            h('span', { title: fmtDateTime(i.expires_at) }, 'In ' + hoursLeft(i.expires_at)),
            btn('Cancel', {
              kind: 'danger-ghost', size: 'sm', aria: 'Cancel the invitation' + (i.email ? ' for ' + i.email : ''),
              onclick: (ev) => act(() => api('DELETE', d.base + '/invites/' + i.id), 'Invitation cancelled.', ev.currentTarget),
            }),
          ]), 'Open invitations'),
      }));
    }
    parts.push(card({
      title: 'Roles', body: cardBody(h('dl', { class: 'kv-rows' },
        kvRow('Owner', h('span', {}, 'Everything: every tool, sharing, limits, and inviting admins.')),
        kvRow('Admin', h('span', {}, 'Every tool; manages servers, sharing and limits.')),
        kvRow('Member', h('span', {}, 'Calls only the tools shared with them, within their daily limit.')),
        kvRow('Auditor', h('span', {}, 'Sees the workspace and its usage; cannot call tools.')))),
    }));
    return stack(pageHead('People', 'Share the gateway by email, pick the tools each person may call, and set daily limits.', actions), parts);
  }

  function personActions(m) {
    const d = S.d;
    if (m.you || m.role === 'owner') return null;
    const name = m.name || m.email || 'this member';
    const out = [];
    if (m.kind === 'member' && m.role === 'member') out.push(btn('Edit access', { kind: 'secondary', size: 'sm', aria: 'Edit access for ' + name, onclick: () => shareDialog({ member: m }) }));
    if (m.kind === 'member' && m.role !== 'auditor') out.push(btn('Limit', { kind: 'ghost', size: 'sm', aria: 'Daily limit for ' + name, onclick: () => limitDialog(m) }));
    if (m.role !== 'admin' || d.ws.role === 'owner') {
      out.push(btn('Remove', {
        kind: 'danger-ghost', size: 'sm', aria: 'Remove ' + name,
        onclick: () => confirmDialog({
          title: 'Remove ' + name + '?', confirm: 'Remove', ok: name + ' was removed.',
          text: name + ' loses access at once: their tools, tokens and connected apps stop working. You can share with them again later.',
          run: () => api('DELETE', d.base + '/members/' + m.id),
        }),
      }));
    }
    return h('div', { class: 'row-actions' }, out);
  }

  function limitDialog(m) {
    const name = m.name || m.email || 'this member';
    openDialog({
      title: 'Daily limit for ' + name, desc: 'Calls through this workspace’s gateways per day. The count resets at 00:00 UTC.',
      body: h('div', { class: 'form-grid' }, field('Calls per day', input('limit', { type: 'number', min: '1', max: '1000000', step: '1', inputmode: 'numeric', placeholder: 'No limit', value: m.daily_call_limit ? String(m.daily_call_limit) : '' }), { hint: 'Leave it empty for no limit.' })),
      submit: 'Save limit',
      onSubmit: async (v) => {
        await api('PATCH', S.d.base + '/members/' + m.id, { daily_call_limit: v.limit ? +v.limit : null });
        await refresh(v.limit ? 'Limit saved for ' + name + '.' : name + ' has no daily limit now.');
      },
    });
  }

  // shareDialog shares the gateway with an email address, or changes what a
  // member may call (o.member). Tools come from each server's own tool list,
  // so people pick names instead of typing them.
  function shareDialog(o) {
    o = o || {};
    const d = S.d, gw = d.gw;
    const editing = o.member || null;
    const conns = gw ? gw.connections.map((cid) => d.conns[cid]).filter(Boolean) : [];
    if (!conns.length) {
      const ui = openDialog({
        title: 'Share the gateway',
        body: empty('plug', 'Add a server first', 'Add an MCP server and its credential; then you can share its tools.',
          btn('Add server', { ic: 'plus', onclick: () => { ui.close(); connectionDialog(); } })),
      });
      return;
    }
    const current = {};
    for (const t of (editing && editing.tools) || []) (current[t.connection_id] = current[t.connection_id] || []).push(t.tool);
    const groups = conns.map((c) => toolGroup(c, current[c.id]));
    const search = input('tool_search', { type: 'search', placeholder: 'Search tools', spellcheck: 'false', 'aria-label': 'Search tools' });
    search.addEventListener('keydown', (ev) => { if (ev.key === 'Enter') ev.preventDefault(); });
    search.addEventListener('input', () => groups.forEach((g) => g.filter(search.value.trim().toLowerCase())));
    const name = editing ? editing.name || editing.email || 'this member' : '';
    const ends = [['0', 'Never'], ['1', 'In 1 day'], ['7', 'In 7 days'], ['30', 'In 30 days'], ['90', 'In 90 days']];
    const until = editing && (editing.tools || []).map((t) => t.expires_at).filter(Boolean).sort()[0];
    if (until) ends.unshift(['keep', 'Keep: ' + fmtDate(until)]);
    openDialog({
      title: editing ? 'Access for ' + name : 'Share the gateway',
      desc: editing ? 'Choose what ' + name + ' may call. Saving replaces what they have now.'
        : 'They connect with the same gateway URL but can call only the tools you pick. They have 24 hours to accept.',
      wide: true,
      body: h('div', { class: 'form-grid' },
        editing ? null : field('Email', input('email', { type: 'email', required: true, maxlength: '254', placeholder: 'name@example.com', spellcheck: 'false' }), { hint: 'They accept by signing in with this address.' }),
        block('Tools', h('div', { class: 'tool-picker' }, search, groups.map((g) => g.el))),
        h('div', { class: 'form-row' },
          field('Daily call limit', input('daily_limit', { type: 'number', min: '1', max: '1000000', step: '1', inputmode: 'numeric', placeholder: 'No limit', value: editing && editing.daily_call_limit ? String(editing.daily_call_limit) : '' }), { optional: true, hint: 'Resets at 00:00 UTC.' }),
          field('Access ends', select('expires', ends, { value: ends[0][0] })))),
      submit: editing ? 'Save access' : 'Share',
      onSubmit: async (v, ui) => {
        const tools = groups.flatMap((g) => g.value());
        if (!tools.length) throw new Error('Pick at least one tool, or All tools for a server.');
        const body = { tools, daily_limit: v.daily_limit ? +v.daily_limit : null };
        if (v.expires !== 'keep') body.expires_in_days = +v.expires || 0; // left out, the current end stays
        if (editing) body.principal_id = editing.id; else body.email = v.email.trim();
        const r = await api('POST', d.base + '/shares', body);
        if (r.status === 'updated') {
          await refresh(editing ? 'Access saved for ' + name + '.' : 'They are already a member, so their access changed at once.');
          return false;
        }
        await refresh(); // the dialog itself shows the result
        ui.show(h('div', { class: 'form-grid' },
          h('div', { class: 'alert ok' }, icon('ok'), h('p', {}, 'Shared with ' + r.email + '. They have 24 hours to accept.')),
          h('p', {}, 'They see the invitation in ' + SITE + ' when they sign in with that address. You can also send them this link; it works once, and only for that address.'),
          copyField(r.url, 'invitation link'),
          h('p', { class: 'field-hint' }, 'Once they accept, they connect with the gateway URL ', h('code', {}, gw.url), '.')));
        return true;
      },
    });
  }

  // toolGroup is one server's tools in a tool picker: the share dialog's, or
  // the access rule dialog's. cur lists the tools picked now, '' meaning all
  // of them. o.onFail runs when the server's tool list can't be fetched.
  function toolGroup(c, cur, o) {
    const d = S.d;
    cur = cur || [];
    o = o || {};
    const keep = cur.filter((t) => t !== '');
    const all = h('input', { type: 'checkbox', checked: cur.includes('') });
    const list = h('div', { class: 'tool-list' }, h('p', { class: 'tool-note muted' }, c.status === 'ready' ? 'Loading tools…' : 'Save this server’s credential to see its tools. You can still share all of them.'));
    const readOnly = h('button', { type: 'button', class: 'btn ghost sm', hidden: true }, 'Read-only only');
    const el = h('div', { class: 'tool-group' },
      h('div', { class: 'tool-group-head' }, h('b', {}, c.name), h('div', { class: 'tool-group-actions' }, readOnly, h('label', { class: 'tool-all' }, all, 'All tools'))), list);
    let boxes = [];
    let loaded = false;
    let query = '';
    const sync = () => {
      for (const b of boxes) b.box.disabled = all.checked;
      list.classList.toggle('all-on', all.checked);
    };
    const filter = (q) => {
      query = q;
      let shown = 0;
      for (const b of boxes) {
        b.row.hidden = !!q && !b.text.includes(q);
        if (!b.row.hidden) shown++;
      }
      el.hidden = !!q && !shown && !c.name.toLowerCase().includes(q);
    };
    all.addEventListener('change', sync);
    readOnly.addEventListener('click', () => {
      all.checked = false;
      for (const b of boxes) b.box.checked = !!b.tool.read_only;
      sync();
    });
    if (c.status === 'ready') {
      api('GET', d.base + '/connections/' + c.id + '/tools').then((r) => {
        const tools = (r && r.tools) || [];
        loaded = true;
        if (!tools.length) {
          list.replaceChildren(h('p', { class: 'tool-note muted' }, 'This server lists no tools right now.'));
          return;
        }
        boxes = tools.map((t) => {
          const box = h('input', { type: 'checkbox', checked: cur.includes(t.name) });
          const about = t.title && t.description ? t.title + ': ' + t.description : t.title || t.description;
          const row = h('div', { class: 'tool-entry' }, h('label', { class: 'tool-row' }, box, h('span', { class: 'tool-meta' },
            h('span', { class: 'tool-name' }, h('code', {}, t.name), t.read_only ? pill('Read-only', 'ok') : null, t.destructive ? pill('Destructive', 'bad') : null),
            about ? h('small', {}, about) : null)), toolDetails(t));
          return { tool: t, box, row, text: (t.name + ' ' + (t.title || '') + ' ' + (t.description || '')).toLowerCase() };
        });
        list.replaceChildren(...boxes.map((b) => b.row));
        readOnly.hidden = !tools.some((t) => t.read_only);
        sync();
        filter(query);
      }).catch((e) => {
        list.replaceChildren(h('p', { class: 'tool-note muted' }, e.message + ' You can still share all of its tools.'));
        if (o.onFail) o.onFail(e);
      });
    }
    sync();
    return {
      el, filter,
      value: () => {
        if (all.checked) return [{ connection_id: c.id, tool: '' }];
        const names = loaded ? boxes.filter((b) => b.box.checked).map((b) => b.tool.name) : keep;
        return names.map((tool) => ({ connection_id: c.id, tool }));
      },
    };
  }

  // toolDetails folds what a tool takes, read from its input schema, and its
  // full description under the tool's row in a tool picker.
  function toolDetails(t) {
    const schema = t.input_schema && typeof t.input_schema === 'object' ? t.input_schema : null;
    if (!schema && !t.full_description && !t.schema_omitted) return null;
    const props = schema && schema.properties && typeof schema.properties === 'object' ? Object.entries(schema.properties) : [];
    const required = new Set(schema && Array.isArray(schema.required) ? schema.required : []);
    const types = (x) => (Array.isArray(x) ? x.join(' or ') : x);
    const kind = (p) => {
      if (!p || typeof p !== 'object') return 'any value';
      if (Array.isArray(p.enum)) return 'one of ' + p.enum.slice(0, 8).map((x) => JSON.stringify(x)).join(', ') + (p.enum.length > 8 ? ', …' : '');
      if (p.type === 'array' && p.items && p.items.type) return 'list of ' + types(p.items.type);
      return types(p.type) || (p.anyOf || p.oneOf ? 'one of several types' : 'any value');
    };
    let inputs = null;
    if (props.length) {
      inputs = h('ul', { class: 'tool-args' }, props.map(([name, p]) => h('li', {},
        h('code', {}, name), ' ', h('span', { class: 'muted' }, kind(p) + (required.has(name) ? ', required' : '')),
        p && p.description ? ': ' + String(p.description).slice(0, 300) : null)));
    } else if (schema && !schema.$ref && !schema.anyOf && !schema.oneOf && !schema.allOf) {
      inputs = h('p', { class: 'muted' }, 'Takes no inputs.');
    }
    return h('details', { class: 'tool-def' }, h('summary', {}, 'Details'),
      h('div', { class: 'tool-def-body' },
        t.full_description ? h('p', {}, t.full_description) : null,
        inputs,
        t.schema_omitted ? h('p', { class: 'muted' }, 'Its input schema is too large to show here.') : null,
        schema ? h('details', {}, h('summary', {}, 'JSON schema'), h('pre', {}, JSON.stringify(schema, null, 2))) : null));
  }

  function outcome(state) {
    const map = {
      succeeded: ['Succeeded', 'ok'], failed: ['Failed', 'bad'], denied: ['Denied', 'warn'],
      unknown: ['Outcome unknown', 'warn'], dispatched: ['In flight', 'info'], admitted: ['Not sent', ''],
    };
    const [text, kind] = map[state] || [cap(String(state || 'unknown').replace(/_/g, ' ')), ''];
    return pill(text, kind, true);
  }

  /* ---------- Connections ---------- */

  const canManageConn = (c) => S.d.manager || (S.d.meId && c.owner_id === S.d.meId);
  function connStatus(c) {
    if (c.status === 'ready') return pill('Ready', 'ok', true);
    if (c.status === 'pending') return pill('Needs credential', 'warn', true);
    if (c.status === 'reconnect_required') return pill('Needs sign-in', 'warn', true);
    return pill(cap(c.status), '', true);
  }

  function pageConnections() {
    const d = S.d, conns = d.access.connections;
    const canAdd = d.manager || (advanced() && !d.auditor);
    const add = canAdd ? btn('Add server', { ic: 'plus', onclick: connectionDialog }) : null;
    const head = pageHead('MCP servers', 'Servers in this workspace’s gateway. Owners and admins use them at once; you share their tools from People. A credential is sealed when you save it and is never shown again.', add ? [add] : []);
    if (!conns.length) {
      return stack(head, card({ body: empty('plug', 'No servers yet', 'Pick a remote MCP server from the catalogue, or add a private one by its URL.', add ? btn('Add server', { ic: 'plus', onclick: connectionDialog }) : null) }));
    }
    const rows = conns.map((c) => [
      h('div', {}, h('span', { class: 'cell-main' }, c.name), h('span', { class: 'cell-sub mono' }, c.endpoint_url)),
      pill(c.scope === 'workspace' ? 'Workspace' : 'Personal', c.scope === 'workspace' ? 'accent' : ''),
      connStatus(c),
      h('span', { class: 'who' }, d.memberMark(c.owner_id), d.memberName(c.owner_id)),
      canManageConn(c) ? btn(c.status === 'reconnect_required' ? 'Sign in again' : c.status === 'ready' ? 'Replace credential' : 'Set credential',
        { kind: c.status === 'ready' ? 'secondary' : '', size: 'sm', ic: 'lock', onclick: () => credentialDialog(c) }) : null,
    ]);
    return stack(head, card({ body: dtable([{ label: 'Server' }, { label: 'Scope' }, { label: 'Status' }, { label: 'Added by' }, { label: '', cls: 'act' }], rows, 'MCP servers') }));
  }

  // connectionDialog adds a remote MCP server. It opens on a search of the
  // catalogue's servers that speak Streamable HTTP, the gateway's transport
  // (/api/search?remote=streamable-http). Picking one fills in the name and
  // endpoint, which stay editable; Custom URL is for servers the catalogue
  // doesn't list, such as private ones. An endpoint with a {placeholder} in
  // it can't be saved until the placeholder is replaced. from, when given, is
  // a catalogue server picked on its own page ({ tool, remote }): the dialog
  // opens filled in with it, and nothing is added until it's confirmed here.
  function connectionDialog(from) {
    const pre = from && from.tool && from.remote ? from : null; // not the click event of an Add server button
    const d = S.d;
    const scopes = d.manager
      ? [['workspace', 'Workspace: in the workspace gateway, shared from People'], ['personal', 'Personal: only you, through a personal gateway']]
      : [['personal', 'Personal: only you, through a personal gateway']];
    const VAR = /\{[^{}]*\}/g;
    const name = input('name', { required: true, maxlength: '60', placeholder: 'e.g. deepwiki' });
    const url = input('endpoint_url', { type: 'url', required: true, placeholder: 'https://mcp.example.com/mcp', inputmode: 'url', spellcheck: 'false' });
    const vars = h('div', { class: 'alert warn url-vars', hidden: true });
    const source = h('p', { class: 'field-hint' });
    const toSearch = h('button', { type: 'button', class: 'link' }, 'Back to search');
    const fields = h('div', { class: 'form-grid', hidden: true },
      h('div', { class: 'pick-note' }, source, toSearch),
      field('Name', name),
      field('HTTPS endpoint', url, { hint: 'The server’s MCP URL. It must be reachable over public HTTPS.' }),
      vars,
      d.manager && !advanced() ? h('input', { type: 'hidden', name: 'scope', value: 'workspace' }) : field('Scope', select('scope', scopes, { value: d.manager ? 'workspace' : 'personal' })),
      d.manager ? h('p', { class: 'field-hint' }, 'Owners and admins can use a workspace server once it’s added. Members get its tools only when you share them from People.') : null);
    const q = h('input', { type: 'search', class: 'input', placeholder: 'Search the catalogue, e.g. github, notion, maps', 'aria-label': 'Search the catalogue', autocomplete: 'off', spellcheck: 'false', enterkeyhint: 'search' });
    const status = h('p', { class: 'field-hint', role: 'status' });
    const results = h('ul', { class: 'cat-results', 'aria-label': 'Catalogue servers' });
    const custom = h('button', { type: 'button', class: 'link' }, 'Custom URL');
    const search = h('div', { class: 'cat-search' }, q, status, results,
      h('p', { class: 'field-hint' }, 'Not in the catalogue, or a private server? Add a ', custom, '.'));
    // urlParts marks each {placeholder} in a URL.
    const urlParts = (s) => String(s).split(/(\{[^{}]*\})/).filter(Boolean).map((part) => (/^\{[^{}]*\}$/.test(part) ? h('mark', {}, part) : part));
    const selectVar = (v) => {
      const i = url.value.indexOf(v);
      if (i < 0) return;
      url.focus();
      url.setSelectionRange(i, i + v.length);
    };
    const checkVars = () => {
      const found = url.value.match(VAR) || [];
      url.setCustomValidity(found.length ? 'Replace ' + found.join(' and ') + ' with your own value.' : '');
      vars.hidden = !found.length;
      if (!found.length) return;
      vars.replaceChildren(icon('alert'), h('p', {}, 'Replace ',
        found.map((v, i) => [i ? ' and ' : '', h('button', { type: 'button', class: 'var-chip', title: 'Select it in the URL', onclick: () => selectVar(v) }, v)]),
        ' with your own value. The server’s page in the catalogue says what goes there.'));
    };
    let submit = null;
    const showFields = (on) => {
      search.hidden = on;
      fields.hidden = !on;
      if (submit) submit.disabled = !on;
    };
    // suggestedName is the catalogue title, or the telling part of the
    // server's name (com.deepwiki/mcp gives deepwiki), cut to the 60 bytes
    // the API allows.
    const suggestedName = (r) => {
      const [ns, last] = String(r.name || '').split('/');
      const s = r.title || (last && !/^(mcp|server|mcp-server|remote)$/i.test(last) ? last : ns.split('.').pop()) || '';
      const cps = Array.from(s.trim());
      while (cps.length && new TextEncoder().encode(cps.join('')).length > 60) cps.pop();
      return cps.join('');
    };
    let hint = null; // the credential the catalogue lists for the picked server
    const pick = (r, remote) => {
      name.value = suggestedName(r);
      url.value = remote.url;
      hint = catalogueCredential(remote);
      const heads = (remote.headers || []).map((x) => x.name).filter(Boolean);
      source.replaceChildren('From the catalogue: ', h('a', { href: r.pageUrl, target: '_blank', rel: 'noopener' }, r.title || r.name), '. ',
        heads.length ? 'It expects ' + heads.join(', ') + ': set that as its credential next. ' : '', 'You can change both fields.');
      showFields(true);
      checkVars();
      const first = url.value.match(VAR);
      if (first) selectVar(first[0]); else name.focus();
    };
    let ask = 0, timer = 0;
    async function find() {
      const term = q.value.trim(), mine = ++ask;
      status.textContent = 'Searching…';
      let res, data = null;
      try {
        res = await fetch('/api/search?remote=streamable-http&limit=8&' + (term ? 'q=' + encodeURIComponent(term) : 'sort=score'), { headers: { Accept: 'application/json' } });
        if (res.ok) data = await res.json();
      } catch (e) { /* shown below */ }
      if (mine !== ask) return;
      if (!data) {
        results.replaceChildren();
        status.textContent = res && res.status === 429 ? 'Too many searches from your address. Wait a minute, or add a custom URL.' : 'The catalogue search didn’t answer. Try again, or add a custom URL.';
        return;
      }
      const hits = [];
      for (const r of data.results || []) {
        const remote = (r.remotes || []).find((x) => x.type === 'streamable-http' && x.url);
        if (remote) hits.push([r, remote]);
      }
      status.textContent = hits.length ? (term ? '' : 'Highest-scoring servers you can add by URL:') : 'No listed server that speaks Streamable HTTP matches. Try other words, or add a custom URL.';
      results.replaceChildren(...hits.map(([r, remote]) => h('li', {},
        h('button', { type: 'button', class: 'cat-hit', onclick: () => pick(r, remote) },
          h('span', { class: 'cat-hit-name' }, r.title || r.name),
          r.summary ? h('span', { class: 'cat-hit-sub' }, r.summary) : null,
          h('code', { class: 'cat-hit-url' }, urlParts(remote.url))))));
    }
    q.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(find, 250); });
    q.addEventListener('keydown', (ev) => {
      if (ev.key !== 'Enter') return;
      ev.preventDefault();
      clearTimeout(timer);
      find();
    });
    url.addEventListener('input', checkVars);
    custom.addEventListener('click', () => {
      name.value = '';
      url.value = '';
      hint = null;
      source.replaceChildren('A server the catalogue doesn’t list, such as a private one.');
      showFields(true);
      checkVars();
      name.focus();
    });
    toSearch.addEventListener('click', () => {
      showFields(false);
      if (!ask) find(); // opened filled in from a catalogue page: no search has run yet
      q.focus();
    });
    const ui = openDialog({
      title: 'Add an MCP server', desc: 'Pick one from the catalogue, or add any server by its URL. It must speak Streamable HTTP. You save its credential next.', wide: true,
      body: h('div', {}, search, fields),
      submit: 'Add server',
      onSubmit: async (v) => {
        const left = v.endpoint_url.match(VAR);
        if (left) throw new Error('Replace ' + left[0] + ' in the endpoint with your own value.');
        const c = await api('POST', d.base + '/connections', { name: v.name.trim(), endpoint_url: v.endpoint_url.trim(), scope: v.scope });
        await refresh(v.scope === 'workspace' ? c.name + ' was added to the gateway.' : 'Server added.');
        const conn = S.d.conns[c.id];
        if (conn) setTimeout(() => credentialDialog(conn, true, hint), 0);
      },
    });
    submit = ui.form.querySelector('.modal-foot button[type=submit]');
    if (pre) {
      pick(pre.tool, pre.remote);
      return;
    }
    showFields(false);
    find();
  }

  /* ---------- Adding a server from its catalogue page ---------- */

  // A catalogue page's "Add to your gateway" goes through sign-in to
  // /console?add=<slug>. pendingAdd holds that server until this page has
  // loaded and the workspace is known; then the workspace's Servers page
  // opens with the Add server dialog filled in. Nothing is added or shared
  // until an owner or admin confirms it there.
  let pendingAdd = null, settled = false;

  async function addFromCatalogue() {
    const q = new URLSearchParams(location.search);
    const slug = q.get('add') || '';
    q.delete('add');
    const rest = q.toString();
    history.replaceState(null, '', location.pathname + (rest ? '?' + rest : '') + location.hash); // a reload doesn't ask again
    let tool = null;
    try {
      const res = await fetch('/api/tools/' + encodeURIComponent(slug), { headers: { Accept: 'application/json' } });
      if (res.ok) tool = await res.json();
    } catch (e) { /* reported below */ }
    const remote = tool && (tool.remotes || []).find((x) => x.type === 'streamable-http' && x.url);
    if (!remote) {
      toast(tool ? (tool.title || tool.name) + ' has no Streamable HTTP endpoint, so it can’t go through a gateway. Its catalogue page shows how to run it locally.'
        : 'That catalogue server couldn’t be loaded. Try again from its page.', 'bad');
      return;
    }
    pendingAdd = { tool, remote, ws: '', until: Date.now() + 10 * 60 * 1000 };
    continueAdd();
  }

  // continueAdd moves a pending catalogue server along: it picks the
  // workspace (asking when there's a choice), opens its Servers page, then
  // the dialog. The workspace pages and lists call it once they're drawn.
  function continueAdd() {
    const p = pendingAdd;
    if (!p || p.asking || !settled || !S.me) return;
    if (Date.now() > p.until) {
      pendingAdd = null;
      return;
    }
    if (!p.ws) {
      const managed = S.me.workspaces.filter((w) => w.role === 'owner' || w.role === 'admin');
      const here = managed.find((w) => w.id === S.id);
      if (here || managed.length === 1) p.ws = (here || managed[0]).id;
      else {
        p.asking = true;
        if (managed.length) chooseWorkspaceDialog(p, managed); else noWorkspaceDialog(p);
        return;
      }
    }
    const target = '#' + encodeURIComponent(p.ws) + '/connections';
    if (location.hash !== target) {
      location.hash = target;
      return;
    }
    if (!S.d || S.d.id !== p.ws) return; // still loading; render() calls back
    pendingAdd = null;
    setTimeout(() => connectionDialog(p), 0);
  }

  // onClosed runs fn when a dialog closes, whether by its buttons or Escape.
  const onClosed = (ui, fn) => ui.form.parentElement.addEventListener('close', fn);

  function chooseWorkspaceDialog(p, managed) {
    const name = p.tool.title || p.tool.name;
    let chosen = false;
    const ui = openDialog({
      title: 'Add ' + name + ' to which workspace?', desc: 'It goes into that workspace’s gateway. You check the details before it’s added.',
      body: h('div', { class: 'form-grid' }, field('Workspace', select('ws', managed.map((w) => [w.id, w.name]), { value: managed[0].id }))),
      submit: 'Continue',
      onSubmit: async (v) => {
        chosen = true;
        p.ws = v.ws;
        p.asking = false;
        setTimeout(continueAdd, 0);
      },
    });
    onClosed(ui, () => { if (!chosen) pendingAdd = null; });
  }

  // noWorkspaceDialog: only owners and admins add servers, so someone who
  // manages no workspace is offered one of their own (or asks an admin).
  // Creating it carries straight on to its Servers page and the dialog.
  function noWorkspaceDialog(p) {
    const name = p.tool.title || p.tool.name;
    const member = S.me.workspaces.length > 0;
    let created = false;
    const ui = openDialog({
      title: 'Add ' + name + ' to a gateway',
      desc: member
        ? 'Only owners and admins add servers to a workspace’s gateway. Ask one to add it, or create a workspace of your own.'
        : 'A gateway belongs to a workspace. Create one to add ' + name + '.',
      body: h('div', { class: 'form-grid' },
        field('Workspace name', input('name', { required: true, maxlength: '60', placeholder: 'e.g. Acme Engineering' })),
        h('p', { class: 'field-hint' }, 'New workspaces are free for 30 days for up to 10 members. After that, US$5 a month for every 10 members.')),
      submit: 'Create workspace',
      onSubmit: async (v) => {
        const w = await api('POST', '/workspaces', { name: v.name.trim() });
        S.me = await api('GET', '/me');
        created = true;
        p.ws = w.id;
        p.asking = false;
        toast('Workspace created.');
        continueAdd();
      },
    });
    onClosed(ui, () => { if (!created) pendingAdd = null; });
  }

  // The header names the API takes for a credential (internal/console).
  const HEADER_NAME = /^[A-Za-z0-9][A-Za-z0-9-]{0,63}$/;
  const RESERVED_HEADERS = /^(host|content-length|content-type|transfer-encoding|connection|cookie|upgrade|te|trailer|accept|mcp-session-id|mcp-protocol-version)$/i;

  // catalogueCredential reads the credential a catalogue remote lists: one
  // of its headers, a secret or required one first, else one named like a
  // credential. Authorization with a Bearer value (or none) is a bearer
  // token; any other header is a custom header. null when none fits.
  function catalogueCredential(remote) {
    const hs = (remote.headers || []).filter((x) => x && HEADER_NAME.test(x.name || '') && !RESERVED_HEADERS.test(x.name));
    const x = hs.find((y) => y.isSecret) || hs.find((y) => y.isRequired) || hs.find((y) => /auth|key|token|secret|pass|cred/i.test(y.name));
    if (!x) return null;
    const value = String(x.value || '').trim();
    const bearer = /^authorization$/i.test(x.name) && (!value || /^bearer\s/i.test(value));
    return { kind: bearer ? 'bearer' : 'header', header: x.name, value, about: String(x.description || '').trim().slice(0, 200), required: !!(x.isSecret || x.isRequired) };
  }

  // credentialDialog sets how the gateway signs in to a server: OAuth
  // (ADR-0008), a bearer token, a custom header, or nothing. It asks the
  // server first and picks the likely choice. hint, for a server just added
  // from the catalogue, is what its entry lists (catalogueCredential): that
  // is picked first, and only OAuth, or a server that answers without a
  // credential when the header isn't required, replaces it.
  function credentialDialog(c, fresh, hint) {
    const base = S.d.base + '/connections/' + c.id;
    const oauthNow = c.credential === 'oauth' || c.status === 'reconnect_required';
    const kind = select('kind', [['oauth', 'Sign in with OAuth'], ['bearer', 'Bearer token'], ['header', 'Custom header'], ['none', 'No credential needed']],
      { value: oauthNow ? 'oauth' : hint ? hint.kind : 'bearer' });
    const header = input('header_name', { placeholder: 'e.g. X-API-Key', maxlength: '100', spellcheck: 'false' });
    if (hint && hint.kind === 'header') header.value = hint.header;
    const headerField = field('Header name', header);
    // A template with more than a {placeholder}, such as "Token {key}", is
    // shown: the whole value goes in the secret. A literal value (an example
    // or a default) is never shown, and the secret is never filled in.
    const shape = hint && /\{[^{}]*\}/.test(hint.value) && !/^\{[^{}]*\}$/.test(hint.value) ? ' as ' + hint.value : '';
    const fromCatalogue = hint ? h('p', { class: 'field-hint' }, 'Its catalogue entry lists ' + hint.header + shape + '.' + (hint.about ? ' ' + hint.about : '')) : null;
    const secret = input('value', { type: 'password', autocomplete: 'new-password', placeholder: 'Paste the token or key', spellcheck: 'false' });
    const secretField = field('Secret', secret, { hint: 'Sealed at once with a key only the gateway holds. Nobody can read it back, including you.' });
    const probe = h('span', {}, 'Checking how ' + c.name + ' signs in…');
    const clientId = input('client_id', { maxlength: '2048', spellcheck: 'false', placeholder: 'From the OAuth app you created' });
    const clientSecret = input('client_secret', { type: 'password', autocomplete: 'new-password', maxlength: '2048', spellcheck: 'false' });
    const clientBox = h('div', { class: 'form-grid', hidden: true });
    let touched = false, needsClient = false, submit = null;
    const sync = () => {
      const k = kind.value;
      headerField.hidden = k !== 'header';
      secretField.hidden = k !== 'bearer' && k !== 'header';
      header.required = k === 'header';
      secret.required = k === 'bearer' || k === 'header';
      clientBox.hidden = k !== 'oauth' || !needsClient;
      clientId.required = k === 'oauth' && needsClient;
      if (submit) submit.textContent = k === 'oauth' ? 'Continue to sign in' : 'Save credential';
    };
    const showClient = (redirectURI, issuer) => {
      needsClient = true;
      clientBox.replaceChildren(
        h('p', { class: 'field-hint' }, c.name + ' doesn’t let mcpkg register itself. Create an OAuth app' + (issuer ? ' at ' + issuer : '') +
          ' with this redirect URI, then paste its client ID, and its secret if it has one.'),
        copyField(redirectURI, 'redirect URI'),
        field('Client ID', clientId),
        field('Client secret', clientSecret, { optional: true }));
      sync();
    };
    kind.addEventListener('change', () => { touched = true; sync(); });
    secret.addEventListener('input', () => { touched = true; });
    const ui = openDialog({
      title: 'Credential for ' + c.name,
      desc: fresh ? c.name + ' was added. Tell the gateway how to sign in to it.'
        : c.status === 'reconnect_required' ? 'mcpkg’s sign-in to ' + c.name + ' has ended. Sign in again to use it.'
          : c.credential === 'oauth' ? 'mcpkg is signed in with OAuth. Signing in again, or saving another credential, replaces it.'
            : 'Saving replaces the credential stored now.',
      body: h('div', { class: 'form-grid' }, field('Type', kind, { hint: probe }), fromCatalogue, clientBox, headerField, secretField),
      submit: 'Save credential',
      onSubmit: async (v) => {
        if (v.kind === 'oauth') {
          const r = await api('POST', base + '/oauth/start', needsClient ? { client_id: v.client_id.trim(), client_secret: v.client_secret } : {});
          if (r.needs_client) {
            showClient(r.redirect_uri, r.issuer);
            clientId.focus();
            throw new Error('Paste the client ID of the OAuth app you created at ' + (r.issuer || 'the server') + ', then continue.');
          }
          location.href = r.authorize_url;
          return true; // the browser leaves for the server's sign-in page
        }
        await api('PUT', base + '/credential',
          { kind: v.kind, header_name: v.kind === 'header' ? v.header_name.trim() : '', value: v.kind === 'none' ? '' : v.value });
        await refresh('Credential saved for ' + c.name + '.');
      },
    });
    submit = ui.form.querySelector('button[type=submit]');
    sync();
    if (hint) secret.focus(); // the type and header are filled in: the secret is what's left
    api('GET', base + '/oauth').then((p) => {
      if (p.oauth) {
        probe.textContent = c.name + ' signs in with OAuth at ' + p.issuer + '. You’ll approve access there, then come back here.';
        if (p.registration === 'manual' && !p.has_client) showClient(p.redirect_uri, p.issuer);
        if (!touched) kind.value = 'oauth';
      } else if (p.no_credential && hint && hint.required && !touched) {
        probe.textContent = c.name + ' answered without a credential, but its catalogue entry says ' + hint.header + ' is needed, so that stays picked.';
      } else if (p.no_credential) {
        probe.textContent = c.name + ' answers without a credential, so it needs no sign-in.';
        if (!touched) kind.value = 'none';
      } else {
        probe.textContent = 'OAuth sign-in isn’t available for ' + c.name + ': ' + sentence(p.reason || 'unknown reason');
      }
      sync();
    }).catch((e) => { probe.textContent = 'Couldn’t check how ' + c.name + ' signs in. ' + e.message; });
  }

  /* ---------- Gateways ---------- */

  function pageGateways() {
    const d = S.d, gws = d.access.gateways;
    const create = d.auditor ? null : btn('Create gateway', { ic: 'plus', onclick: gatewayDialog });
    const head = pageHead('Gateways', 'A gateway is one MCP URL for a set of servers. Most workspaces need only the default one; extra gateways and personal gateways are for advanced setups.', create ? [create] : []);
    if (!gws.length) {
      return stack(head, card({ body: empty('gateway', 'No gateways yet', 'Create a gateway, add connections to it, then connect claude.ai, Claude Code or Cursor with its URL.', d.auditor ? null : btn('Create gateway', { ic: 'plus', onclick: gatewayDialog })) }));
    }
    return stack(head, gws.map(gatewayCard));
  }

  function gatewayCard(g) {
    const d = S.d;
    const canEdit = d.manager || g.kind === 'personal';
    const chips = g.connections.map((cid) => h('span', { class: 'chip' }, d.connName(cid),
      canEdit ? h('button', {
        type: 'button', class: 'chip-x', title: 'Remove', 'aria-label': 'Remove ' + d.connName(cid) + ' from ' + g.name,
        onclick: () => act(() => api('DELETE', d.base + '/gateways/' + g.id + '/connections/' + cid), d.connName(cid) + ' removed from ' + g.name + '.'),
      }, icon('x')) : null));
    const free = d.access.connections.filter((c) => !g.connections.includes(c.id));
    const addConn = canEdit && free.length
      ? inlineForm([select('connection', free.map((c) => [c.id, c.name]), { placeholder: 'Add a connection…', required: true })], 'Add',
        (v) => mutate(() => api('PUT', d.base + '/gateways/' + g.id + '/connections/' + v.connection), d.connName(+v.connection) + ' added to ' + g.name + '.'))
      : null;
    const mode = (label, value) => {
      const on = (g.tool_mode === 'discovery') === (value === 'discovery');
      return h('button', {
        type: 'button', 'aria-pressed': on ? 'true' : 'false', disabled: !canEdit,
        onclick: on ? null : (ev) => act(() => api('PATCH', d.base + '/gateways/' + g.id, { tool_mode: value }), 'Tool listing changed for ' + g.name + '.', ev.currentTarget),
      }, label);
    };
    return h('section', { class: 'card gw-card' },
      h('div', { class: 'card-head' },
        h('div', {}, h('h2', {}, g.name, ' ', pill(g.kind === 'shared' ? 'Shared' : 'Personal', g.kind === 'shared' ? 'accent' : ''), d.gw && d.gw.id === g.id ? [' ', pill('Default', 'ok')] : null),
          h('p', {}, g.kind === 'personal' ? 'Only its owner can use it.' : d.gw && d.gw.id === g.id
            ? 'The workspace gateway. Owners and admins use every tool; others use what you share from People.'
            : 'Owners and admins use every tool; others need access rules.')),
        h('div', { class: 'actions' }, d.auditor ? null : btn('Create token', { kind: 'secondary', size: 'sm', ic: 'key', onclick: () => tokenDialog(g) }))),
      cardBody(h('dl', { class: 'kv-rows' },
        kvRow('MCP URL', copyField(mcpURL(g), 'MCP URL')),
        kvRow('Connections', h('div', { class: 'chip-row' }, chips.length ? chips : muted('None yet. Add one to expose its tools.')), addConn),
        kvRow('Tool listing', h('div', {}, h('div', { class: 'seg', role: 'group', 'aria-label': 'Tool listing for ' + g.name }, mode('All tools', 'direct'), mode('Search + call', 'discovery'))),
          h('p', { class: 'field-hint' }, 'Search + call lists only search_tools and call_tool, so models load fewer tool schemas.')),
        kvRow('Connect a client', h('div', { class: 'connect-grid' },
          h('div', {}, h('b', {}, 'claude.ai and Claude Desktop'), h('p', { class: 'field-hint' }, 'Settings → Connectors → Add custom connector. Paste the MCP URL, then click Allow when asked.')),
          h('div', {}, h('b', {}, 'Claude Code, Cursor and others'), h('p', { class: 'field-hint' }, 'Create a token and send it as an Authorization: Bearer header.')))))));
  }

  function gatewayDialog() {
    const d = S.d;
    const kinds = d.manager ? [['shared', 'Shared: members reach it through access rules'], ['personal', 'Personal: only you']] : [['personal', 'Personal: only you']];
    openDialog({
      title: 'Create a gateway', desc: 'You get one MCP URL. Then add connections to it.',
      body: h('div', { class: 'form-grid' },
        field('Name', input('name', { required: true, maxlength: '60', placeholder: 'e.g. Engineering' })),
        field('Kind', select('kind', kinds, { value: d.manager ? 'shared' : 'personal' }))),
      submit: 'Create gateway',
      onSubmit: async (v, ui) => {
        const g = await api('POST', d.base + '/gateways', { name: v.name.trim(), kind: v.kind });
        await refresh(); // the dialog itself shows the result
        ui.show(h('div', { class: 'form-grid' },
          h('div', { class: 'alert ok' }, icon('ok'), h('p', {}, g.name + ' is ready. This is its MCP URL:')),
          copyField(location.origin + '/mcp/' + g.public_id, 'MCP URL'),
          h('p', { class: 'field-hint' }, g.kind === 'shared'
            ? 'Owners and admins can use it at once; others need access rules. Next, add servers to it.'
            : 'Next, add servers to it.')));
        return true;
      },
    });
  }

  function tokenDialog(g) {
    const slug = g.name.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '') || 'mcpkg';
    openDialog({
      title: 'Create a token for ' + g.name, desc: 'For Claude Code, Cursor and other clients that send a header. The token acts as you, with your access.',
      body: h('div', { class: 'form-grid' }, field('Token name', input('name', { required: true, maxlength: '60', placeholder: 'e.g. claude-code-laptop' }), { hint: 'Helps you recognise it later under Clients.' })),
      submit: 'Create token',
      onSubmit: async (v, ui) => {
        const t = await api('POST', S.d.base + '/gateways/' + g.id + '/tokens', { name: v.name.trim() || 'client' });
        await refresh(); // the dialog itself shows the result
        ui.show(h('div', { class: 'form-grid' },
          h('div', { class: 'alert warn' }, icon('lock'), h('p', {}, 'Copy the token now. It is shown only once; if you lose it, revoke it and create a new one.')),
          block('Token', copyField(t.token, 'token')),
          block('Claude Code', copyField('claude mcp add --transport http ' + slug + ' ' + t.url + ' --header "Authorization: Bearer ' + t.token + '"', 'command')),
          h('p', { class: 'field-hint' }, 'Other clients: send Authorization: Bearer <token> to ', t.url, '.')));
        return true;
      },
    });
  }

  /* ---------- Access ---------- */

  function pageAccess(sub) {
    const d = S.d, rules = Array.isArray(d.access.grants);
    const tabs = [];
    if (rules) tabs.push(['groups', 'Groups'], ['rules', 'Access rules']);
    tabs.push(['check', 'Check access']);
    if (!tabs.some(([k]) => k === sub)) sub = rules ? 'rules' : 'check';
    const actions = [];
    if (d.manager && sub === 'groups') actions.push(btn('New group', { ic: 'plus', onclick: groupDialog }));
    if (d.manager && sub === 'rules') actions.push(btn('Add rule', { ic: 'plus', onclick: () => ruleDialog() }));
    const nav = h('nav', { class: 'subtabs', 'aria-label': 'Access sections' },
      tabs.map(([k, label]) => h('a', { href: link('access', k), 'aria-current': k === sub ? 'page' : null }, label)));
    const body = { groups: tabGroups, rules: tabRules, check: tabCheck }[sub]();
    return stack(pageHead('Access rules', 'Groups, allow and deny rules, and access checks. Owners and admins need no rules, and sharing from People writes them for you.', actions), nav, body);
  }

  function inviteDialog() {
    const d = S.d;
    const roles = d.ws.role === 'owner' ? [['member', 'Member'], ['admin', 'Admin'], ['auditor', 'Auditor']] : [['member', 'Member'], ['auditor', 'Auditor']];
    openDialog({
      title: 'Invite a member', desc: 'Create a link and send it to them. It works once and expires in 7 days.',
      body: h('div', { class: 'form-grid' }, field('Role', select('role', roles, { value: 'member' }), { hint: 'Members use gateways that rules let them into. Admins manage the workspace. Auditors can look but not call tools.' })),
      submit: 'Create invite link',
      onSubmit: async (v, ui) => {
        const inv = await api('POST', d.base + '/invites', { role: v.role });
        await refresh(); // the dialog itself shows the result
        ui.show(h('div', { class: 'form-grid' },
          h('div', { class: 'alert warn' }, icon('lock'), h('p', {}, 'Copy the link now: it is shown only once. Anyone with it can join as ' + v.role + ' until it is used or expires.')),
          copyField(inv.url, 'invite link')));
        return true;
      },
    });
  }

  function tabGroups() {
    const d = S.d, groups = d.access.groups;
    if (!groups.length) {
      return card({ body: empty('users', 'No groups yet', 'A group lets one rule cover many members, for example Engineering or Support.', d.manager ? btn('New group', { ic: 'plus', onclick: groupDialog }) : null) });
    }
    const rows = groups.map((g) => {
      const free = d.ws.members.filter((m) => !g.members.includes(m.id));
      return [
        h('span', { class: 'cell-main' }, g.name),
        h('div', { class: 'chip-row' }, g.members.length ? g.members.map((pid) => h('span', { class: 'chip' }, d.memberName(pid))) : muted('No members yet')),
        d.manager && free.length
          ? inlineForm([select('principal', free.map((m) => [m.id, m.name || m.email]), { placeholder: 'Add a member…', required: true })], 'Add',
            (v) => mutate(() => api('PUT', d.base + '/groups/' + g.id + '/members/' + v.principal), d.memberName(+v.principal) + ' added to ' + g.name + '.'))
          : null,
      ];
    });
    return card({ body: dtable([{ label: 'Group' }, { label: 'Members' }, { label: '', cls: 'act' }], rows, 'Groups') });
  }

  function groupDialog() {
    openDialog({
      title: 'New group', desc: 'Add members to it, then use it in access rules.',
      body: h('div', { class: 'form-grid' }, field('Name', input('name', { required: true, maxlength: '60', placeholder: 'e.g. Engineering' }))),
      submit: 'Create group',
      onSubmit: async (v) => { await api('POST', S.d.base + '/groups', { name: v.name.trim() }); await refresh('Group created.'); },
    });
  }

  function subject(g) {
    const d = S.d;
    return g.principal_id
      ? h('span', { class: 'who' }, d.memberMark(g.principal_id), d.memberName(g.principal_id))
      : h('span', { class: 'who' }, h('span', { class: 'avatar sq' }, icon('users')), 'Group: ' + d.groupName(g.group_id));
  }
  function ruleText(g) {
    const d = S.d;
    const who = g.principal_id ? d.memberName(g.principal_id) : 'group ' + d.groupName(g.group_id);
    if (!g.connection_id) return cap(g.effect) + ' ' + who + ' into ' + (g.gateway_id ? d.gwName(g.gateway_id) : 'any gateway') + '.';
    return cap(g.effect) + ' ' + who + ' to call ' + (g.tool || 'every tool') + ' on ' + d.connName(g.connection_id) + (g.gateway_id ? ' through ' + d.gwName(g.gateway_id) : '') + '.';
  }

  function tabRules() {
    const d = S.d, grants = d.access.grants;
    const howto = h('div', { class: 'alert info' }, icon('info'), h('div', {},
      h('p', {}, h('b', {}, 'How access works. '), 'Owners and admins need no rules. For anyone else, a call through a shared gateway needs two allow rules:'),
      h('ul', { class: 'legend-list' },
        h('li', {}, h('b', {}, 'Gateway access'), ': Who and Gateway set, Connection empty. Lets them into the gateway.'),
        h('li', {}, h('b', {}, 'Connection use'), ': Who and Connection set. Lets them call its tools; a Gateway or Tool only narrows it.')),
      h('p', {}, 'A connection’s owner needs only gateway access. A deny always wins.')));
    if (!grants.length) {
      return stack(howto, card({ body: empty('shield', 'No access rules yet', 'Sharing from People adds the rules people need. Add your own here for groups, other gateways or deny rules.', d.manager ? btn('Add rule', { ic: 'plus', onclick: () => ruleDialog() }) : null) }));
    }
    const rows = grants.map((g) => [
      pill(g.effect === 'deny' ? 'Deny' : 'Allow', g.effect === 'deny' ? 'bad' : 'ok', true),
      g.connection_id ? 'Connection use' : 'Gateway access',
      subject(g),
      g.gateway_id ? d.gwName(g.gateway_id) + (g.connection_id ? ' only' : '') : muted('Any'),
      g.connection_id ? d.connName(g.connection_id) : muted('—'),
      g.tool ? h('code', {}, g.tool) : muted(g.connection_id ? 'All tools' : '—'),
      g.require_approval ? pill('Required', 'warn') : muted('No'),
      d.manager ? btn('Remove', {
        kind: 'danger-ghost', size: 'sm', aria: 'Remove rule: ' + ruleText(g),
        onclick: () => confirmDialog({ title: 'Remove this rule?', text: ruleText(g) + ' Calls that depend on it stop working at once.', confirm: 'Remove rule', run: () => api('DELETE', d.base + '/grants/' + g.id), ok: 'Rule removed.' }),
      }) : null,
    ]);
    return stack(howto, card({
      body: dtable([{ label: 'Effect' }, { label: 'Type' }, { label: 'Who' }, { label: 'Gateway' }, { label: 'Connection' }, { label: 'Tool' }, { label: 'Approval' }, { label: '', cls: 'act' }], rows, 'Access rules'),
    }));
  }

  function describeRule(v) {
    const d = S.d;
    const who = !v.who ? 'They' : v.who[0] === 'p' ? d.memberName(+v.who.slice(1)) : 'Everyone in ' + d.groupName(+v.who.slice(1));
    const deny = v.effect === 'deny';
    if (v.type === 'connection') {
      if (!v.connection) return 'Pick a connection.';
      const what = ((v.tool || '').trim() || 'every tool') + ' on ' + d.connName(+v.connection);
      return deny
        ? who + ' cannot call ' + what + (v.gateway ? ' through ' + d.gwName(+v.gateway) : ' through any gateway') + '.'
        : who + ' can call ' + what + (v.gateway ? ', only through ' + d.gwName(+v.gateway) : ', through any gateway they can enter') +
          '. They also need gateway access, a separate rule, unless they own the connection.';
    }
    if (!v.gateway) return 'Pick a gateway.';
    return deny
      ? who + ' cannot use ' + d.gwName(+v.gateway) + ' at all.'
      : who + ' can enter ' + d.gwName(+v.gateway) + '. Connections they don’t own also need a connection use rule.';
  }

  // ruleDialog adds a rule. pre fills it in: { type, who, gateway, connection, tool, after }.
  function ruleDialog(pre) {
    pre = pre || {};
    const d = S.d, a = d.access;
    const subjects = d.ws.members.map((m) => ['p' + m.id, (m.name || m.email) + (m.id === d.meId ? ' (you)' : '')])
      .concat(a.groups.map((g) => ['g' + g.id, 'Group: ' + g.name]));
    const gw = select('gateway', a.gateways.map((g) => [g.id, g.name + (g.kind === 'personal' ? ' (personal)' : '')]), { placeholder: 'Choose a gateway', value: pre.gateway });
    const gwLabel = h('span', {}, 'Gateway');
    gw.id = 'f' + (++seq);
    const gwField = h('div', { class: 'field' }, h('label', { class: 'field-label', for: gw.id }, gwLabel), gw);
    const conn = select('connection', a.connections.map((c) => [c.id, c.name]), { placeholder: 'Choose a connection', value: pre.connection });
    const connField = field('Connection', conn);
    const tool = input('tool', { placeholder: 'All tools', value: pre.tool || '', maxlength: '200', spellcheck: 'false' });
    const toolField = field('Tool', tool, { optional: true, hint: 'The exact name the server lists, e.g. ask_question. Once mcpkg can reach the server with its credential, you pick from its list instead.' });
    // With the server's credential saved, the admin ticks tools from the list
    // the server reports instead of typing names. Typing stays for servers
    // whose list can't be fetched.
    const find = input('tool_filter', { type: 'search', placeholder: 'Search tools', spellcheck: 'false', 'aria-label': 'Search tools' });
    find.addEventListener('keydown', (ev) => { if (ev.key === 'Enter') ev.preventDefault(); });
    find.addEventListener('input', () => { if (picker) picker.filter(find.value.trim().toLowerCase()); });
    const pickHost = h('div');
    const pickField = block('Tools', h('div', { class: 'tool-picker' }, find, pickHost));
    let picker = null, pickFor = null, typed = true;
    const pickTools = (id) => {
      if (id === pickFor) return;
      pickFor = id;
      picker = null;
      const c = a.connections.find((x) => String(x.id) === id);
      typed = !c || c.status !== 'ready';
      if (typed) {
        pickHost.replaceChildren();
        return;
      }
      const g = toolGroup(c, [pre.tool && String(pre.connection) === id ? pre.tool : ''], {
        onFail: () => {
          if (picker !== g) return;
          picker = null;
          typed = true;
          sync();
        },
      });
      picker = g;
      g.filter(find.value.trim().toLowerCase());
      pickHost.replaceChildren(g.el);
    };
    // picked describes the ticked tools for the rule summary.
    const picked = () => {
      const names = picker.value().map((x) => x.tool);
      if (names.includes('')) return '';
      if (!names.length) return 'the tools you tick';
      return names.length <= 3 ? names.join(', ') : names.slice(0, 2).join(', ') + ' and ' + (names.length - 2) + ' more tools';
    };
    const summary = h('p', { class: 'rule-summary', 'aria-live': 'polite' });
    const ui = openDialog({
      title: 'Add an access rule',
      body: h('div', { class: 'form-grid' },
        block('Effect', h('div', { class: 'seg', role: 'radiogroup', 'aria-label': 'Effect' }, segRadio('effect', 'allow', 'Allow', true), segRadio('effect', 'deny', 'Deny', false))),
        field('Who', select('who', subjects, { placeholder: 'Choose a member or group', required: true, value: pre.who })),
        h('fieldset', { class: 'choice-list' }, h('legend', { class: 'field-label' }, 'Rule type'),
          choice('type', 'gateway', 'Gateway access', 'Lets them into a gateway.', pre.type !== 'connection'),
          choice('type', 'connection', 'Connection use', 'Lets them call a connection’s tools, optionally one tool or only through one gateway.', pre.type === 'connection')),
        gwField, connField, toolField, pickField, summary),
      submit: 'Add rule',
      onSubmit: async (v) => {
        const body = { effect: v.effect === 'deny' ? 'deny' : 'allow', tool: '' };
        if (v.who[0] === 'p') body.principal_id = +v.who.slice(1); else body.group_id = +v.who.slice(1);
        if (v.type === 'connection') {
          body.connection_id = +v.connection;
          if (v.gateway) body.gateway_id = +v.gateway;
          body.tool = (v.tool || '').trim();
          if (picker && !typed) {
            const names = picker.value().map((x) => x.tool);
            if (!names.length) throw new Error('Tick at least one tool, or All tools.');
            body.tool = names[0];
            if (names.length > 1) {
              // One rule per ticked tool, all added or none.
              delete body.tool;
              body.tools = names;
              await api('POST', d.base + '/grants/batch', body);
              if (pre.after) pre.after();
              await refresh(names.length + ' rules added.');
              return;
            }
          }
        } else {
          body.gateway_id = +v.gateway;
        }
        await api('POST', d.base + '/grants', body);
        if (pre.after) pre.after();
        await refresh('Rule added.');
      },
    });
    const sync = () => {
      const v = Object.fromEntries(new FormData(ui.form).entries());
      const isConn = v.type === 'connection';
      const hasConn = isConn && !!v.connection;
      if (hasConn) pickTools(v.connection);
      connField.hidden = !isConn;
      toolField.hidden = !hasConn || !typed;
      pickField.hidden = !hasConn || typed;
      if (hasConn && !typed) v.tool = picked();
      conn.required = isConn;
      gw.required = !isConn;
      gwLabel.textContent = isConn ? 'Only through gateway (optional)' : 'Gateway';
      gw.options[0].textContent = isConn ? 'Any gateway they can enter' : 'Choose a gateway';
      summary.textContent = describeRule(v);
    };
    ui.form.addEventListener('input', sync);
    ui.form.addEventListener('change', sync);
    sync();
  }

  // explainDenial says why a check failed and which rule would fix it. A Go
  // test checks that every denial reason the policy returns is covered here.
  function explainDenial(reason, n) {
    const d = S.d;
    const add = (rule) => (d.manager ? ' Add ' : ' An owner or admin can add ') + rule + '.';
    return ({
      no_gateway_access: 'No rule lets ' + n.who + ' into ' + n.gw + '.' + add('a gateway access rule (Who: ' + n.who + ', Gateway: ' + n.gw + ')'),
      no_connection_grant: 'No rule lets ' + n.who + ' call ' + n.tool + ' on ' + n.conn + ' through ' + n.gw + '.' + add('a connection use rule (Who: ' + n.who + ', Connection: ' + n.conn + ')'),
      explicit_deny: 'A deny rule matches this call, and a deny always wins.' + (d.manager ? ' Remove it under Access rules to allow the call.' : ''),
      connection_not_in_gateway: n.conn + ' is not in ' + n.gw + '.' + (d.manager ? ' Add it to the gateway first.' : ''),
      personal_connection: n.conn + ' is personal: only its owner can use it, through their own personal gateway.',
      auditor_cannot_invoke: 'Auditors can see the workspace but cannot call tools.',
      inactive_principal: 'This member was removed from the workspace.',
      plan_required: 'This workspace’s plan does not cover gateway calls right now.',
      daily_limit_reached: cap(n.who) + ' reached the daily call limit. It resets at 00:00 UTC.' + (d.manager ? ' Change it under People.' : ''),
    })[reason] || '';
  }

  // fixes offers the one rule or change that would make a denied check pass.
  function fixes(reason, v) {
    const d = S.d;
    if (!d.manager) return [];
    const pid = v.principal ? +v.principal : d.meId;
    const recheck = () => { S.check = { v, auto: true }; };
    const out = [];
    if (reason === 'no_gateway_access') {
      out.push(pid
        ? btn('Allow ' + (v.principal ? d.memberName(pid) : 'me') + ' into ' + d.gwName(+v.gateway), {
          size: 'sm', ic: 'plus',
          onclick: (ev) => { recheck(); act(() => api('POST', d.base + '/grants', { effect: 'allow', principal_id: pid, gateway_id: +v.gateway }), 'Gateway access added.', ev.currentTarget); },
        })
        : btn('Add gateway access rule', { size: 'sm', ic: 'plus', onclick: () => ruleDialog({ type: 'gateway', gateway: v.gateway, after: recheck }) }));
    }
    if (reason === 'no_connection_grant') {
      out.push(btn('Add connection use rule', { size: 'sm', ic: 'plus', onclick: () => ruleDialog({ type: 'connection', who: pid ? 'p' + pid : '', connection: v.connection, tool: v.tool, after: recheck }) }));
    }
    if (reason === 'connection_not_in_gateway') {
      out.push(btn('Add ' + d.connName(+v.connection) + ' to ' + d.gwName(+v.gateway), {
        size: 'sm', ic: 'plus',
        onclick: (ev) => { recheck(); act(() => api('PUT', d.base + '/gateways/' + v.gateway + '/connections/' + v.connection), 'Connection added to the gateway.', ev.currentTarget); },
      }));
    }
    if (reason === 'explicit_deny') out.push(linkBtn('Review access rules', link('access', 'rules')));
    if (reason === 'daily_limit_reached') out.push(linkBtn('Open People', link('people')));
    return out;
  }

  function tabCheck() {
    const d = S.d, a = d.access;
    const err = errorBox();
    const result = h('div', { class: 'result-box', 'aria-live': 'polite' });
    const who = d.ws.role === 'member' ? null
      : select('principal', d.ws.members.filter((m) => m.id !== d.meId).map((m) => [m.id, m.name || m.email]), { placeholder: 'Me' });
    const gw = select('gateway', a.gateways.map((g) => [g.id, g.name]), { placeholder: 'Choose a gateway', required: true });
    const conn = select('connection', a.connections.map((c) => [c.id, c.name]), { placeholder: 'Choose a connection', required: true });
    const tool = input('tool', { placeholder: 'e.g. ask_question', required: true, spellcheck: 'false' });
    const submit = h('button', { type: 'submit', class: 'btn' }, 'Check');
    const form = h('form', { class: 'form-row' }, who ? field('Who', who) : null, field('Gateway', gw), field('Connection', conn), field('Tool', tool), h('div', { class: 'field field-submit' }, submit));
    const run = async () => {
      const v = Object.fromEntries(new FormData(form).entries());
      v.tool = v.tool.trim();
      const r = await api('POST', d.base + '/access-preview', { principal_id: +v.principal || 0, gateway_id: +v.gateway, connection_id: +v.connection, tool: v.tool });
      S.check = { v, auto: false };
      const n = { who: v.principal ? d.memberName(+v.principal) : 'you', gw: d.gwName(+v.gateway), conn: d.connName(+v.connection), tool: v.tool };
      if (r.allowed) {
        result.replaceChildren(h('div', { class: 'alert ok' }, icon('ok'), h('div', {},
          h('p', {}, h('b', {}, 'Allowed' + (r.require_approval ? ', with approval. ' : '. ')), cap(n.who) + ' can call ' + n.tool + ' on ' + n.conn + ' through ' + n.gw + '.'),
          h('p', { class: 'muted small' }, 'Reason code: ' + r.reason + '. Nothing was called.'))));
      } else {
        const fix = fixes(r.reason, v);
        result.replaceChildren(h('div', { class: 'alert bad' }, icon('alert'), h('div', {},
          h('p', {}, h('b', {}, 'Not allowed. '), explainDenial(r.reason, n) || 'This call would be refused.'),
          h('p', { class: 'muted small' }, 'Reason code: ' + r.reason + '. Nothing was called.'),
          fix.length ? h('div', { class: 'alert-actions' }, fix) : null)));
      }
    };
    form.addEventListener('submit', async (ev) => {
      ev.preventDefault();
      err.clear();
      try { await busy(submit, run); } catch (e) { result.replaceChildren(); err.show(e.message); }
    });
    if (S.check) {
      const v = S.check.v;
      if (who && v.principal) who.value = v.principal;
      gw.value = v.gateway;
      conn.value = v.connection;
      tool.value = v.tool;
      if (S.check.auto) {
        S.check.auto = false;
        setTimeout(() => form.requestSubmit(), 0);
      }
    }
    if (!a.gateways.length || !a.connections.length) {
      return card({ title: 'Check access', body: empty('shield', 'Nothing to check yet', 'You need at least one gateway and one connection.', null) });
    }
    return card({ title: 'Check access', desc: 'See whether a call would be allowed, and why. Nothing is called.', body: cardBody(form, err.el, result) });
  }

  /* ---------- Clients ---------- */

  function pageClients() {
    const d = S.d;
    const now = Date.now();
    const tokenRows = d.tokens.map((t) => {
      const expired = new Date(t.expires_at).getTime() < now;
      const mine = d.manager || t.principal_id === d.meId;
      return [
        h('div', {}, h('span', { class: 'cell-main' }, t.name), h('span', { class: 'cell-sub' }, 'Created ' + fmtDate(t.created_at))),
        d.gwName(t.gateway_id), d.memberName(t.principal_id),
        t.revoked ? pill('Revoked', '', true) : expired ? pill('Expired', 'warn', true) : pill('Active', 'ok', true),
        h('span', { title: t.last_used_at ? fmtDateTime(t.last_used_at) : null }, ago(t.last_used_at)),
        fmtDate(t.expires_at),
        !t.revoked && !expired && mine ? btn('Revoke', {
          kind: 'danger-ghost', size: 'sm', aria: 'Revoke token ' + t.name,
          onclick: () => confirmDialog({ title: 'Revoke ' + t.name + '?', text: 'Clients using this token stop working at once. This can’t be undone.', confirm: 'Revoke token', run: () => api('DELETE', d.base + '/tokens/' + t.id), ok: 'Token revoked.' }),
        }) : null,
      ];
    });
    const appRows = d.apps.map((a) => [
      h('span', { class: 'who' }, h('span', { class: 'avatar sq' }, icon('apps')), h('span', { class: 'cell-main' }, a.client_name)),
      d.gwName(a.gateway_id), d.memberName(a.principal_id), fmtDate(a.connected_at),
      h('span', { title: fmtDateTime(a.last_refresh) }, ago(a.last_refresh)),
      d.manager || a.principal_id === d.meId ? btn('Revoke', {
        kind: 'danger-ghost', size: 'sm', aria: 'Revoke ' + a.client_name,
        onclick: () => confirmDialog({ title: 'Revoke ' + a.client_name + '?', text: 'It loses access at once. To connect it again, someone has to allow it again.', confirm: 'Revoke access', run: () => api('DELETE', d.base + '/apps/' + a.id), ok: 'App access revoked.' }),
      }) : null,
    ]);
    return stack(
      pageHead('Clients', 'Tokens for Claude Code, Cursor and other clients, and the apps people allowed with OAuth, such as claude.ai.'),
      card({
        title: 'Gateway tokens', desc: 'A token acts as the person who created it, with their access.',
        actions: [d.auditor || !d.gw ? null : btn('Create token', { kind: 'secondary', size: 'sm', ic: 'key', onclick: () => tokenDialog(d.gw) }),
          advanced() ? linkBtn('Go to gateways', link('gateways'), 'secondary') : null].filter(Boolean),
        body: tokenRows.length
          ? dtable([{ label: 'Token' }, { label: 'Gateway' }, { label: 'Member' }, { label: 'Status' }, { label: 'Last used' }, { label: 'Expires' }, { label: '', cls: 'act' }], tokenRows, 'Gateway tokens')
          : empty('key', 'No tokens yet', 'Create a token to connect Claude Code, Cursor or another client that sends a header.'),
      }),
      card({
        title: 'Connected apps', desc: 'Apps such as claude.ai that someone allowed with OAuth. Revoking one ends its access at once.',
        body: appRows.length
          ? dtable([{ label: 'App' }, { label: 'Gateway' }, { label: 'Member' }, { label: 'Connected' }, { label: 'Last refresh' }, { label: '', cls: 'act' }], appRows, 'Connected apps')
          : empty('apps', 'No connected apps', 'Add the gateway URL as a custom connector in claude.ai; it shows up here after you click Allow.'),
      }));
  }

  /* ---------- Usage ---------- */

  function pageUsage() {
    const d = S.d;
    const rows = [...d.usage].sort((x, y) => y.day.localeCompare(x.day) || y.calls - x.calls);
    const sum = (f) => rows.reduce((n, u) => n + (f(u) ? u.calls : 0), 0);
    const period = select('days', [['7', 'Last 7 days'], ['30', 'Last 30 days'], ['90', 'Last 90 days']], { value: String(d.days) });
    period.setAttribute('aria-label', 'Period');
    period.classList.add('auto');
    period.addEventListener('change', async () => {
      period.disabled = true;
      try {
        const u = await api('GET', d.base + '/usage?days=' + period.value);
        d.days = +period.value;
        d.usage = u.rows || [];
        render(false);
      } catch (e) {
        period.disabled = false;
        toast(e.message, 'bad');
      }
    });
    const stat = (ic, hue, label, value, sub) => h('div', { class: 'card stat' },
      h('div', { class: 'stat-label' }, h('span', { class: 'stat-icon hue-' + hue }, icon(ic)), label),
      h('div', { class: 'stat-value' }, value), h('div', { class: 'stat-sub' }, sub));
    const total = sum(() => true);
    return stack(
      pageHead('Usage', 'Calls through your gateways. Estimated tokens measure MCP payload size (bytes ÷ 4), not a model provider’s bill.', [period]),
      h('div', { class: 'stat-grid' },
        stat('activity', 'indigo', 'Calls', fmtNum(total), 'last ' + d.days + ' days'),
        stat('ok', 'ok', 'Succeeded', fmtNum(sum((u) => u.state === 'succeeded')), total ? Math.round((100 * sum((u) => u.state === 'succeeded')) / total) + '% of calls' : '—'),
        stat('alert', 'bad', 'Denied or failed', fmtNum(sum((u) => u.state === 'denied' || u.state === 'failed')), 'denied by a rule, or the server failed'),
        stat('chart', 'orange', 'Est. tokens', fmtNum(rows.reduce((n, u) => n + u.est_tokens, 0)), 'MCP payload, not a bill')),
      card({
        title: 'By day, member and tool',
        body: rows.length
          ? dtable([{ label: 'Day' }, { label: 'Tool' }, { label: 'Member' }, { label: 'Outcome' }, { label: 'Calls', cls: 'num' }, { label: 'Est. tokens', cls: 'num' }],
            rows.map((u) => [fmtDay(u.day), h('div', {}, h('span', { class: 'mono cell-main' }, u.tool), h('span', { class: 'cell-sub' }, d.connName(u.connection_id))),
              d.memberName(u.principal_id), outcome(u.state), fmtNum(u.calls), fmtNum(u.est_tokens)]), 'Usage')
          : empty('chart', 'No calls in this period', 'Calls through your gateways appear here as they happen.'),
      }));
  }

  /* ---------- Settings ---------- */

  function pageSettings() {
    const d = S.d, p = d.ws.plan;
    const advSwitch = h('input', { type: 'checkbox', checked: advanced() });
    advSwitch.addEventListener('change', () => {
      setAdvanced(advSwitch.checked);
      render(false);
      toast(advSwitch.checked ? 'Advanced controls are on.' : 'Advanced controls are off.');
    });
    return stack(
      pageHead('Settings', 'This workspace and its plan.'),
      card({
        title: 'Workspace',
        body: cardBody(h('dl', { class: 'kv-rows' },
          kvRow('Name', h('span', {}, d.ws.name)),
          kvRow('Workspace ID', copyField(d.ws.id, 'workspace ID')),
          kvRow('Your role', h('span', {}, pill(cap(d.ws.role), 'accent'))))),
      }),
      card({
        title: 'Plan',
        body: cardBody(h('dl', { class: 'kv-rows' },
          kvRow('Status', h('span', {}, pill(planTitle(p), planKind(p), true))),
          p.state === 'trial' ? kvRow('Trial ends', h('span', {}, fmtDate(p.trial_ends_at) + ' (' + plural(daysLeft(p.trial_ends_at), 'day') + ' left)')) : null,
          kvRow('Seats', h('div', {}, h('span', {}, p.seats_used + ' of ' + p.seat_limit + ' used'), meter(p.seats_used, p.seat_limit))),
          kvRow('After the trial', h('span', {}, money(p.monthly_price_cents) + ' a month for your current members')))),
        foot: h('span', {}, 'Free for 30 days for up to 10 members. After that, US$5 a month for every 10 members.'),
      }),
      card({
        title: 'Advanced controls', desc: 'Extra gateways, groups, allow and deny rules, and access checks. Most workspaces never need them.',
        body: cardBody(h('label', { class: 'tool-all' }, advSwitch, 'Show gateways and access rules in the sidebar')),
      }),
      d.ws.role === 'owner' ? null : card({
        title: 'Leave this workspace', desc: 'Your access, tokens and connected apps for it end at once.',
        actions: [btn('Leave workspace', { kind: 'danger-ghost', size: 'sm', onclick: () => leaveDialog(d.id, d.ws.name) })],
      }));
  }

  /* ---------- Account settings ---------- */

  // renderAccount is the account-level settings page: who you are signed in
  // as, and the AI clients you connected to the catalogue (N3). The server
  // writes that list into the page as plain forms (template
  // #catalogue-connections), so Disconnect posts one and comes back here.
  function renderAccount() {
    renderSidebarLite('account');
    document.title = 'Account settings · ' + SITE;
    const a = S.me.account;
    const tpl = document.getElementById('catalogue-connections');
    const out = h('form', { method: 'post', action: '/signout' }, btn('Sign out', { type: 'submit', kind: 'secondary', size: 'sm', ic: 'logout' }));
    main().replaceChildren(h('div', { class: 'app-inner' }, inviteBanner(), stack(
      pageHead('Account settings', 'Your sign-in, and the AI clients you connected to the ' + SITE + ' catalogue.'),
      card({
        title: 'Profile', actions: [out],
        body: cardBody(h('dl', { class: 'kv-rows' },
          kvRow('Name', h('span', {}, a.name || '—')),
          kvRow('Email', a.email ? h('span', {}, a.email) : muted('Not shared, or not verified')),
          kvRow('Signed in with', h('span', {}, providerName(a.provider))))),
      }),
      card({
        title: 'Catalogue connections',
        desc: 'AI clients that search the catalogue as you, at ' + location.origin + '/mcp/catalogue. Disconnect one to sign it out at once.',
        body: cardBody(tpl ? tpl.content.cloneNode(true) : muted('Reload the page to see them.')),
      }),
      h('p', { class: 'field-hint' }, 'What we keep and why: ', h('a', { href: '/privacy' }, 'privacy policy'), '.'))));
  }

  /* ---------- Shared with me (ADR-0007) ---------- */

  // renderShared is the account-level page for gateways other people shared
  // with you: invitations to accept or decline, and memberships to leave.
  async function renderShared() {
    renderSidebarLite('shared');
    document.title = 'Shared with me · ' + SITE;
    showLoading();
    const [inv, sh] = await Promise.all([api('GET', '/invites'), api('GET', '/shared')]);
    S.invites = inv.invites || [];
    renderSidebarLite('shared');
    const acct = S.me.account, shared = sh.shared || [];
    const parts = [pageHead('Shared with me', 'Gateways other people shared with you' + (acct.email ? ' at ' + acct.email : '') + '. You can leave any of them at any time.')];
    if (!acct.email) {
      parts.push(h('div', { class: 'alert warn' }, icon('alert'), h('p', {}, 'Your sign-in didn’t share a verified email address, so invitations can’t find you. Sign in with Google, or with a GitHub account whose primary email is verified.')));
    }
    parts.push(S.invites.map(inviteCard), shared.map(sharedCard));
    if (!S.invites.length && !shared.length) {
      parts.push(card({ body: empty('inbox', 'Nothing shared with you yet', 'When someone shares their gateway with you, the invitation shows up here for 24 hours.') }));
    }
    main().replaceChildren(h('div', { class: 'app-inner' }, stack(parts)));
    settled = true;
    continueAdd();
  }

  function sharedChips(tools) {
    return (tools || []).map((t) => h('span', { class: 'chip', title: t.expires_at ? 'Until ' + fmtDateTime(t.expires_at) : null },
      t.tool ? h('code', {}, t.tool) : 'All tools', ' · ' + t.connection));
  }

  async function sharedAct(fn, msg, button) {
    try {
      await busy(button, fn);
      S.me = await api('GET', '/me');
      await renderShared();
      toast(msg);
    } catch (e) {
      toast(e.message, 'bad');
    }
  }

  function inviteCard(i) {
    const tools = sharedChips(i.tools);
    return card({
      title: i.from + ' shared ' + i.workspace + ' with you',
      desc: (i.from_email ? 'From ' + i.from_email + '. ' : '') + 'Accept within ' + hoursLeft(i.expires_at) + '.',
      actions: [
        btn('Decline', { kind: 'secondary', size: 'sm', onclick: (ev) => sharedAct(() => api('POST', '/invites/' + i.id + '/decline'), 'Invitation declined.', ev.currentTarget) }),
        btn('Accept', { size: 'sm', ic: 'check', onclick: (ev) => sharedAct(() => api('POST', '/invites/' + i.id + '/accept'), 'You joined ' + i.workspace + '. Connect with its gateway URL below.', ev.currentTarget) }),
      ],
      body: cardBody(h('dl', { class: 'kv-rows' },
        kvRow('You can call', h('div', { class: 'chip-row' }, tools.length ? tools : muted('Nothing yet'))),
        kvRow('Daily limit', h('span', {}, i.daily_limit ? fmtNum(i.daily_limit) + ' calls a day' : 'No limit')),
        kvRow('Access ends', h('span', {}, i.access_expires_at ? fmtDate(i.access_expires_at) : 'Never')))),
    });
  }

  function sharedCard(s) {
    const tools = s.every_tool ? [pill('Every tool', 'accent')] : sharedChips(s.tools);
    const role = { admin: 'an admin', auditor: 'an auditor' }[s.role] || 'a member';
    const until = (s.tools || []).map((t) => t.expires_at).filter(Boolean).sort()[0];
    return card({
      title: s.workspace, desc: (s.owner ? 'Shared by ' + s.owner + '. ' : '') + 'You are ' + role + '.',
      actions: [linkBtn('Open', '#' + encodeURIComponent(s.workspace_id), 'secondary'),
        btn('Leave', { kind: 'danger-ghost', size: 'sm', aria: 'Leave ' + s.workspace, onclick: () => leaveDialog(s.workspace_id, s.workspace) })],
      body: cardBody(h('dl', { class: 'kv-rows' },
        s.gateway_url ? kvRow('Gateway URL', copyField(s.gateway_url, 'gateway URL')) : null,
        kvRow('You can call', h('div', { class: 'chip-row' }, tools.length ? tools : muted('Nothing right now'))),
        kvRow('Calls today', h('span', {}, fmtNum(s.calls_today) + (s.daily_limit ? ' of ' + fmtNum(s.daily_limit) + ' (resets at 00:00 UTC)' : ' · no daily limit'))),
        until ? kvRow('Access ends', h('span', {}, fmtDate(until))) : null,
        kvRow('Connect', h('p', { class: 'field-hint' }, 'claude.ai: Settings → Connectors → Add custom connector, paste the URL, then Allow. Claude Code and others: open the workspace and create a token.')))),
    });
  }

  function leaveDialog(wsId, name) {
    openDialog({
      title: 'Leave ' + name + '?', submit: 'Leave', danger: true,
      body: h('p', { class: 'confirm-text' }, 'You lose access at once: your tokens and connected apps for it stop working. To come back, someone has to share it with you again.'),
      onSubmit: async () => {
        await api('POST', '/workspaces/' + encodeURIComponent(wsId) + '/leave');
        S.me = await api('GET', '/me');
        if (S.id === wsId) { S.id = ''; S.d = null; }
        if (parseHash().ws === 'shared') await renderShared(); else location.hash = 'shared';
        toast('You left ' + name + '.');
      },
    });
  }

  /* ---------- Invitations ---------- */

  // /invite#token: accept after sign-in. The token rides in the fragment,
  // which the browser never sends to the server; it is kept in
  // sessionStorage across the sign-in round trip.
  async function acceptInvite() {
    const fromHash = location.hash.slice(1);
    if (fromHash) {
      try { sessionStorage.setItem('mcpkg-invite', fromHash); } catch (e) { /* private mode */ }
      history.replaceState(null, '', location.pathname);
    }
    let token = fromHash;
    try { token = token || sessionStorage.getItem('mcpkg-invite') || ''; } catch (e) { /* ignore */ }
    // replaceChildren writes anything that is not a node as text, so spread
    // the actions and leave out a missing subtitle rather than passing null.
    const view = (title, sub, ...rest) => app.replaceChildren(h('span', { class: 'auth-mark', 'aria-hidden': 'true' }, '{}'),
      h('h1', {}, title), ...(sub ? [h('p', { class: 'auth-sub' }, sub)] : []), ...rest);
    if (!token) {
      view('This invite link is incomplete', 'Ask the person who invited you for a new link.', h('a', { class: 'btn secondary lg block', href: '/console' }, 'Go to your dashboard'));
      return;
    }
    let me;
    try {
      me = await fetch('/api/v1/me', { credentials: 'same-origin' });
    } catch (e) {
      view('Couldn’t open the invitation', 'Check your connection, then reload this page.');
      return;
    }
    if (me.status === 401) {
      view('You’re invited', 'Sign in to join the workspace. Your invitation waits while you do.', h('a', { class: 'btn lg block', href: '/signin?next=/invite' }, 'Sign in to accept'));
      return;
    }
    view('Joining the workspace…', 'One moment.');
    try {
      const r = await api('POST', '/invites/accept', { token });
      try { sessionStorage.removeItem('mcpkg-invite'); } catch (e) { /* ignore */ }
      location.href = '/console#shared';
    } catch (e) {
      view('Couldn’t join the workspace', null, h('div', { class: 'alert bad', role: 'alert' }, icon('alert'), h('p', {}, e.message)),
        h('a', { class: 'btn secondary lg block', href: '/console' }, 'Go to your dashboard'));
    }
  }

  // oauthOutcome reports how an upstream OAuth sign-in went (ADR-0008); the
  // server's callback adds it to the console's URL.
  function oauthOutcome() {
    const q = new URLSearchParams(location.search);
    const ok = q.get('oauth'), bad = q.get('oauth_error');
    if (!ok && !bad) return;
    history.replaceState(null, '', location.pathname + location.hash);
    if (ok) {
      toast('Signed in. The server is ready to use.');
      return;
    }
    const msgs = {
      signed_out: 'Sign in to mcpkg, then start the server’s sign-in again.',
      expired: 'That sign-in took more than 10 minutes or was already used. Start it again.',
      account: 'That sign-in was started from another mcpkg account.',
      denied: 'The sign-in was cancelled at the server.',
      issuer: 'The sign-in came back from a different authorization server, so mcpkg refused it.',
      forbidden: 'You can no longer manage that server, so the sign-in wasn’t saved.',
      per_member: 'This connection uses per-member accounts, and per-member sign-in isn’t available yet, so the sign-in wasn’t saved. An admin can switch the connection back to shared.',
      failed: 'The server’s sign-in didn’t complete. Try again.',
    };
    toast(msgs[bad] || msgs.failed, 'bad');
  }

  if (app.dataset.page === 'invite') acceptInvite();
  else {
    // /account is this page opened at the account settings (old links and
    // sign-in's next=/account land there); keep one address for the page.
    if (location.pathname === '/account') history.replaceState(null, '', '/console#account');
    oauthOutcome();
    window.addEventListener('hashchange', route);
    route();
  }

  // "Add to your gateway" on a catalogue page leads here as /console?add=<slug>.
  if (app.dataset.page !== 'invite' && new URLSearchParams(location.search).has('add')) addFromCatalogue();
})();
