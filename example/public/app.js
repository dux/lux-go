// Helpers shared by the fez components in /fez.

// csrfToken goes with every API call: server pages carry it in <meta name="csrf-token">, the
// static index.html gets it from app/info (todo-app sets it).
window.csrfToken = document.querySelector('meta[name="csrf-token"]')?.content || ''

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

// Translations in the page language, <html lang> (the layout writes it, todo-app sets it from
// app/info). loadLocale(...topics) fetches each topic once from GET /_lux_/locale/<topic>/<lang>.json,
// which has the default language's keys filled in; t('topic.key', { name }) then reads it without
// waiting, fills %{name} and shows a missing key as [topic.key], as the server's c.T does.
const locales = {} // "<topic>/<lang>" -> keys
const loadingLocales = {} // "<topic>/<lang>" -> its fetch
const localeId = (topic) => topic + '/' + document.documentElement.lang

window.loadLocale = (...topics) => Promise.all(topics.map((topic) => {
  const id = localeId(topic)
  return loadingLocales[id] ||= fetch('/_lux_/locale/' + id + '.json')
    .then(async (res) => {
      if (!res.ok) throw new Error('translations ' + id + ': HTTP ' + res.status)
      locales[id] = await res.json()
    })
    .catch((err) => {
      delete loadingLocales[id]
      throw err
    })
}))

window.t = (key, args) => {
  const dot = key.indexOf('.')
  const keys = dot > 0 && locales[localeId(key.slice(0, dot))]
  const sub = key.slice(dot + 1)
  if (!keys || !Object.hasOwn(keys, sub)) return '[' + key + ']'
  return keys[sub].replace(/%\{(\w+)\}/g, (text, name) => (args && Object.hasOwn(args, name) ? String(args[name]) : text))
}

// exports send times as Unix seconds; API params take RFC 3339 strings
window.fromUnix = (seconds) => new Date(seconds * 1000)
window.toISO = (seconds) => fromUnix(seconds).toISOString()
