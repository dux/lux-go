// lux dev menu: cmd/ctrl + right click anywhere on a development page (a plain right click keeps
// the browser menu; on macOS ctrl + click opens it too). lux serves this file at /lux/dev.js and
// adds it to every page it renders in development; a static page can load it with a script tag.
//
// Every development response carries its request id in X-Lux-Dev. The page's id comes from this
// script tag, later ones from the fetch and XHR responses watched below (fez pjax navigations,
// dialogs, API calls); /lux/dev/requests/<id> answers what each rendered.
(() => {
  if (window.LuxDevMenu) return

  const nativeFetch = window.fetch.bind(window)
  const script = document.currentScript
  const pageLoad = script && script.dataset.request ? { id: script.dataset.request, url: new URL(location.href), html: true } : null
  const seen = [] // responses with a request id, newest first

  const track = (id, url, type) => {
    if (!id) return
    seen.unshift({ id, url: new URL(url || location.href, location.href), html: /text\/html/.test(type || '') })
    seen.length = Math.min(seen.length, 50)
  }

  window.fetch = async function (...args) {
    const res = await nativeFetch(...args)
    track(res.headers.get('x-lux-dev'), res.url, res.headers.get('content-type'))
    return res
  }

  const send = XMLHttpRequest.prototype.send
  XMLHttpRequest.prototype.send = function (...args) {
    this.addEventListener('loadend', () => {
      track(this.getResponseHeader('x-lux-dev'), this.responseURL, this.getResponseHeader('content-type'))
    })
    return send.apply(this, args)
  }

  const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`)
  const ms = (n) => `${Number(n).toFixed(1)}ms`
  const count = (n, one, many = `${one}s`) => `${n} ${n == 1 ? one : many}`

  // SQL for reading: clause keywords start a line, AND/OR one step in, a subquery one level
  // deeper; strings, numbers and keywords highlighted. Returns HTML.
  const sqlWords = new Set(('SELECT FROM WHERE AND OR NOT NULL IS IN AS ON JOIN LEFT RIGHT INNER OUTER FULL CROSS ' +
    'ORDER GROUP BY HAVING LIMIT OFFSET INSERT INTO VALUES UPDATE SET DELETE RETURNING CONFLICT DO NOTHING ' +
    'ASC DESC NULLS FIRST LAST DISTINCT CASE WHEN THEN ELSE END LIKE ILIKE BETWEEN EXISTS UNION ALL WITH ' +
    'DEFAULT TRUE FALSE ANY FOR').split(' '))
  const formatSQL = (q) => {
    const token = /'(?:[^']|'')*'?|"[^"]*"?|\d+(?:\.\d+)?|[A-Za-z_]\w*|\s+|[^]/y
    const clause = /(?:SELECT|FROM|WHERE|AND|OR|ORDER BY|GROUP BY|HAVING|LIMIT|OFFSET|(?:(?:LEFT|RIGHT|FULL|INNER|CROSS) )?(?:OUTER )?JOIN|ON CONFLICT|SET|VALUES|RETURNING|UNION(?: ALL)?)\b/iy
    const subquery = /\s*(?:SELECT|WITH)\b/iy
    const parens = [] // per open paren: whether it holds a subquery
    let out = ''
    let space = false
    const put = (html) => {
      if (space && out) out += ' '
      space = false
      out += html
    }
    for (let i = 0; i < q.length; i = token.lastIndex) {
      token.lastIndex = i
      const t = token.exec(q)[0]
      clause.lastIndex = i
      const c = /^[A-Za-z]/.test(t) && (!parens.length || parens.at(-1)) && clause.exec(q)
      if (c) {
        if (out) out += `\n${'  '.repeat(parens.length + (/^(AND|OR)$/i.test(c[0]) ? 1 : 0))}`
        space = false
        put(`<span class="kw">${esc(c[0])}</span>`)
        token.lastIndex = clause.lastIndex
      } else if (/^\s/.test(t)) {
        space = true
      } else if (t == '(') {
        subquery.lastIndex = i + 1
        parens.push(subquery.test(q))
        put(t)
      } else if (t == ')') {
        parens.pop()
        out += t
        space = false
      } else if (t[0] == "'") {
        put(`<span class="str">${esc(t)}</span>`)
      } else if (/^\d/.test(t)) {
        put(`<span class="num">${t}</span>`)
      } else {
        put(sqlWords.has(t.toUpperCase()) ? `<span class="kw">${esc(t)}</span>` : esc(t))
      }
    }
    return out
  }

  const api = async (path, opts) => {
    const res = await nativeFetch(path, opts)
    if (!res.ok) throw new Error(`${res.status} ${(await res.text()).trim()}`)
    return (await res.json()).data
  }

  // the page's own request (the latest HTML response for the address bar's URL, else the first
  // load), then up to 3 later HTML responses for other URLs: dialogs and fragments
  const pageRequests = () => {
    const here = location.pathname + location.search
    const page = seen.find((r) => r.html && r.url.pathname + r.url.search == here) || pageLoad
    const later = []
    for (const r of seen) {
      if (r == page) break
      if (r.html && later.length < 3) later.push(r)
    }
    return page ? [page, ...later] : later
  }

  const css = `
    :host { all: initial; }
    .menu {
      position: fixed; z-index: 2147483647; box-sizing: border-box;
      width: 460px; max-width: calc(100vw - 10px); max-height: 80vh; overflow: auto; padding: 6px 0;
      border-radius: 8px; background: #1c1c1e; color: #eee; color-scheme: dark;
      box-shadow: 0 10px 34px rgba(0, 0, 0, 0.45);
      font: 400 13px/1.4 -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
    }
    .menu[hidden] { display: none; }
    .title {
      display: flex; justify-content: space-between; align-items: center;
      padding: 4px 12px; color: #7d7d84; font-size: 10px; font-weight: 600;
      letter-spacing: 0.08em; text-transform: uppercase;
    }
    hr { margin: 6px 0; border: 0; border-top: 1px solid #33333a; }
    .row {
      display: flex; align-items: center; gap: 8px; padding: 4px 12px;
      color: #eee; cursor: pointer; white-space: nowrap;
    }
    .row:hover { background: #b91c1c; }
    .row.static { cursor: default; }
    .row.static:hover { background: none; }
    .row.active { color: #fbbf24; }
    .grow { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; }
    .dim { color: #8a8a92; }
    .mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12px; }
    .pill { padding: 0 7px; border-radius: 9px; font-size: 11px; font-weight: 600; }
    .pill.on { background: #15803d; color: #fff; }
    .pill.off { background: #3a3a40; color: #aaa; }
    .link { color: #8a8a92; cursor: pointer; text-transform: none; letter-spacing: 0; font-size: 11px; }
    .link:hover { color: #fff; }
    .btn { padding: 0 5px; border-radius: 3px; color: #8a8a92; }
    .btn:hover { background: #000; color: #fff; }
    .req { padding: 2px 12px 3px; color: #8a8a92; font-size: 11px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
    .head { display: flex; align-items: center; gap: 4px; padding: 2px 12px 3px; color: #8a8a92; font-size: 11px; white-space: nowrap; }
    .head .grow { overflow: hidden; text-overflow: ellipsis; }
    .label { padding: 0 5px; border-radius: 3px; font-size: 10px; font-weight: 600; background: #3a3a40; color: #fff; }
    .label.n1 { background: #b91c1c; }
    .label.dup { background: #b45309; }
    .label.miss { background: #a16207; }
    .label.byref { background: #1d4ed8; }
    .empty { padding: 4px 12px; color: #8a8a92; }
    .viewer {
      position: fixed; inset: 0; z-index: 2147483647; display: flex; align-items: center; justify-content: center;
      background: rgba(0, 0, 0, 0.45);
      font: 400 13px/1.4 -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
    }
    .viewer[hidden] { display: none; }
    .panel {
      display: flex; flex-direction: column; box-sizing: border-box;
      width: min(1100px, calc(100vw - 40px)); height: calc(100vh - 80px);
      border-radius: 8px; background: #1c1c1e; color: #eee; color-scheme: dark;
      box-shadow: 0 10px 34px rgba(0, 0, 0, 0.45);
    }
    .panel .head { padding: 10px 14px 4px; font-size: 12px; color: #eee; }
    .stats { padding: 0 14px 10px; color: #8a8a92; font-size: 11px; border-bottom: 1px solid #33333a; }
    .tab { padding: 1px 7px; border-radius: 4px; color: #8a8a92; cursor: pointer; }
    .tab:hover { color: #fff; }
    .tab.on { background: #3a3a40; color: #fff; }
    .queries { flex: 1; overflow: auto; padding: 4px 0; }
    .query { padding: 8px 14px; border-bottom: 1px solid #2a2a2f; }
    .qhead { display: flex; align-items: center; gap: 8px; color: #8a8a92; white-space: nowrap; }
    .qhead .ms { color: #eee; }
    .at { color: #8a8a92; cursor: pointer; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
    .at:hover { color: #fff; }
    .callers { display: flex; flex-wrap: wrap; gap: 2px 16px; margin-top: 2px; }
    .err { color: #f87171; }
    pre.sql { margin: 4px 0 0; white-space: pre-wrap; overflow-wrap: anywhere; color: #d4d4d8; user-select: text; }
    .kw { color: #93c5fd; }
    .str { color: #86efac; }
    .num { color: #fdba74; }
    .panel[hidden] { display: none; }
    .panel .row { padding: 5px 14px; }
    .users-panel, .views-panel { height: auto; max-height: calc(100vh - 80px); padding-bottom: 6px; }
    .users-panel { width: min(520px, calc(100vw - 40px)); }
    .views-panel { width: min(760px, calc(100vw - 40px)); }
    .users, .views { flex: 1; overflow: auto; }
    .views { padding-top: 4px; }
    .current { display: flex; gap: 8px; min-width: 0; font-size: 11px; }
    input {
      box-sizing: border-box; width: calc(100% - 28px); margin: 4px 14px 8px; padding: 5px 8px;
      border: 1px solid #3a3a40; border-radius: 5px; outline: none;
      background: #111; color: #eee; font: inherit;
    }
    input:focus { border-color: #6b6b73; }
  `

  const host = document.createElement('lux-dev-menu')
  const root = host.attachShadow({ mode: 'open' })
  root.innerHTML = `
    <style>${css}</style>
    <div class="menu" hidden>
      <div class="debug"></div>
      <hr>
      <div class="title"><span>requests</span></div>
      <div class="templates"></div>
      <hr>
      <div class="login"></div>
    </div>
    <div class="viewer" hidden>
      <div class="panel sql-panel" hidden>
        <div class="head mono"></div>
        <div class="stats mono"></div>
        <div class="queries"></div>
      </div>
      <div class="panel views-panel" hidden>
        <div class="head mono"></div>
        <div class="views"></div>
      </div>
      <div class="panel users-panel" hidden>
        <div class="head"><span class="grow">Login as</span><span class="current"></span><span class="btn" data-act="close-dialog">close</span></div>
        <input type="search" placeholder="search users by email or name" autocomplete="off">
        <div class="users"></div>
      </div>
    </div>`
  document.documentElement.appendChild(host)

  const menu = root.querySelector('.menu')
  const $ = (sel) => root.querySelector(sel)
  const input = $('input')
  let state = { x: 0, y: 0, debug: null, user: '', users: [], files: {}, texts: {}, requests: {}, roots: {} }
  let searchTimer

  const place = () => {
    const box = menu.getBoundingClientRect()
    const { clientWidth, clientHeight } = document.documentElement // without the scrollbars
    menu.style.left = `${Math.max(5, Math.min(state.x, clientWidth - box.width - 5))}px`
    menu.style.top = `${Math.max(5, Math.min(state.y, clientHeight - box.height - 5))}px`
  }

  const renderDebug = () => {
    const on = state.debug
    $('.debug').innerHTML = on == null
      ? `<div class="row static dim">verbose log ...</div>`
      : `<div class="row" data-act="debug"><span class="grow">Verbose log <span class="dim">(views and SQL in the server log)</span></span><span class="pill ${on ? 'on' : 'off'}">${on ? 'on' : 'off'}</span></div>`
  }

  // the menu's login line: the current user, a click opens the user list
  const renderLogin = () => {
    $('.login').innerHTML = `
      <div class="row" data-act="users">
        <span class="dim">Login as</span>
        <span class="grow">${state.user ? esc(state.user) : '<span class="dim">guest</span>'}</span>
        <span class="dim">change</span>
      </div>`
  }

  const renderUsers = () => {
    $('.current').innerHTML = state.user
      ? `<span class="dim">${esc(state.user)}</span><span class="link" data-act="logout">log out</span>`
      : `<span class="dim">guest</span>`
    $('.users').innerHTML = state.users.length
      ? state.users.map((u) => `
          <div class="row${u.email == state.user ? ' active' : ''}" data-act="login" data-email="${esc(u.email)}">
            <span class="grow">${esc(u.email)}</span><span class="dim grow" style="text-align: right">${esc(u.name)}</span>
          </div>`).join('')
      : `<div class="empty">no users</div>`
  }

  const labelClass = { 'n+1': 'n1', dup: 'dup', miss: 'miss', 'by-ref': 'byref' }

  // the shell line that profiles a request again: bin/app lux profile [METHOD] 'PATH' --as EMAIL
  const profileCommand = (r) => {
    const quote = (s) => `'${s.replace(/'/g, `'\\''`)}'`
    return ['bin/app lux profile', r.method == 'GET' ? '' : r.method, quote(r.path), r.user ? `--as ${r.user}` : '']
      .filter(Boolean).join(' ')
  }

  // a request's templates, each file once in first render order with its render count: render
  // times are the verbose log's
  const viewFiles = (r) => {
    const counts = new Map()
    for (const v of r.views || []) counts.set(v.file, (counts.get(v.file) || 0) + v.count)
    return [...counts]
  }

  const renderTemplates = (groups) => {
    $('.templates').innerHTML = groups.length ? groups.map((g) => {
      if (g.error) return `<div class="req">${esc(g.url.pathname)}: ${esc(g.error)}</div>`
      const r = g.request
      state.requests[r.id] = r
      state.roots[r.id] = g.root
      state.texts[`cmd:${r.id}`] = profileCommand(r)
      const head = `
        <div class="head mono">
          <span class="grow" title="${esc(r.path)}">${esc(r.method)} ${esc(r.path)} &middot; ${r.status} &middot; ${ms(r.ms)}</span>
          <span class="btn" data-act="copy-text" data-key="report:${esc(r.id)}" title="copy the profile report (Markdown)">report</span>
          <span class="btn" data-act="copy-text" data-key="cmd:${esc(r.id)}" title="copy ${esc(state.texts[`cmd:${r.id}`])}">cmd</span>
        </div>`
      // one line for the templates: how many, and the first, the page's own; a click opens them
      const files = viewFiles(r)
      const views = files.length ? `
        <div class="row mono" data-act="views" data-id="${esc(r.id)}" title="show the templates">
          <span class="dim">templates</span>
          <span class="grow">${count(files.length, 'file')} &middot; ${esc(files[0][0].slice(files[0][0].lastIndexOf('/') + 1))}</span>
          <span class="dim">show</span>
        </div>` : `<div class="empty">no templates</div>`
      const cache = (r.cache || []).map((c) => `${esc(c.kind)} ${c.hits} hit ${c.misses} miss`).join(' &middot; ')
      // one line for the SQL: the shapes per label, a click opens the SQL dialog
      const flagged = {}
      for (const q of r.groups || []) for (const l of q.labels) flagged[l] = (flagged[l] || 0) + 1
      const sql = r.sql ? `
        <div class="row mono" data-act="sql" data-id="${esc(r.id)}" title="show every query">
          <span class="dim">sql</span>
          <span class="grow">${count(r.sql, 'query', 'queries')} &middot; ${ms(r.sql_ms)} &middot; ${count((r.groups || []).length, 'shape')}</span>
          ${Object.entries(flagged).map(([l, n]) => `<span class="label ${labelClass[l] || ''}">${esc(l)} ${n}</span>`).join(' ')}
          <span class="dim">show</span>
        </div>` : ''
      return head + views + sql + (cache ? `<div class="req mono">cache ${cache}</div>` : '')
    }).join('<hr>') : `<div class="empty">no request id on this page</div>`
  }

  const loadUsers = async () => {
    try {
      state.users = await api(`/lux/dev/users?q=${encodeURIComponent(input.value.trim())}`)
    } catch (e) {
      state.users = []
    }
    renderUsers()
  }

  const loadTemplates = async () => {
    const groups = await Promise.all(pageRequests().map(async (r) => {
      try {
        const data = await api(`/lux/dev/requests/${r.id}`)
        // fetched now: a copy after an await would lose the click that allows it
        const report = await nativeFetch(`/lux/dev/requests/${r.id}?format=md`)
        state.texts[`report:${r.id}`] = await report.text()
        return { url: r.url, ...data }
      } catch (e) {
        return { url: r.url, error: /^404/.test(e.message) ? 'no longer kept, reload the page' : e.message }
      }
    }))
    const page = groups.find((g) => g.request)
    state.user = page ? page.request.user : ''
    state.files = {}
    renderTemplates(groups)
    renderLogin()
    place()
  }

  const open = (x, y) => {
    state.x = x
    state.y = y
    menu.hidden = false
    renderDebug()
    renderLogin()
    place()
    api('/lux/dev/debug').then((d) => { state.debug = d.on; renderDebug() }).catch(() => {})
    loadTemplates()
  }

  // the dialogs (SQL, users) share one backdrop; opening one closes the menu
  const viewer = $('.viewer')
  const showDialog = (panel) => {
    for (const p of root.querySelectorAll('.panel')) p.hidden = p != panel
    menu.hidden = true
    viewer.hidden = false
  }
  const closeDialog = () => { viewer.hidden = true }
  const close = () => { menu.hidden = true; closeDialog() }

  const openViews = (id) => {
    const r = state.requests[id]
    const root = state.roots[id]
    const files = viewFiles(r)
    state.texts[`views:${id}`] = files.map(([file]) => file.startsWith('/') ? file : `./${file}`).join('\n')
    $('.views-panel .head').innerHTML = `
      <span class="grow">${esc(r.method)} ${esc(r.path)} &middot; ${count(files.length, 'template')}</span>
      <span class="btn" data-act="copy-text" data-key="views:${esc(id)}" title="copy every path">copy all</span>
      <span class="btn" data-act="close-dialog">close</span>`
    $('.views').innerHTML = files.map(([file, count]) => {
      const at = file.lastIndexOf('/') + 1
      const abs = file.startsWith('/') ? file : `${root}/${file}`
      const rel = file.startsWith('/') ? file : `./${file}`
      state.files[abs] = rel
      return `
        <div class="row mono" data-act="open" data-path="${esc(abs)}" title="open ${esc(rel)}">
          <span class="grow"><span class="dim">${esc(file.slice(0, at))}</span>${esc(file.slice(at))}${count > 1 ? ` <span class="dim">x${count}</span>` : ''}</span>
          <span class="btn" data-act="copy" data-path="${esc(abs)}" title="copy ${esc(rel)}">copy</span>
        </div>`
    }).join('')
    showDialog($('.views-panel'))
  }

  const openUsers = () => {
    renderUsers()
    showDialog($('.users-panel'))
    input.focus()
    loadUsers()
  }

  const labelsHTML = (labels) => labels.map((l) => `<span class="label ${labelClass[l] || ''}">${esc(l)}</span>`).join(' ')
  const atHTML = (root, at, count) => {
    const abs = at.startsWith('/') ? at : `${root}/${at}`
    return `<span class="at" data-act="open" data-path="${esc(abs)}" title="open ${esc(at)}">${esc(at)}${count > 1 ? ` x${count}` : ''}</span>`
  }

  // the SQL dialog of a request: every query in run order, or the shapes by total time, each
  // formatted, with its stats and the app lines that ran it
  const openSQL = (id) => {
    state.sql = { id, mode: 'queries' }
    renderSQL()
    showDialog($('.sql-panel'))
  }

  const renderSQL = () => {
    const { id, mode } = state.sql
    const r = state.requests[id]
    const root = state.roots[id]
    const { queries, groups } = r
    const total = queries.reduce((n, q) => n + q.ms, 0)
    const share = (n) => `${total ? Math.round(n / total * 100) : 0}%`
    const kinds = {}
    for (const q of queries) {
      const kind = q.sql.split(' ', 1)[0].toLowerCase()
      kinds[kind] = (kinds[kind] || 0) + 1
    }
    const first = new Map() // sql -> the number of its first run
    const repeats = groups.reduce((n, g) => n + g.dups, 0)
    const items = mode == 'queries' ? queries.map((q, i) => {
      const same = first.get(q.sql)
      if (!same) first.set(q.sql, i + 1)
      state.texts[`sql:${i}`] = `${q.sql};`
      return `
        <div class="query">
          <div class="qhead mono">
            <span>#${i + 1}</span>
            <span class="ms">${ms(q.ms)}</span>
            <span>${share(q.ms)}</span>
            <span>${count(q.rows, 'row')}</span>
            ${q.fill ? `<span>fills the ${esc(q.fill)} cache</span>` : ''}
            ${same ? `<span>same as #${same}</span>` : ''}
            ${labelsHTML(q.labels)}
            <span class="grow"></span>
            ${atHTML(root, q.at)}
            <span class="btn" data-act="copy-text" data-key="sql:${i}" title="copy the query">copy</span>
          </div>
          <pre class="sql mono">${formatSQL(q.sql)}</pre>
          ${q.error ? `<div class="err mono">${esc(q.error)}</div>` : ''}
        </div>`
    }) : groups.map((g, i) => {
      state.texts[`shape:${i}`] = `${g.example};`
      return `
        <div class="query">
          <div class="qhead mono">
            <span class="ms">${g.count}x</span>
            <span class="ms">${ms(g.ms)}</span>
            <span>${share(g.ms)}</span>
            <span>max ${ms(g.max_ms)}</span>
            <span>${count(g.rows, 'row')}</span>
            ${g.dups ? `<span>${g.dups} repeated</span>` : ''}
            ${g.fill ? `<span>fills the ${esc(g.fill)} cache</span>` : ''}
            ${labelsHTML(g.labels)}
            <span class="grow"></span>
            <span class="btn" data-act="copy-text" data-key="shape:${i}" title="copy the first query of the shape">copy</span>
          </div>
          <div class="callers mono">${g.callers.map((c) => atHTML(root, c.at, c.count)).join('')}</div>
          <pre class="sql mono">${formatSQL(g.example)}</pre>
          ${g.error ? `<div class="err mono">${esc(g.error)}</div>` : ''}
        </div>`
    })
    state.texts['sql:all'] = queries.map((q, i) => `-- #${i + 1} ${ms(q.ms)} ${q.rows} rows ${q.at}\n${q.sql};\n`).join('\n')
    const tab = (m, label) => `<span class="tab${mode == m ? ' on' : ''}" data-act="sql-mode" data-mode="${m}">${label}</span>`
    $('.sql-panel .head').innerHTML = `
      <span class="grow">${r ? `${esc(r.method)} ${esc(r.path)}` : esc(id)}</span>
      ${tab('queries', 'run order')}${tab('shapes', 'by shape')}
      <span class="btn" data-act="copy-text" data-key="sql:all" title="copy every query with its stats">copy all</span>
      <span class="btn" data-act="close-dialog">close</span>`
    $('.stats').innerHTML = [
      count(queries.length, 'query', 'queries'), ms(total), count(queries.reduce((n, q) => n + q.rows, 0), 'row'),
      count(groups.length, 'shape'), `${repeats} repeated`, `slowest ${ms(Math.max(0, ...queries.map((q) => q.ms)))}`,
      ...Object.entries(kinds).map(([k, n]) => `${n} ${esc(k)}`),
    ].join(' &middot; ')
    $('.queries').innerHTML = items.join('') || `<div class="empty">no queries</div>`
    $('.queries').scrollTop = 0
  }

  // navigator.clipboard needs a secure context, which http://*.lvh.me is not: fall back to a
  // selected textarea and execCommand there
  const writeClipboard = async (text) => {
    if (window.isSecureContext && navigator.clipboard) return navigator.clipboard.writeText(text)
    const area = document.createElement('textarea')
    area.value = text
    area.style.cssText = 'position: fixed; top: 0; left: 0; opacity: 0;'
    document.body.appendChild(area)
    area.select()
    const ok = document.execCommand('copy')
    area.remove()
    if (!ok) throw new Error('copy refused')
  }

  const copy = async (text, node) => {
    const label = node.textContent
    try {
      await writeClipboard(text)
      node.textContent = 'copied'
    } catch (e) {
      node.textContent = 'failed'
    }
    setTimeout(() => { node.textContent = label }, 900)
  }

  const go = (url) => { location.href = url }

  // the backdrop closes the dialog only for a click that began on it, not a text selection
  // dragged out of a query
  viewer.addEventListener('mousedown', (e) => { state.backdrop = e.target == viewer })

  root.addEventListener('click', async (e) => {
    if (e.target == viewer) return state.backdrop && closeDialog()
    const el = e.target.closest('[data-act]')
    if (!el) return
    const act = el.dataset.act
    if (act == 'debug') {
      const d = await api(`/lux/dev/debug?on=${state.debug ? 0 : 1}`, { method: 'POST' })
      state.debug = d.on
      renderDebug()
    } else if (act == 'login') {
      const url = new URL(location.href)
      url.searchParams.set('uref', el.dataset.email)
      go(url)
    } else if (act == 'logout') {
      go(`/lux/dev/logout?to=${encodeURIComponent(location.pathname + location.search)}`)
    } else if (act == 'copy') {
      e.stopPropagation()
      copy(state.files[el.dataset.path], el)
    } else if (act == 'copy-text') {
      copy(state.texts[el.dataset.key] || '', el)
    } else if (act == 'open') {
      go(`vscode://file${el.dataset.path}`)
      close()
    } else if (act == 'sql') {
      openSQL(el.dataset.id)
    } else if (act == 'sql-mode') {
      state.sql.mode = el.dataset.mode
      renderSQL()
    } else if (act == 'views') {
      openViews(el.dataset.id)
    } else if (act == 'users') {
      openUsers()
    } else if (act == 'close-dialog') {
      closeDialog()
    }
  })

  input.addEventListener('input', () => {
    clearTimeout(searchTimer)
    searchTimer = setTimeout(loadUsers, 150)
  })

  input.addEventListener('keydown', (e) => {
    if (e.key == 'Enter' && state.users[0]) root.querySelector('[data-act="login"]').click()
  })

  // capture: the app's own handlers cannot swallow the event first
  document.addEventListener('contextmenu', (e) => {
    if (!(e.metaKey || e.ctrlKey)) return
    e.preventDefault()
    open(e.clientX, e.clientY)
  }, true)

  document.addEventListener('keydown', (e) => { if (e.key == 'Escape') close() }, true)
  document.addEventListener('click', (e) => { if (!e.composedPath().includes(host)) close() }, true)
  window.addEventListener('popstate', close)

  window.LuxDevMenu = { open, close }
})()
