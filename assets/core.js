// Lux client core, forked from lux-fw assets/lux/core.js and cut down for lux-go.
//
// Lux.csrf reads <meta name="csrf-token" content="..."> on every access, so a
// layout re-render (pjax swap, sign-in) never leaves a stale token behind.
// $.ajax, Api() and api-form send it as X-CSRF-Token on every POST.
;(function (global) {
  var Lux = global.Lux = global.Lux || {};

  Object.defineProperty(Lux, 'csrf', {
    get: function () {
      var meta = global.document && global.document.querySelector('meta[name="csrf-token"]');
      return (meta && meta.getAttribute('content')) || null;
    },
    configurable: true,
  });
})(typeof window !== 'undefined' ? window : globalThis);
