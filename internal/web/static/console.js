// mcpkg console: a small client for /api/v1. No framework and no inline
// script (the CSP allows only same-origin script files). Every value from the
// API is inserted with textContent, never as HTML.
'use strict';
(function () {
  const app = document.getElementById('app');
  if (!app) return;

  async function api(method, path, body) {
    const opts = { method, credentials: 'same-origin', headers: {} };
    if (method !== 'GET') {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body || {});
    }
    const res = await fetch('/api/v1' + path, opts);
    if (res.status === 204) return null;
    let data = null;
    try { data = await res.json(); } catch (e) { /* not JSON */ }
    if (res.status === 401) { location.href = '/signin?next=' + encodeURIComponent(location.pathname); throw new Error('sign in first'); }
    if (!res.ok) throw new Error((data && data.error) || ('HTTP ' + res.status));
    return data;
  }

  function h(tag, attrs, ...kids) {
    const el = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v == null || v === false) continue;
      if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
      else if (k === 'class') el.className = v;
      else if (k === 'value') el.value = v;
      else el.setAttribute(k, v === true ? '' : String(v));
    }
    for (const kid of kids.flat()) {
      if (kid == null || kid === false) continue;
      el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
    }
    return el;
  }

  let flashEl = null;
  function flash(msg, bad) {
    if (!flashEl) return;
    flashEl.replaceChildren(msg ? h('div', { class: 'callout ' + (bad ? 'bad' : 'ok') }, msg) : '');
  }

  // run wraps an action: show its error, then re-render on success.
  async function run(fn, okMsg) {
    try {
      const out = await fn();
      if (okMsg) flash(okMsg);
      route();
      return out;
    } catch (e) {
      flash(e.message, true);
      return null;
    }
  }

  function field(name, label, input) {
    return h('label', { class: 'field' }, h('span', {}, label), input || h('input', { name }));
  }
  function select(name, options, first) {
    return h('select', { name }, first ? h('option', { value: '' }, first) : null,
      options.map(([v, t]) => h('option', { value: v }, t)));
  }
  function formOf(children, submitLabel, onSubmit) {
    const f = h('form', { class: 'inline-form' }, children, h('button', { type: 'submit', class: 'btn-small' }, submitLabel));
    f.addEventListener('submit', (ev) => {
      ev.preventDefault();
      onSubmit(Object.fromEntries(new FormData(f).entries()), f);
    });
    return f;
  }
  function table(head, rows) {
    if (!rows.length) return h('p', { class: 'muted' }, 'None yet.');
    return h('div', { class: 'table-wrap' }, h('table', { class: 'console-table' },
      h('thead', {}, h('tr', {}, head.map((x) => h('th', {}, x)))),
      h('tbody', {}, rows.map((r) => h('tr', {}, r.map((c) => h('td', {}, c)))))));
  }
  function secret(label, value, extra) {
    const input = h('input', { readonly: true, value, class: 'secret', onfocus: (e) => e.target.select() });
    return h('div', { class: 'callout ok' }, h('p', {}, h('b', {}, label)), input, extra || null);
  }
  const fmtDate = (s) => (s ? new Date(s).toLocaleString() : '—');
  const money = (c) => 'US$' + (c / 100).toFixed(0) + '/month';

  async function route() {
    const id = decodeURIComponent(location.hash.slice(1));
    try {
      if (id) await renderWorkspace(id); else await renderHome();
    } catch (e) {
      app.replaceChildren(h('div', { class: 'callout bad' }, e.message));
    }
  }

  async function renderHome() {
    const me = await api('GET', '/me');
    flashEl = h('div');
    app.replaceChildren(
      h('h1', {}, 'Your workspaces'),
      h('p', { class: 'muted' }, 'Signed in as ', me.account.name || me.account.email, ' (', me.account.provider, ').'),
      flashEl,
      table(['Workspace', 'Your role', 'Plan', 'Seats'], me.workspaces.map((w) => [
        h('a', { href: '#' + w.id }, w.name), w.role,
        w.plan.state + (w.plan.state === 'trial' ? ' until ' + new Date(w.plan.trial_ends_at).toLocaleDateString() : ''),
        w.plan.seats_used + ' of ' + w.plan.seat_limit,
      ])),
      h('h2', {}, 'New workspace'),
      h('p', { class: 'muted' }, 'The first 30 days are free for up to 10 members. After that it costs US$5 a month per 10 members.'),
      formOf([field('name', 'Name')], 'Create', (v) => run(async () => {
        const w = await api('POST', '/workspaces', { name: v.name });
        location.hash = w.id;
      }, 'Workspace created.')),
    );
  }

  async function renderWorkspace(id) {
    const base = '/workspaces/' + encodeURIComponent(id);
    const [ws, access, tokens, usage, apps] = await Promise.all([
      api('GET', base), api('GET', base + '/access'), api('GET', base + '/tokens'), api('GET', base + '/usage?days=7'), api('GET', base + '/apps'),
    ]);
    const manager = ws.role === 'owner' || ws.role === 'admin';
    const memberName = Object.fromEntries(ws.members.map((m) => [m.id, m.name || m.email || ('#' + m.id)]));
    const connName = Object.fromEntries(access.connections.map((c) => [c.id, c.name]));
    const gwName = Object.fromEntries(access.gateways.map((g) => [g.id, g.name]));
    const groupName = Object.fromEntries(access.groups.map((g) => [g.id, g.name]));
    const me = ws.members.find((m) => m.role === ws.role && memberName[m.id]) || {};
    flashEl = h('div');
    const p = ws.plan;
    const sections = [
      h('p', {}, h('a', { href: '#' }, '← All workspaces')),
      h('h1', {}, ws.name),
      h('p', { class: 'muted' }, 'Your role: ', ws.role, ' · Plan: ', p.state,
        p.state === 'trial' ? ' (free until ' + new Date(p.trial_ends_at).toLocaleDateString() + ')' : '',
        ' · Seats: ', p.seats_used, ' of ', p.seat_limit, ' · After the trial: ', money(p.monthly_price_cents)),
      flashEl,
    ];

    // Members and invitations.
    sections.push(h('h2', {}, 'Members'),
      table(['Name', 'Email', 'Role'], ws.members.map((m) => [m.name, m.email || '—', m.role])));
    if (manager) {
      const out = h('div');
      sections.push(formOf([field('role', 'Invite as', select('role', [['member', 'member'], ['admin', 'admin'], ['auditor', 'auditor']]))],
        'Create invite link', async (v) => {
          try {
            const inv = await api('POST', base + '/invites', { role: v.role });
            out.replaceChildren(secret('Invite link (shown once, valid 7 days):', inv.url));
          } catch (e) { flash(e.message, true); }
        }), out);
    }

    // Connections.
    sections.push(h('h2', {}, 'Connections'),
      h('p', { class: 'muted' }, 'Remote MCP servers. Their credentials are sealed at once and never shown again.'),
      table(['Name', 'Endpoint', 'Scope', 'Status', 'Owner', 'Credential'], access.connections.map((c) => [
        c.name, c.endpoint_url, c.scope, c.status, memberName[c.owner_id] || '#' + c.owner_id,
        formOf([select('kind', [['bearer', 'Bearer token'], ['header', 'Custom header'], ['none', 'No credential']]),
          h('input', { name: 'header_name', placeholder: 'Header (custom only)' }),
          h('input', { name: 'value', type: 'password', placeholder: 'Secret', autocomplete: 'off' })],
        'Save', (v) => run(() => api('PUT', base + '/connections/' + c.id + '/credential',
          { kind: v.kind, header_name: v.header_name, value: v.kind === 'none' ? '' : v.value }), 'Credential saved.')),
      ])));
    if (ws.role !== 'auditor') {
      sections.push(formOf([field('name', 'Name'), field('endpoint_url', 'HTTPS endpoint'),
        field('scope', 'Scope', select('scope', manager ? [['workspace', 'workspace'], ['personal', 'personal']] : [['personal', 'personal']]))],
      'Add connection', (v) => run(() => api('POST', base + '/connections', v), 'Connection added.')));
    }

    // Gateways and tokens.
    const tokenOut = h('div');
    sections.push(h('h2', {}, 'Gateways'),
      h('p', { class: 'muted' }, 'A gateway is one MCP URL for a set of connections. Adding a connection gives nobody access: grants do.'),
      h('p', { class: 'muted' }, 'claude.ai and Claude Desktop: add a custom connector with the MCP URL, then click Allow when asked. Claude Code, Cursor and others: create a token below.'),
      table(['Name', 'Kind', 'Tools', 'MCP URL', 'Connections', ''], access.gateways.map((g) => [
        g.name, g.kind,
        h('span', {}, g.tool_mode === 'discovery' ? 'search + call' : 'all listed', (manager || g.kind === 'personal') ? h('button', {
          class: 'link', title: 'Discovery mode lists only search_tools and call_tool, so models load fewer tool schemas.',
          onclick: () => run(() => api('PATCH', base + '/gateways/' + g.id, { tool_mode: g.tool_mode === 'discovery' ? 'direct' : 'discovery' }), 'Tool mode changed.'),
        }, g.tool_mode === 'discovery' ? 'list all' : 'use search') : null),
        location.origin + '/mcp/' + g.public_id,
        h('span', {}, g.connections.map((cid) => h('span', { class: 'chip' }, connName[cid] || '#' + cid,
          (manager || g.kind === 'personal') ? h('button', { class: 'link', title: 'Remove', onclick: () => run(() =>
            api('DELETE', base + '/gateways/' + g.id + '/connections/' + cid), 'Removed.') }, '×') : null)),
        (manager || g.kind === 'personal') ? formOf([select('connection', access.connections.map((c) => [c.id, c.name]), 'Add connection…')],
          'Add', (v) => v.connection && run(() => api('PUT', base + '/gateways/' + g.id + '/connections/' + v.connection), 'Connection added.')) : null),
        formOf([h('input', { name: 'name', placeholder: 'Token name, e.g. claude-code' })], 'Create token', async (v) => {
          try {
            const t = await api('POST', base + '/gateways/' + g.id + '/tokens', { name: v.name || 'client' });
            tokenOut.replaceChildren(secret('Gateway token (shown once):', t.token,
              h('p', { class: 'muted small' }, 'Claude Code: claude mcp add --transport http mcpkg ', t.url,
                ' --header "Authorization: Bearer ', t.token, '"')));
          } catch (e) { flash(e.message, true); }
        }),
      ])), tokenOut);
    if (ws.role !== 'auditor') {
      sections.push(formOf([field('name', 'Name'),
        field('kind', 'Kind', select('kind', manager ? [['shared', 'shared'], ['personal', 'personal']] : [['personal', 'personal']]))],
      'Create gateway', (v) => run(() => api('POST', base + '/gateways', v), 'Gateway created.')));
    }

    // Groups and grants: shown to everyone but plain members, even before the
    // first rule exists (the API sends grants: [] then, and null to members).
    if (Array.isArray(access.grants)) {
      sections.push(h('h2', {}, 'Groups'),
        table(['Group', 'Members', ''], access.groups.map((g) => [g.name,
          g.members.map((pid) => memberName[pid] || '#' + pid).join(', ') || '—',
          manager ? formOf([select('principal', ws.members.map((m) => [m.id, m.name]), 'Add member…')], 'Add',
            (v) => v.principal && run(() => api('PUT', base + '/groups/' + g.id + '/members/' + v.principal), 'Member added.')) : null])));
      if (manager) {
        sections.push(formOf([field('name', 'New group')], 'Create group', (v) => run(() => api('POST', base + '/groups', v), 'Group created.')));
      }
      sections.push(h('h2', {}, 'Access rules'),
        h('p', { class: 'muted' }, 'A call through a shared gateway needs two allow rules: gateway access (Gateway set, Connection empty) and connection use (Connection set; Gateway and Tool only narrow it). A connection’s owner needs only gateway access. A deny always wins.'),
        table(['Effect', 'Type', 'Who', 'Gateway', 'Connection', 'Tool', 'Approval', ''], access.grants.map((g) => [
          g.effect, g.connection_id ? 'connection use' : 'gateway access',
          g.principal_id ? memberName[g.principal_id] : 'group ' + groupName[g.group_id],
          g.gateway_id ? gwName[g.gateway_id] + (g.connection_id ? ' only' : '') : 'any', g.connection_id ? connName[g.connection_id] : '—', g.tool || (g.connection_id ? 'all tools' : '—'),
          g.require_approval ? 'yes' : 'no',
          manager ? h('button', { class: 'link', onclick: () => run(() => api('DELETE', base + '/grants/' + g.id), 'Rule removed.') }, 'Remove') : null,
        ])));
      if (manager) {
        const subjects = ws.members.map((m) => ['p' + m.id, m.name]).concat(access.groups.map((g) => ['g' + g.id, 'group: ' + g.name]));
        const ruleForm = formOf([
          select('effect', [['allow', 'allow'], ['deny', 'deny']]),
          select('who', subjects, 'Who…'),
          select('gateway', access.gateways.map((g) => [g.id, g.name]), 'Gateway (optional)'),
          select('connection', access.connections.map((c) => [c.id, c.name]), 'Connection (optional)'),
          h('input', { name: 'tool', placeholder: 'Tool (optional)' }),
        ], 'Add rule', (v) => {
          const body = { effect: v.effect, tool: v.tool };
          if (v.who.startsWith('p')) body.principal_id = +v.who.slice(1); else if (v.who) body.group_id = +v.who.slice(1);
          if (v.gateway) body.gateway_id = +v.gateway;
          if (v.connection) body.connection_id = +v.connection;
          run(() => api('POST', base + '/grants', body), 'Rule added.');
        });
        // Say what the rule will do while it is filled in.
        const ruleNote = h('p', { class: 'muted' });
        const describeRule = () => {
          const v = Object.fromEntries(new FormData(ruleForm).entries());
          const deny = v.effect === 'deny', what = (v.tool || 'every tool') + ' on ' + connName[v.connection];
          ruleNote.textContent = v.connection
            ? 'Connection use: ' + (deny ? 'blocks ' + what + (v.gateway ? ' through ' + gwName[v.gateway] : ' everywhere') + '.'
              : 'lets them call ' + what + (v.gateway ? ', only through ' + gwName[v.gateway] : ', through any gateway they can enter') +
                '. They also need gateway access: a separate rule with Connection empty.')
            : v.gateway ? 'Gateway access: ' + (deny ? 'blocks ' + gwName[v.gateway] + ' entirely.'
              : 'lets them into ' + gwName[v.gateway] + '. Connections they don’t own also need a connection use rule.')
              : 'Pick a Gateway for gateway access, or a Connection for connection use.';
        };
        ruleForm.addEventListener('input', describeRule);
        describeRule();
        sections.push(ruleForm, ruleNote);
      }
    }

    // Access preview. explain says why a check failed and which rule would fix
    // it; a Go test checks that every denial reason the policy returns is here.
    const previewOut = h('div');
    const explain = (reason, n) => {
      const add = (rule) => (manager ? ' Add ' : ' An owner or admin can add ') + rule + '.';
      return ({
        no_gateway_access: 'No rule gives ' + n.who + ' access to ' + n.gw + '.' + add('an allow rule with Who and Gateway set, and Connection empty'),
        no_connection_grant: 'No rule lets ' + n.who + ' call ' + n.tool + ' on ' + n.conn + ' through ' + n.gw + '.' + add('an allow rule with Who and Connection set (Tool optional)'),
        explicit_deny: 'A deny rule matches this call, and a deny always wins.' + (manager ? ' Remove it under Access rules to allow the call.' : ''),
        connection_not_in_gateway: n.conn + ' is not in ' + n.gw + '.' + (manager ? ' Add it in the gateway’s row under Gateways.' : ''),
        personal_connection: n.conn + ' is personal: only its owner can use it, through their own personal gateway.',
        auditor_cannot_invoke: 'Auditors can see the workspace but cannot call tools.',
        inactive_principal: 'This member was removed from the workspace.',
        plan_required: 'This workspace’s plan does not cover gateway calls right now.',
      })[reason] || '';
    };
    sections.push(h('h2', {}, 'Check access'),
      formOf([
        ws.role === 'member' ? null : select('principal', ws.members.map((m) => [m.id, m.name]), 'Me'),
        select('gateway', access.gateways.map((g) => [g.id, g.name]), 'Gateway…'),
        select('connection', access.connections.map((c) => [c.id, c.name]), 'Connection…'),
        h('input', { name: 'tool', placeholder: 'Tool name' }),
      ], 'Check', async (v) => {
        if (!v.gateway || !v.connection) { flash('Pick a gateway and a connection.', true); return; }
        try {
          const r = await api('POST', base + '/access-preview', { principal_id: +v.principal || 0, gateway_id: +v.gateway, connection_id: +v.connection, tool: v.tool });
          const why = r.allowed ? '' : explain(r.reason, { who: v.principal ? memberName[v.principal] : 'you', gw: gwName[v.gateway], conn: connName[v.connection], tool: v.tool.trim() });
          previewOut.replaceChildren(h('div', { class: 'callout ' + (r.allowed ? 'ok' : 'bad') },
            h('p', {}, r.allowed ? 'Allowed' + (r.require_approval ? ', with approval' : '') : 'Not allowed', ' (', r.reason, '). Nothing was called.'),
            why ? h('p', {}, why) : null));
        } catch (e) { flash(e.message, true); }
      }), previewOut);

    // Tokens and usage.
    sections.push(h('h2', {}, 'Gateway tokens'),
      table(['Name', 'Gateway', 'Member', 'Expires', 'Last used', ''], tokens.tokens.map((t) => [
        t.name, gwName[t.gateway_id] || '#' + t.gateway_id, memberName[t.principal_id] || '#' + t.principal_id, fmtDate(t.expires_at), fmtDate(t.last_used_at),
        t.revoked ? 'revoked' : h('button', { class: 'link', onclick: () => run(() => api('DELETE', base + '/tokens/' + t.id), 'Token revoked.') }, 'Revoke'),
      ])),
      h('h2', {}, 'Connected apps'),
      h('p', { class: 'muted' }, 'Apps such as claude.ai that you allowed with OAuth. Revoking one ends its access at once.'),
      table(['App', 'Gateway', 'Member', 'Connected', 'Last refresh', ''], apps.apps.map((a) => [
        a.client_name, gwName[a.gateway_id] || '#' + a.gateway_id, memberName[a.principal_id] || '#' + a.principal_id, fmtDate(a.connected_at), fmtDate(a.last_refresh),
        h('button', { class: 'link', onclick: () => run(() => api('DELETE', base + '/apps/' + a.id), 'App access revoked.') }, 'Revoke'),
      ])),
      h('h2', {}, 'Usage, last 7 days'),
      h('p', { class: 'muted' }, 'Calls through the gateway. Estimated tokens measure MCP payload size, not a model bill.'),
      table(['Day', 'Member', 'Connection', 'Tool', 'Outcome', 'Calls', 'Est. tokens'], usage.rows.map((u) => [
        u.day, memberName[u.principal_id] || '#' + u.principal_id, connName[u.connection_id] || '#' + u.connection_id, u.tool, u.state, u.calls, u.est_tokens,
      ])));
    void me;
    app.replaceChildren(...sections);
  }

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
    if (!token) { app.replaceChildren(h('div', { class: 'callout bad' }, 'This invite link is incomplete.')); return; }
    const me = await fetch('/api/v1/me', { credentials: 'same-origin' });
    if (me.status === 401) {
      app.replaceChildren(h('h1', {}, 'You are invited'), h('p', {}, 'Sign in to join the workspace.'),
        h('a', { class: 'btn', href: '/signin?next=/invite' }, 'Sign in'));
      return;
    }
    try {
      const r = await api('POST', '/invites/accept', { token });
      try { sessionStorage.removeItem('mcpkg-invite'); } catch (e) { /* ignore */ }
      location.href = '/console#' + r.workspace;
    } catch (e) {
      app.replaceChildren(h('div', { class: 'callout bad' }, e.message));
    }
  }

  if (app.dataset.page === 'invite') acceptInvite();
  else { window.addEventListener('hashchange', route); route(); }
})();
