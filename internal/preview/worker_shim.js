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
  // dev: the dev server preview's { prefix, port }, so that root paths and
  // http://localhost:PORT addresses used inside the worker stay under the
  // preview prefix, as they do in the page (devserver_intercept.js).
  function bootstrap(src, module, dev) {
    var s = JSON.stringify(src);
    var code =
      "(function(){var b=" + s + ",d=" + JSON.stringify(dev || null) + ",o=new URL(b).origin;" +
      "var L={localhost:1,'127.0.0.1':1,'0.0.0.0':1,'[::1]':1};" +
      "function r(u){try{var x=new URL(String(u instanceof URL?u.href:u),b);" +
      "if(d&&(x.protocol==='http:'||x.protocol==='https:')){" +
      "if(L[x.hostname]&&(x.port||(x.protocol==='http:'?'80':'443'))===String(d.port))x=new URL(x.pathname+x.search+x.hash,o);" +
      "if(x.origin===o&&x.pathname!==d.prefix&&x.pathname.indexOf(d.prefix+'/')!==0)x.pathname=d.prefix+x.pathname}" +
      "return x.href}catch(e){return u}}" +
      "if(self.importScripts){var i=self.importScripts;self.importScripts=function(){return i.apply(self,Array.prototype.map.call(arguments,r))}}" +
      "if(self.fetch){var f=self.fetch;self.fetch=function(x,p){if(typeof x==='string'||x instanceof URL)x=r(x);return f.call(self,x,p)}}" +
      "if(self.XMLHttpRequest){var p=XMLHttpRequest.prototype.open;XMLHttpRequest.prototype.open=function(m,u){if(arguments.length>1)arguments[1]=r(u);return p.apply(this,arguments)}}" +
      "})();" +
      (module
        ? // The page may post to the worker before import() has run the
          // module and it has registered its listeners. Those messages are
          // held back (this listener is the first one) and dispatched again,
          // in order, once the module registers a message listener (or sets
          // onmessage) or has loaded, whichever comes first. A module whose
          // top-level await waits for a message registers its listener
          // before import() can resolve, so it is not left waiting.
          // onmessage is an accessor of the worker global itself (WebIDL puts
          // the attributes of a [Global] interface on the instance, as
          // browsers do), or else of one of its prototypes; the wrapper goes
          // on the instance and the original is put back afterwards.
          // Held messages are dispatched one per task, as the browser
          // dispatches real ones, so a module that awaits a message (with a
          // once listener or a promise) resumes and registers its next
          // listener before the following message comes. Messages that
          // arrive while the queue drains join its end, keeping the order.
          // Those tasks are posted on a MessageChannel, not setTimeout:
          // nested timers are clamped to 4ms (and to 1s or more in a hidden
          // tab), so a replay paced by timers falls behind a page that keeps
          // posting, while a channel message is an ordinary task, like the
          // real messages it stands in for.
          "(function(){var q=[],done=false,going=false,replay=false,t=false,A=self.addEventListener,own=Object.getOwnPropertyDescriptor(self,'onmessage'),od=own||null,p=Object.getPrototypeOf(self);" +
          "while(!od&&p&&!(od=Object.getOwnPropertyDescriptor(p,'onmessage')))p=Object.getPrototypeOf(p);" +
          "if(od&&(!od.set||!od.get||(own&&!own.configurable)))od=null;" +
          "function h(e){if(done||replay)return;e.stopImmediatePropagation();q.push(e)}" +
          "A.call(self,'message',h);" +
          "var c=typeof MessageChannel==='function'?new MessageChannel():null,k=[];" +
          "if(c)c.port1.onmessage=function(){var f=k.shift();if(f)f()};" +
          "function later(f){if(c){k.push(f);c.port2.postMessage(0)}else setTimeout(f,0)}" +
          "function soon(){if(!going&&!t){t=true;later(flush)}}" +
          "self.addEventListener=function(y){var r=A.apply(this==null?self:this,arguments);if(String(y)==='message'&&(this==null||this===self))soon();return r};" +
          "if(od)Object.defineProperty(self,'onmessage',{configurable:true,enumerable:od.enumerable,get:function(){return od.get.call(self)},set:function(v){od.set.call(self,v);if(v)soon()}});" +
          "function flush(){if(going)return;going=true;self.addEventListener=A;if(od){if(own)Object.defineProperty(self,'onmessage',own);else delete self.onmessage}step()}" +
          "function step(){var e=q.shift();if(e){replay=true;try{" +
          "self.dispatchEvent(new MessageEvent('message',{data:e.data,origin:e.origin,lastEventId:e.lastEventId,source:e.source,ports:e.ports?Array.prototype.slice.call(e.ports):[]}))" +
          "}finally{replay=false}}" +
          "if(q.length)later(step);else{done=true;self.removeEventListener('message',h);if(c){c.port1.close();c.port2.close();c=null}}}" +
          "import(" + s + ").then(flush,function(e){flush();setTimeout(function(){throw e})})})();"
        : "importScripts(" + s + ");");
    return URL.createObjectURL(new Blob([code], { type: "text/javascript" }));
  }
  function wrap(name) {
    var Ctor = window[name];
    if (typeof Ctor !== "function") return;
    var Patched = function (url, options) {
      var target = url;
      try {
        var raw = String(url instanceof URL ? url.href : url);
        var info = window.__AGENTFLOW_DEV_SERVER__;
        var fix = info && info.fix;
        if (typeof fix === "function") raw = fix(raw);
        var u = new URL(raw, document.baseURI);
        if (u.protocol === "http:" || u.protocol === "https:") {
          var module = !!(options && typeof options === "object" && options.type === "module");
          var dev = info && typeof info.prefix === "string" && info.prefix ? { prefix: info.prefix, port: info.port } : null;
          target = bootstrap(u.href, module, dev);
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
  // SharedWorker is left alone: browsers refuse to start one from an opaque
  // origin, whatever its script URL, and throw SecurityError.
  wrap("Worker");
})();
