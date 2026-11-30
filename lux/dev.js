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
      border-radius: 8px; background: #1c1c1e; color: #eee;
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
    .users { max-height: 216px; overflow: auto; }
    .current { display: flex; gap: 8px; min-width: 0; text-transform: none; letter-spacing: 0; font-size: 11px; font-weight: 400; }
    input {
      box-sizing: border-box; width: calc(100% - 24px); margin: 2px 12px 4px; padding: 5px 8px;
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
      <div class="title"><span>templates in use</span></div>
      <div class="templates"></div>
      <hr>
      <div class="title"><span>login as</span><span class="current"></span></div>
      <input type="search" placeholder="search users by email or name" autocomplete="off">
      <div class="users"></div>
    </div>`
  document.documentElement.appendChild(host)

  const menu = root.querySelector('.menu')
  const $ = (sel) => root.querySelector(sel)
  const input = $('input')
  let state = { x: 0, y: 0, debug: null, user: '', users: [], files: {}, texts: {} }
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

  // the shell line that profiles a request again: bin/app profile [METHOD] 'PATH' --as EMAIL
  const profileCommand = (r) => {
    const quote = (s) => `'${s.replace(/'/g, `'\\''`)}'`
    return ['bin/app profile', r.method == 'GET' ? '' : r.method, quote(r.path), r.user ? `--as ${r.user}` : '']
      .filter(Boolean).join(' ')
  }

  const renderTemplates = (groups) => {
    $('.templates').innerHTML = groups.length ? groups.map((g) => {
      if (g.error) return `<div class="req">${esc(g.url.pathname)}: ${esc(g.error)}</div>`
      const r = g.request
      state.texts[`cmd:${r.id}`] = profileCommand(r)
      const head = `
        <div class="head mono">
          <span class="grow" title="${esc(r.path)}">${esc(r.method)} ${esc(r.path)} &middot; ${r.status} &middot; ${ms(r.ms)} &middot; ${r.sql} sql ${ms(r.sql_ms)}</span>
          <span class="btn" data-act="copy-text" data-key="report:${esc(r.id)}" title="copy the profile report (Markdown)">report</span>
          <span class="btn" data-act="copy-text" data-key="cmd:${esc(r.id)}" title="copy ${esc(state.texts[`cmd:${r.id}`])}">cmd</span>
        </div>`
      const rows = (r.views || []).map((v) => {
        const at = v.file.lastIndexOf('/') + 1
        const abs = v.file.startsWith('/') ? v.file : `${g.root}/${v.file}`
        const rel = v.file.startsWith('/') ? v.file : `./${v.file}`
        state.files[abs] = rel
        return `
          <div class="row mono" data-act="open" data-path="${esc(abs)}" title="open ${esc(rel)}">
            <span class="grow"><span class="dim">${esc(v.file.slice(0, at))}</span>${esc(v.file.slice(at))}${v.count > 1 ? ` <span class="dim">x${v.count}</span>` : ''}</span>
            <span class="dim">${ms(v.ms)}</span>
            <span class="btn" data-act="copy" data-path="${esc(abs)}" title="copy ${esc(rel)}">copy</span>
          </div>`
      }).join('')
      const cache = (r.cache || []).map((c) => `${esc(c.kind)} ${c.hits} hit ${c.misses} miss`).join(' &middot; ')
      const sql = (r.groups || []).slice(0, 5).map((q) => {
        const at = (q.callers[0] || {}).at || ''
        const labels = q.labels.map((l) => `<span class="label ${labelClass[l] || ''}">${esc(l)}</span>`).join(' ')
        return `
          <div class="row mono" data-act="open" data-path="${esc(at.startsWith('/') ? at : `${g.root}/${at}`)}" title="${esc(q.shape)}&#10;${esc(at)}">
            ${labels}<span class="dim">${q.count}x</span>
            <span class="grow">${esc(q.shape)}</span>
            <span class="dim">${ms(q.ms)}</span>
          </div>`
      }).join('')
      return head + (rows || `<div class="empty">no templates</div>`) +
        (cache ? `<div class="req mono">cache ${cache}</div>` : '') +
        (sql ? `<div class="req">sql by total time</div>${sql}` : '')
    }).join('<hr>') : `<div class="empty">no request id on this page</div>`
  }

  const loadUsers = async () => {
    try {
      state.users = await api(`/lux/dev/users?q=${encodeURIComponent(input.value.trim())}`)
    } catch (e) {
      state.users = []
    }
    renderUsers()
    place()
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
    renderUsers()
    place()
  }

  const open = (x, y) => {
    state.x = x
    state.y = y
    menu.hidden = false
    renderDebug()
    renderUsers()
    place()
    api('/lux/dev/debug').then((d) => { state.debug = d.on; renderDebug() }).catch(() => {})
    loadTemplates()
    loadUsers()
  }

  const close = () => { menu.hidden = true }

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

  root.addEventListener('click', async (e) => {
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
