(function () {
  // A sandboxed preview page has an opaque origin, so the browser refuses
  // to start a Worker from the page's own (platform host) URL: the script is
  // cross-origin to the page. A worker started from a blob: URL the page
  // creates shares the page's opaque origin, so the shim starts the worker
  // from a small blob bootstrap that loads the real script: importScripts()
  // for classic workers, import() for module workers (the platform answers
  // their CORS requests). Browsers refuse a module worker from a blob: URL
  // of an opaque origin, so the bootstrap of a module worker is itself a
  // classic worker. In the worker, location is the blob: URL, so the
  // bootstrap resolves the relative URLs it passes to importScripts, fetch
  // and XMLHttpRequest against the script's address instead.
  if (window.__AGENTFLOW_WORKER_SHIM__) return;
  window.__AGENTFLOW_WORKER_SHIM__ = true;
  if (String(window.origin) !== "null" || typeof Blob !== "function" || !window.URL || !URL.createObjectURL) return;
  function bootstrap(src, module) {
    var s = JSON.stringify(src);
    var code =
      "(function(){var b=" + s + ";function r(u){try{return new URL(String(u instanceof URL?u.href:u),b).href}catch(e){return u}}" +
      "if(self.importScripts){var i=self.importScripts;self.importScripts=function(){return i.apply(self,Array.prototype.map.call(arguments,r))}}" +
      "if(self.fetch){var f=self.fetch;self.fetch=function(x,o){if(typeof x==='string'||x instanceof URL)x=r(x);return f.call(self,x,o)}}" +
      "if(self.XMLHttpRequest){var p=XMLHttpRequest.prototype.open;XMLHttpRequest.prototype.open=function(m,u){if(arguments.length>1)arguments[1]=r(u);return p.apply(this,arguments)}}" +
      "})();" +
      (module ? "import(" + s + ").catch(function(e){setTimeout(function(){throw e})});" : "importScripts(" + s + ");");
    return URL.createObjectURL(new Blob([code], { type: "text/javascript" }));
  }
  function wrap(name) {
    var Ctor = window[name];
    if (typeof Ctor !== "function") return;
    var Patched = function (url, options) {
      var target = url;
      try {
        var raw = String(url instanceof URL ? url.href : url);
        var fix = window.__AGENTFLOW_DEV_SERVER__ && window.__AGENTFLOW_DEV_SERVER__.fix;
        if (typeof fix === "function") raw = fix(raw);
        var u = new URL(raw, document.baseURI);
        if (u.protocol === "http:" || u.protocol === "https:") {
          var module = !!(options && typeof options === "object" && options.type === "module");
          target = bootstrap(u.href, module);
          if (module) {
            var copy = {};
            for (var k in options) if (k !== "type") copy[k] = options[k];
            options = copy;
          }
        }
      } catch (e) {
        target = url;
      }
      return arguments.length > 1 ? new Ctor(target, options) : new Ctor(target);
    };
    Patched.prototype = Ctor.prototype;
    window[name] = Patched;
  }
  wrap("Worker");
  wrap("SharedWorker");
})();
