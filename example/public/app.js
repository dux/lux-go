// Helpers shared by the fez components in /fez.

// csrfToken goes with every API call and the logout form; the layouts carry it in <meta name="csrf-token">.
window.csrfToken = document.querySelector('meta[name="csrf-token"]').content

// api calls POST /api/<name>; it resolves with data or rejects with the error object
// ({code, message, fields}).
window.api = async (name, params) => {
  const opts = { method: 'POST', credentials: 'same-origin', headers: { 'X-CSRF-Token': csrfToken } }
  if (params) {
    opts.headers['Content-Type'] = 'application/json'
    opts.body = JSON.stringify(params)
  }
  const res = await fetch('/api/' + name, opts)
  const body = await res.json()
  if (!body.ok) throw body.error
  return body.data
}

// act runs a UI action: a failure is shown as a toast and returned, success returns null.
window.act = async (fn) => {
  try {
    await fn()
    return null
  } catch (err) {
    const error = err && err.code ? err : { code: 'client', message: String((err && err.message) || err) }
    Toast.show(error.message)
    if (error.code === 'unauthorized' || error.code === 'csrf') location.reload()
    return error
  }
}

// Translations in the page language, <html lang>. t('topic.key', { name }) fills %{name} as the
// server's c.T does and shows a key the topic lacks as [topic.key]. A topic is fetched on first
// use from GET /_lux_/locale/<topic>/<lang>.json (a layout that knows it needs one preloads it):
// until it arrives t() is '', then every Fez component re-renders. t.raw() is t() for {@html}:
// the translation's markup stays, the args are escaped. await loadLocale(...topics) is for code
// that needs the text outside a render.
{
  const locales = {} // "<topic>/<lang>" -> keys; {} once its fetch failed
  const loading = {} // "<topic>/<lang>" -> its fetch
  const localeId = (topic) => topic + '/' + document.documentElement.lang

  const load = (id) => loading[id] ||= fetch('/_lux_/locale/' + id + '.json')
    .then((res) => {
      if (!res.ok) throw new Error('translations ' + id + ': HTTP ' + res.status)
      return res.json()
    })
    .then((keys) => { locales[id] = keys }, (err) => {
      locales[id] = {}
      console.error(err)
    })
    .then(() => document.querySelectorAll('.fez').forEach((node) => node.fez?.refresh()))

  const translate = (key, args, fill) => {
    const dot = key.indexOf('.')
    if (dot < 1) return '[' + key + ']'
    const id = localeId(key.slice(0, dot))
    const keys = locales[id]
    if (!keys) {
      load(id)
      return ''
    }
    const sub = key.slice(dot + 1)
    if (!Object.hasOwn(keys, sub)) return '[' + key + ']'
    return keys[sub].replace(/%\{([^}]+)\}/g, (text, name) => (args && Object.hasOwn(args, name) ? fill(args[name]) : text))
  }

  const escapeHTML = (value) => String(value).replace(/[&<>"']/g, (ch) => '&#' + ch.charCodeAt(0) + ';')

  window.loadLocale = (...topics) => Promise.all(topics.map((topic) => load(localeId(topic))))
  window.t = (key, args) => translate(key, args, String)
  window.t.raw = (key, args) => translate(key, args, escapeHTML)
}

// exports send times as Unix seconds; API params take RFC 3339 strings
window.fromUnix = (seconds) => new Date(seconds * 1000)
window.toISO = (seconds) => fromUnix(seconds).toISOString()
