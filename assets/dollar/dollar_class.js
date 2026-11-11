// $ static helpers ported from the apps' Zepto helpers, kept out of the
// _dollar core so the base stays a thin Zepto-shaped shim.
//   $.untilTrue(fn)             poll until truthy
//   $.getStyle(url)             inject a remote stylesheet
//   $.eval(fn, ...a)            run an optional handler function
//   $.parseScripts(html, xhr)   run the inline <script>s of an ajax response
//   $.shuffle(list)             a shuffled copy (Fisher-Yates)

const $ = window.$

// poll until fn returns true, then stop. string form waits for a named global,
// then runs the callback once it appears.
//   $.untilTrue(() => { if (window.md5) { md5(key); return true } })
//   $.untilTrue('EventCalendar', () => init())
$.untilTrue = (...args) => {
  let func, timeout
  if (typeof args[0] == 'string') {
    func = () => { if (window[args[0]]) { args[1](); return true } }
    timeout = args[2]
  } else {
    func = args[0]
    timeout = args[1]
  }
  timeout ||= 200
  if (func() !== true) setTimeout(() => $.untilTrue(func, timeout), timeout)
}

// load a remote stylesheet via <link>; getScript's css counterpart, no-op if already present
$.getStyle = (url) => {
  if (document.querySelector(`link[href="${url}"]`)) return
  const l = document.createElement('link')
  l.rel = 'stylesheet'
  l.href = url
  document.head.appendChild(l)
}

// run a handler that may be missing, forwarding any extra args. Strings are not run: that
// needs eval, which a Content-Security-Policy without 'unsafe-eval' refuses.
$.eval = (fn, ...args) => {
  if (typeof fn == 'string') throw new Error(`$.eval: pass a function, not code (${fn.slice(0, 40)})`)
  if (typeof fn == 'function') return fn(...args)
}

// run the inline <script>s of an ajax response (innerHTML won't) and return the html without
// them; external (src) scripts are left untouched. Fez runs them as <script> elements with the
// page's CSP nonce, and on a page with a nonce only those carrying the nonce of the response's
// own Content-Security-Policy header: pass the response's xhr.
$.parseScripts = (html, xhr) => {
  const tmp = document.createElement('div')
  tmp.innerHTML = html
  Fez.runScripts(tmp, xhr?.getResponseHeader('content-security-policy'))
  return tmp.innerHTML
}

$.shuffle = list => {
  const out = list.slice()
  for (let i = out.length - 1; i >= 1; i--) {
    const j = Math.floor(Math.random() * (i + 1))
    ;[out[i], out[j]] = [out[j], out[i]]
  }
  return out
}
