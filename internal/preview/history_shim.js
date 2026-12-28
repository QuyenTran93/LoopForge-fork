(function () {
  var root = __AF_PREFIX__;
  var routed = __AF_ROUTED__;
  var h = window.history;
  var loc = window.location;
  if (!root || !h || typeof h.pushState !== "function" || typeof h.replaceState !== "function") return;
  var push = h.pushState;
  var replace = h.replaceState;
  var listen = window.addEventListener;
  var family = "/preview/";
  var pending = false;
  var booting = false;
  function inside(path) {
    return path === root || path.indexOf(root + "/") === 0;
  }
  function leaks(args) {
    if (args.length < 3 || args[2] == null) return false;
    try {
      var u = new URL(String(args[2]), document.baseURI);
      return u.origin === loc.origin && !inside(u.pathname);
    } catch (e) {
      return false;
    }
  }
  function strip() {
    if (!inside(loc.pathname)) return;
    replace.call(h, h.state, "", (loc.pathname.slice(root.length) || "/") + loc.search + loc.hash);
  }
  function restore() {
    pending = false;
    booting = false;
    if (!inside(loc.pathname)) {
      replace.call(h, h.state, "", root + loc.pathname + loc.search + loc.hash);
    }
  }
  function later() {
    if (pending) return;
    pending = true;
    // A task, not a microtask: browsers run microtasks between event
    // listeners, and every popstate listener must see the unprefixed path.
    setTimeout(restore, 0);
  }
  // Same rule as the gateway's stray-navigation redirect: a page on this
  // origin outside every preview path belongs to this preview.
  function stray(u) {
    return u.protocol === loc.protocol && u.host === loc.host && !inside(u.pathname) && u.pathname.indexOf(family) !== 0;
  }
  // The redirect needs a Referer under the preview path, which the address
  // lacks while unprefixed and noreferrer links never send.
  function leave(u, replacing) {
    restore();
    var to = root + u.pathname + u.search + u.hash;
    if (replacing) loc.replace(to);
    else loc.assign(to);
  }
  h.pushState = function () {
    restore();
    var out = push.apply(this, arguments);
    if (leaks(arguments)) later();
    return out;
  };
  h.replaceState = function () {
    var out = replace.apply(this, arguments);
    if (booting || leaks(arguments)) later();
    return out;
  };
  window.addEventListener("popstate", function () {
    strip();
    later();
  }, true);
  window.addEventListener("click", function (e) {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    var a = e.target && e.target.closest ? e.target.closest("a[href]") : null;
    if (!a || a.hasAttribute("download")) return;
    var target = a.getAttribute("target");
    if (target && target !== "_self") return;
    var u;
    try {
      u = new URL(a.getAttribute("href"), document.baseURI);
    } catch (err) {
      return;
    }
    if (!stray(u)) return;
    e.preventDefault();
    leave(u, false);
  });
  // A new window or tab (window.open, a target=_blank or named-target link,
  // a modifier or middle click) leaves this page: the click handler above
  // routes same-frame clicks only, and the new window sends no Referer that
  // would bring a root path back, so it would load the platform page at
  // that path. Root paths (and, in a dev server preview, its localhost
  // address: the intercept's fix()) move under the prefix. A link's href is
  // moved last, after the page's own handlers have read it (or from a
  // wrapped stopPropagation), and put back once the browser has read it.
  // Links inside shadow trees, closed ones included, and links clicked
  // while detached from the document (a.click() on a created element) are
  // covered as well.
  function devFix() {
    var info = window.__AGENTFLOW_DEV_SERVER__;
    return info && typeof info.fix === "function" ? info.fix : null;
  }
  function moved(href, link) {
    var u;
    try {
      u = new URL(String(href instanceof URL ? href.href : href), document.baseURI);
    } catch (e) {
      return null;
    }
    var fix = devFix();
    if (fix) {
      if (link && u.origin === loc.origin && u.pathname.indexOf(family) === 0) return null;
      var next = fix(u.href);
      return next && next !== u.href ? next : null;
    }
    return stray(u) ? loc.protocol + "//" + loc.host + root + u.pathname + u.search + u.hash : null;
  }
  var oopen = window.open;
  if (typeof oopen === "function") {
    window.open = function (u) {
      if (arguments.length > 0 && u != null && u !== "") {
        try {
          var fix = devFix();
          var next = fix ? fix(u instanceof URL ? u.href : u) : moved(u, false);
          if (next) arguments[0] = next;
        } catch (e) {}
      }
      return oopen.apply(this, arguments);
    };
  }
  function newWindow(e, a) {
    if (e.type === "auxclick") return e.button === 1;
    if (e.button !== 0) return false;
    if (e.ctrlKey || e.metaKey || e.shiftKey) return true;
    var target = a.getAttribute("target");
    if (target == null) {
      var base = document.querySelector("base[target]");
      target = base ? base.getAttribute("target") : "";
    }
    target = String(target).toLowerCase();
    return target !== "" && target !== "_self" && target !== "_parent" && target !== "_top";
  }
  var weak = typeof WeakMap === "function";
  // Paths recorded inside closed shadow roots: composedPath() seen from the
  // window leaves their nodes out.
  var innerPaths = weak ? new WeakMap() : null;
  function linkOf(e) {
    var path = (innerPaths && innerPaths.get(e)) || (typeof e.composedPath === "function" ? e.composedPath() : []);
    if (!path.length && e.target) {
      for (var n = e.target; n; n = n.parentNode) path.push(n);
    }
    for (var i = 0; i < path.length; i++) {
      var el = path[i];
      if (!el || el.nodeType !== 1) continue;
      var name = String(el.localName || "").toLowerCase();
      if ((name === "a" || name === "area") && el.hasAttribute("href")) return el;
    }
    return null;
  }
  function fixLink(e) {
    var a = linkOf(e);
    if (!a || a.hasAttribute("download") || !newWindow(e, a)) return null;
    var value = a.getAttribute("href");
    var fixed = moved(value, true);
    if (!fixed) return null;
    a.setAttribute("href", fixed);
    return function () {
      try {
        if (a.getAttribute("href") === fixed) a.setAttribute("href", value);
      } catch (err) {}
    };
  }
  function wrapEvent(e, name, after) {
    var orig = e[name];
    if (typeof orig !== "function") return;
    try {
      Object.defineProperty(e, name, {
        configurable: true,
        writable: true,
        value: function () {
          var result = orig.apply(this, arguments);
          after();
          return result;
        },
      });
    } catch (err) {}
  }
  var linkClicks = weak ? new WeakMap() : null;
  function firstLook(e) {
    if (!linkClicks || linkClicks.has(e)) return;
    var restore = null;
    var done = false;
    function apply() {
      if (done || e.defaultPrevented) return;
      done = true;
      restore = fixLink(e);
      if (restore) setTimeout(restore, 0);
    }
    wrapEvent(e, "stopPropagation", apply);
    wrapEvent(e, "stopImmediatePropagation", apply);
    wrapEvent(e, "preventDefault", function () {
      if (restore && e.defaultPrevented) restore();
    });
    linkClicks.set(e, apply);
  }
  function lastLook(e) {
    if (e.defaultPrevented) return;
    var apply = linkClicks && linkClicks.get(e);
    if (apply) apply();
    else {
      var restore = fixLink(e);
      if (restore) setTimeout(restore, 0);
    }
  }
  var clickTypes = ["click", "auxclick"];
  function hook(target, add) {
    for (var i = 0; i < clickTypes.length; i++) {
      add.call(target, clickTypes[i], firstLook, true);
      add.call(target, clickTypes[i], lastLook, false);
    }
  }
  var addListener = window.EventTarget ? EventTarget.prototype.addEventListener : listen;
  hook(window, listen);
  if (window.Element && typeof Element.prototype.attachShadow === "function") {
    var attach = Element.prototype.attachShadow;
    Element.prototype.attachShadow = function () {
      var shadow = attach.apply(this, arguments);
      try {
        if (innerPaths && shadow && shadow.mode === "closed") {
          for (var i = 0; i < clickTypes.length; i++) {
            addListener.call(
              shadow,
              clickTypes[i],
              function (e) {
                // Capture runs outside in, so the innermost root writes last.
                innerPaths.set(e, e.composedPath());
              },
              true,
            );
          }
        }
      } catch (e) {}
      return shadow;
    };
  }
  // An element outside the document dispatches its click to its own tree
  // only, which the window never sees: the top of that tree gets the same
  // listeners for the duration of the call.
  function detachedTop(node) {
    try {
      if (!node || typeof node.getRootNode !== "function") return null;
      var top = node.getRootNode({ composed: true });
      return top && top.nodeType !== 9 && top !== node.ownerDocument ? top : null;
    } catch (e) {
      return null;
    }
  }
  function aroundDetached(node, call) {
    var top = detachedTop(node);
    if (!top || !window.EventTarget) return call();
    var remove = EventTarget.prototype.removeEventListener;
    hook(top, addListener);
    try {
      return call();
    } finally {
      for (var i = 0; i < clickTypes.length; i++) {
        remove.call(top, clickTypes[i], firstLook, true);
        remove.call(top, clickTypes[i], lastLook, false);
      }
    }
  }
  if (window.HTMLElement && typeof HTMLElement.prototype.click === "function") {
    var oclick = HTMLElement.prototype.click;
    HTMLElement.prototype.click = function () {
      var self = this;
      var args = arguments;
      return aroundDetached(self, function () {
        return oclick.apply(self, args);
      });
    };
  }
  if (window.EventTarget && typeof EventTarget.prototype.dispatchEvent === "function") {
    var odispatch = EventTarget.prototype.dispatchEvent;
    EventTarget.prototype.dispatchEvent = function (event) {
      var self = this;
      var args = arguments;
      if (!event || (event.type !== "click" && event.type !== "auxclick") || !self || !self.nodeType) {
        return odispatch.apply(self, args);
      }
      return aroundDetached(self, function () {
        return odispatch.apply(self, args);
      });
    };
  }
  var nav = window.navigation;
  if (nav && typeof nav.addEventListener === "function") {
    nav.addEventListener("navigate", function (e) {
      var d = e.destination;
      if (!e.cancelable || d.sameDocument || e.formData || e.downloadRequest != null || e.navigationType === "traverse") return;
      var u;
      try {
        u = new URL(d.url);
      } catch (err) {
        return;
      }
      if (!stray(u)) return;
      e.preventDefault();
      leave(u, e.navigationType !== "push");
    });
  }
  if (routed && inside(loc.pathname)) {
    strip();
    booting = true;
    // Routers may start well after load (dynamic imports, awaited requests).
    // One that resumes its own history state never writes, but every router
    // listens for popstate right after reading the address; either ends the
    // boot. The timer only bounds bundles whose router never starts.
    window.addEventListener = function (type) {
      if (booting && type === "popstate") later();
      return listen.apply(this == null ? window : this, arguments);
    };
    listen.call(window, "load", function () {
      setTimeout(function () {
        if (booting) restore();
      }, 10000);
    });
  }
})();
