// Browser client for the lux-go JSON API (forked from lux-fw dollar_api.js).
//
// Wire: POST /api/<name>/<action>, one JSON object as the body, X-CSRF-Token from
// <meta name="csrf-token"> (Lux.csrf). Names are singular, refs travel in the body:
//   Api('todo/rename', { ref, name })         POST /api/todo/rename {"ref":"...","name":"..."}
//   Api('/api/auth/me')                       the /api/ prefix is optional
//   Api(form)                                 form action is the path, fields via Api.formBody(form)
//   Api('generic/upload', formData)           a FormData body goes out as multipart (plain Go route)
// Answer: {"ok":true,"data":...} or {"ok":false,"error":{"code","message","fields"}}.
//
// Every call returns a chain; on success the chained methods run in the order first chained.
// A failed call always surfaces as an error toast, unless .error(fn) replaces it.
//   Api(path, opts)                    silent on success, but shows server errors
//   Api(path, opts).info()             toast on success too
//   Api(path, opts).silent()           explicit silent (the default)
//   Api(path, opts).topInfo()          silent save + flash the top progress bar
//   Api(path, opts).done(fn)           fn(response), response is the envelope ({ ok, data })
//   Api(path, opts).done('#id')        a done value, see below
//   Api(path, opts).error(fn)          replace the default error toast; fn(response)
//   Api(path, opts).refresh('#id')     refresh the page, or one node
//   Api(path, opts).reload()           refresh the page and scroll to top
//   Api(path, opts).close()            close the open Dialog
//
// Done values, one vocabulary for .done(value), api-form's done and data-done:
//   refresh        close the open Dialog, refresh the page
//   follow         load response.data.path
//   #id            close the open Dialog, refresh that node
//   /path/{key}    load the path, {key} filled (URL-encoded) from response.data
//   name           Api.doneHandlers[name](response, data, node), handlers the app registers
// Api.runDone(value, response, data, node) runs one; data is the posted body, node the form
// or element that posted. Api.fillPath(template, data) is the {key} filler, null when a key
// has no value.
//
// Api.request(path, body, { onProgress }) is the transport under both Api() and api-form:
// a Promise of the envelope that never rejects; network and non-JSON answers become
// { ok: false, error: { code: 'network' | 'bad_response', message } }.

const $ = window.$

const apiPath = path => path.startsWith('/api/') ? path : `/api/${path.replace(/^\//, '')}`

const failure = (code, message) => ({ ok: false, error: { code, message } })

const request = (path, body, opts = {}) => new Promise(resolve => {
  const xhr = new XMLHttpRequest()
  xhr.open('POST', apiPath(path), true)
  xhr.setRequestHeader('Accept', 'application/json')
  if (window.Lux?.csrf) xhr.setRequestHeader('X-CSRF-Token', Lux.csrf)

  if (opts.onProgress) {
    xhr.upload.onprogress = e => e.lengthComputable && opts.onProgress(Math.round(e.loaded / e.total * 100))
  }

  xhr.onload = () => {
    let response
    try { response = JSON.parse(xhr.responseText) } catch (_) {}
    if (!response || typeof response.ok != 'boolean') {
      response = failure('bad_response', xhr.responseText ? `Bad response from server (${xhr.status})` : `Empty response from server (${xhr.status})`)
    }
    resolve(response)
  }
  xhr.onerror = () => resolve(failure('network', 'Network error - request not sent'))

  if (body instanceof FormData) {
    xhr.send(body)
  } else {
    xhr.setRequestHeader('Content-Type', 'application/json')
    xhr.send(JSON.stringify(body || {}))
  }
})

// Form fields -> JSON body, the way lux-go params want them typed:
// * `a[b][c]` nests objects, `a[]` collects an array; a repeated plain name keeps the last value
// * `model` given: `model[field]` lands as top-level `field`
// * a checkbox without a value (or value "on") is true/false, an unchecked one included;
//   a checkbox with a value sends that value when checked (name it `x[]` for a list)
// * type=number/range: a number, empty is null
// * data-type="boolean" ("1"/"true"/"on"/"yes"), "integer", "number", "csv" (comma list
//   -> array), "json" or "string" on any field forces the type
// * `_csrf` is left out (the header carries it), so is the submitter unless it is the clicked one
const coerce = (type, value) => {
  switch (type) {
    case 'boolean': return ['1', 'true', 'on', 'yes'].includes(String(value).toLowerCase())
    case 'integer': return value === '' ? null : parseInt(value, 10)
    case 'number': return value === '' ? null : Number(value)
    case 'csv': return value === '' ? [] : String(value).split(',').map(s => s.trim()).filter(Boolean)
    case 'json': return value === '' ? null : JSON.parse(value)
    default: return value
  }
}

const assign = (out, name, value) => {
  const keys = name.replace(/\]/g, '').split('[')
  const list = name.endsWith('[]')
  if (list) keys.pop()
  let node = out
  keys.slice(0, -1).forEach(k => node = (node[k] ||= {}))
  const last = keys[keys.length - 1]
  if (list) (node[last] ||= []).push(value)
  else node[last] = value
}

