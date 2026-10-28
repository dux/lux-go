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

// exports send times as Unix seconds; API params take RFC 3339 strings
window.fromUnix = (seconds) => new Date(seconds * 1000)
window.toISO = (seconds) => fromUnix(seconds).toISOString()