const formBody = (form, submitter, model) => {
  form = $(form)[0]
  const out = {}
  for (const el of form.elements) {
    const name = el.name
    if (!name || name == '_csrf' || el.disabled || el.closest('fieldset[disabled]')) continue
    if (/^(submit|button|image|reset|file)$/.test(el.type) || el.tagName == 'BUTTON') {
      if (el === submitter) assign(out, name, el.value)
      continue
    }
    if (el.type == 'radio' && !el.checked) continue

    let value
    if (el.type == 'checkbox') {
      const flag = !el.hasAttribute('value') || el.value == 'on'
      if (flag) value = el.checked
      else if (el.checked) value = el.value
      else continue
    } else if (el.type == 'select-multiple') {
      value = [...el.selectedOptions].map(o => o.value)
    } else if (el.type == 'number' || el.type == 'range') {
      value = coerce('number', el.value)
    } else {
      value = el.value
    }
    if (el.dataset.type && typeof value == 'string') value = coerce(el.dataset.type, value)
    assign(out, name, value)
  }

  if (model && out[model] && typeof out[model] == 'object') {
    const nested = out[model]
    delete out[model]
    Object.assign(out, nested)
  }
  return out
}

const closeDialog = () => { if (window.Dialog?.isOpen()) Dialog.close() }

// a path template with every {key} filled from data, null when a key has no value
const fillPath = (template, data) => {
  let missing = false
  const path = template.replace(/\{(\w+)\}/g, (_, key) => {
    const value = data?.[key]
    if (value == null || value === '') missing = true
    return encodeURIComponent(value ?? '')
  })
  return missing ? null : path
}

const doneHandlers = {
  refresh() {
    closeDialog()
    Fez.refresh()
  },

  follow(response) {
    const path = response.data?.path
    path ? Fez.load(path) : Toast.error('Nothing to follow: no path in API response')
  },
}

const runDone = (done, response, data, node) => {
  if (done[0] == '/') {
    const path = fillPath(done, response.data)
    return path ? Fez.load(path) : Toast.error(`No data for ${done} in API response`)
  }

  if (done[0] == '#') {
    closeDialog()
    return Fez.refresh(done)
  }

  const handler = doneHandlers[done]
  handler ? handler(response, data, node) : Toast.error(`Unknown done handler [${done}]`)
}

class ApiResponse {
  constructor() {
    // bind every prototype method (incl. app-defined ones) so a method detached
    // from its receiver, e.g. `execHash.error || this.error`, keeps its `this`.
    for (const m of Object.getOwnPropertyNames(ApiResponse.prototype))
      if (m != 'constructor' && typeof this[m] == 'function') this[m] = this[m].bind(this)
  }

  onRequestDone(response, execHash = {}) {
    this.response = response
    this.data = response.data

    if (!response.ok) {
      (execHash.error || this.error)(response)
    } else {
      document.dispatchEvent(new CustomEvent('api:response', {
        detail: { path: this.path, response }
      }))
      for (const m of Object.keys(execHash)) if (m != 'error') this[m](execHash[m])
    }
  }
}

$.apiResponse = ApiResponse

// apps override or add chainable response methods to match their own stack
// (Dialog / Fez.load / Toast, etc.); methods should return `this` to stay chainable.
//   $.apiResponse.define({ close() { MyDialog.close(); return this } })
ApiResponse.define = methods => (Object.assign(ApiResponse.prototype, methods), ApiResponse)

// read fresh off the prototype each call so app overrides/additions are picked up
const apiMethods = () => Object.getOwnPropertyNames(ApiResponse.prototype)
  .filter(name => name != 'constructor' && name != 'onRequestDone' && typeof ApiResponse.prototype[name] == 'function')

// base chainable methods, declared through the same public API apps use
ApiResponse.define({
  close() {
    closeDialog()
    return this
  },

  // refresh page in place
  refresh(what) {
    if (what != false) {
      if (what == true) what = undefined
      Fez.refresh(what) // undefined = whole page; '#id' or element = that node
    }
    return this
  },

  // reload page and scroll to top
  reload() {
    Fez.refresh(null, { scroll: true })
    return this
  },

  // fn(response), or a done value
  done(func) {
    typeof func == 'string' ? runDone(func, this.response, this.body) : func(this.response)
    return this
  },

  // execute on error; a server error response always surfaces, even when silent.
  // callers that want to handle errors themselves pass a custom .error(fn).
  error() {
    Toast.api(this.response)
    return this
  },

  // documented no-op kept so app chains stay valid: success is already silent
  silent() {
    return this
  },

  // save silently and flash the top progress bar (see dollar_top_bar_info.js)
  topInfo() {
    $.topBarInfo()
    return this
  },

  // toast the response on success
  info() {
    Toast.api(this.response)
    return this
  }
})

$.api = window.Api = (path, opts) => {
  if (typeof path != 'string') {
    const form = $(path)[0]
    path = form.getAttribute('action')
    opts = formBody(form)
  }

  const apiResponse = new ApiResponse()
  apiResponse.path = apiPath(path)
  apiResponse.body = opts

  const execHash = {}
  const execOpts = {}
  apiMethods().forEach(m => {
    execHash[m] = args => {
      execOpts[m] = args
      return execHash
    }
  })

  request(path, opts).then(response => apiResponse.onRequestDone(response, execOpts))

  return execHash
}

Api.request = request
Api.formBody = formBody
Api.fillPath = fillPath
Api.doneHandlers = doneHandlers
Api.runDone = runDone
