(function () {
  // Dev server pages run under a path prefix on the platform origin. This
  // keeps their requests, sockets and cookies inside that prefix: root paths
  // and http://localhost:PORT addresses are moved under it, and cookies are
  // namespaced so the page neither sees nor sends platform cookies.
  var root = __AF_PREFIX__;
  var port = String(__AF_PORT__);
  var loc = window.location;
  if (window.__AGENTFLOW_DEV_SERVER__) return;
  var info = (window.__AGENTFLOW_DEV_SERVER__ = { prefix: root, port: Number(port) });
  // The worker shim (worker_shim.js) moves worker scripts with fix().
  info.fix = function (href) {
    return fix(href);
  };
  var localHosts = { localhost: 1, "127.0.0.1": 1, "0.0.0.0": 1, "[::1]": 1 };
  function inside(path) {
    return path === root || path.indexOf(root + "/") === 0;
  }
  function fix(href) {
    if (href == null || href === "") return href;
    var u;
    try {
      u = new URL(String(href), loc.href);
    } catch (e) {
      return href;
    }
    var socket = u.protocol === "ws:" || u.protocol === "wss:";
    if (!socket && u.protocol !== "http:" && u.protocol !== "https:") return href;
    var changed = false;
    if (localHosts[u.hostname] && (u.port || (socket || u.protocol === "http:" ? "80" : "443")) === port) {
      u = new URL(u.pathname + u.search + u.hash, loc.href);
      if (socket) u.protocol = loc.protocol === "https:" ? "wss:" : "ws:";
      changed = true;
    } else if (socket && u.host === loc.host) {
      changed = false;
    } else if (u.origin !== loc.origin) {
      return href;
    }
    if (!inside(u.pathname)) {
      u.pathname = root + u.pathname;
      changed = true;
    }
    return changed ? u.href : href;
  }
  // The page is sandboxed into an opaque origin, so its requests to the
  // preview are cross-origin and the platform answers them with
  // Access-Control-Allow-Origin: * (the path token is the credential).
  // Browsers reject that answer for credentialed requests, and the platform
  // sends no cookie to the dev server anyway (namespaced cookies aside), so
  // "include" is lowered to "same-origin" for preview requests.
  function preview(href) {
    try {
      var u = new URL(String(href), loc.href);
      return u.origin === loc.origin && inside(u.pathname);
    } catch (e) {
      return false;
    }
  }
  var ofetch = window.fetch;
  if (ofetch) {
    window.fetch = function (input, init) {
      try {
        var isRequest = typeof Request !== "undefined" && input instanceof Request;
        if (isRequest) {
          var next = fix(input.url);
          if (next !== input.url) input = new Request(next, input);
        } else if (input != null) {
          input = fix(input instanceof URL ? input.href : input);
        }
        if (preview(isRequest ? input.url : input)) {
          if (init && init.credentials === "include") {
            var copy = {};
            for (var k in init) copy[k] = init[k];
            copy.credentials = "same-origin";
            init = copy;
          } else if (isRequest && input.credentials === "include" && !(init && init.credentials)) {
            input = new Request(input, { credentials: "same-origin" });
          }
        }
      } catch (e) {}
      return ofetch.call(this, input, init);
    };
  }
  var oopen = XMLHttpRequest.prototype.open;
  var osend = XMLHttpRequest.prototype.send;
  XMLHttpRequest.prototype.open = function (m, u) {
    if (arguments.length > 1 && u != null) {
      try {
        arguments[1] = fix(u instanceof URL ? u.href : u);
        this.__afPreview = preview(arguments[1]);
      } catch (e) {}
    }
    return oopen.apply(this, arguments);
  };
  XMLHttpRequest.prototype.send = function () {
    try {
      if (this.__afPreview && this.withCredentials) this.withCredentials = false;
    } catch (e) {}
    return osend.apply(this, arguments);
  };
  if (navigator.sendBeacon) {
    var obeacon = navigator.sendBeacon.bind(navigator);
    navigator.sendBeacon = function (u, d) {
      return obeacon(fix(u), d);
    };
  }
  if (window.EventSource) {
    var ES = window.EventSource;
    var PatchedES = function (u, o) {
      var next = fix(u instanceof URL ? u.href : u);
      if (o && o.withCredentials && preview(next)) o = { withCredentials: false };
      return new ES(next, o);
    };
    PatchedES.prototype = ES.prototype;
    PatchedES.CONNECTING = ES.CONNECTING;
    PatchedES.OPEN = ES.OPEN;
    PatchedES.CLOSED = ES.CLOSED;
    window.EventSource = PatchedES;
  }
  // Live reload sockets cannot cross the platform yet. A socket that fails
  // makes Vite poll the (reachable) dev server and reload the page forever,
  // so HMR clients get one that simply never connects; the page works and
  // shows edits on refresh.
  function hmrSocket(u, protocols) {
    var list = protocols == null ? [] : [].concat(protocols);
    for (var i = 0; i < list.length; i++) if (/^vite-(hmr|ping)$/.test(String(list[i]))) return true;
    try {
      return /\/_next\/webpack-hmr$/.test(new URL(u).pathname);
    } catch (e) {
      return false;
    }
  }
  if (window.WebSocket) {
    var WS = window.WebSocket;
    var Idle = function (u) {
      var t = typeof EventTarget === "function" ? new EventTarget() : document.createDocumentFragment();
      t.url = String(u);
      t.readyState = 0;
      t.protocol = "";
      t.extensions = "";
      t.bufferedAmount = 0;
      t.binaryType = "blob";
      t.onopen = t.onmessage = t.onerror = t.onclose = null;
      t.send = function () {};
      t.close = function () {
        t.readyState = 3;
      };
      t.CONNECTING = 0;
      t.OPEN = 1;
      t.CLOSING = 2;
      t.CLOSED = 3;
      return t;
    };
    var PatchedWS = function (u, p) {
      var next = fix(u instanceof URL ? u.href : u);
      if (hmrSocket(next, p)) return Idle(next);
      return p === undefined ? new WS(next) : new WS(next, p);
    };
    PatchedWS.prototype = WS.prototype;
    PatchedWS.CONNECTING = WS.CONNECTING;
    PatchedWS.OPEN = WS.OPEN;
    PatchedWS.CLOSING = WS.CLOSING;
    PatchedWS.CLOSED = WS.CLOSED;
    window.WebSocket = PatchedWS;
  }
  // Cookies are namespaced by run and port and kept under the preview
  // prefix, like the gateway does for Set-Cookie: a page writing
  // "sid=1; Path=/" must not leave it at the platform root, where every
  // other preview (and the platform) would see it.
  var cookiePrefix = __AF_COOKIE__;
  function scopeCookie(v) {
    var parts = String(v).split(";");
    var out = [cookiePrefix + parts[0].replace(/^\s+/, "")];
    for (var i = 1; i < parts.length; i++) {
      var attr = parts[i].replace(/^\s+|\s+$/g, "");
      var eq = attr.indexOf("=");
      var name = (eq < 0 ? attr : attr.slice(0, eq)).toLowerCase();
      if (!name || name === "domain") continue;
      if (name === "path") {
        var path = eq < 0 ? "" : attr.slice(eq + 1).replace(/^\s+/, "");
        if (path.charAt(0) !== "/") path = "/";
        if (!inside(path)) path = root + path;
        attr = "Path=" + path;
      }
      out.push(attr);
    }
    return out.join("; ");
  }
  var cookie = Object.getOwnPropertyDescriptor(Document.prototype, "cookie");
  if (cookie && cookie.configurable !== false && cookie.get && cookie.set) {
    Object.defineProperty(document, "cookie", {
      configurable: true,
      get: function () {
        return String(cookie.get.call(document))
          .split(/;\s*/)
          .filter(function (c) {
            return c.indexOf(cookiePrefix) === 0;
          })
          .map(function (c) {
            return c.slice(cookiePrefix.length);
          })
          .join("; ");
      },
      set: function (v) {
        cookie.set.call(document, scopeCookie(v));
      },
    });
  }
  // While the history shim hides the prefix from a booting router, root
  // paths resolve against the bare origin and requests carry no usable
  // Referer, so resource URLs set from script are moved here. Anchors are
  // left alone: routers read them, and the shim routes their clicks.
  var resourceAttrs = { src: 1, href: 1, poster: 1, data: 1, srcset: 1, imagesrcset: 1 };
  function resource(el, name) {
    var tag = el && el.tagName;
    if (!tag || !resourceAttrs[name]) return false;
    if (name === "href") return tag === "LINK" || tag === "use" || tag === "image";
    if (name === "srcset") return tag === "IMG" || tag === "SOURCE";
    if (name === "imagesrcset") return tag === "LINK";
    return tag !== "A" && tag !== "AREA" && tag !== "FORM" && tag !== "BASE";
  }
  // srcset lists image candidates ("/a.png 1x, /b.png 2x"). A URL runs to
  // the next whitespace and commas only separate candidates after one, as
  // browsers parse it, so data: URLs keep their commas.
  function fixSrcset(value) {
    if (typeof value !== "string" || value.indexOf("/") < 0) return value;
    var out = "";
    var i = 0;
    var n = value.length;
    var space = /[ \t\n\r\f]/;
    while (i < n) {
      var start = i;
      while (i < n && (space.test(value.charAt(i)) || value.charAt(i) === ",")) i++;
      out += value.slice(start, i);
      if (i >= n) break;
      start = i;
      while (i < n && !space.test(value.charAt(i))) i++;
      var u = value.slice(start, i);
      var trail = "";
      while (u.length && u.charAt(u.length - 1) === ",") {
        u = u.slice(0, -1);
        trail += ",";
      }
      if ((u.charAt(0) === "/" && u.charAt(1) !== "/") || /^(?:https?:)?\/\//i.test(u)) u = fix(u);
      out += u + trail;
      if (trail) continue;
      start = i;
      while (i < n && value.charAt(i) !== ",") i++;
      out += value.slice(start, i);
    }
    return out;
  }
  function fixAttr(name, value) {
    if (typeof value !== "string") return value;
    if (name === "srcset" || name === "imagesrcset") return fixSrcset(value);
    return value.charAt(0) === "/" ? fix(value) : value;
  }
  // CSS written from script (style attributes, element.style, <style>
  // text, constructed and inserted rules) resolves url(/…) and
  // @import "/…" against the bare origin as well, with no Referer that
  // would bring the request back, so its root paths move too. The server
  // does the same for CSS files and <style> in HTML (rewriteCSSURLs).
  var cssRootRe = /(url\(\s*)(["']?)(\/[^"')\s]*)(\2\s*\))|(@import\s+)(["'])(\/[^"']*)(\6)/gi;
  function fixCSS(text) {
    if (typeof text !== "string" || text.indexOf("/") < 0) return text;
    try {
      return text.replace(cssRootRe, function (m, a, q, u, z, ia, iq, iu, iz) {
        if (a !== undefined) return u.charAt(1) === "/" ? m : a + q + fix(u) + z;
        return iu.charAt(1) === "/" ? m : ia + iq + fix(iu) + iz;
      });
    } catch (e) {
      return text;
    }
  }
  var osetAttribute = Element.prototype.setAttribute;
  Element.prototype.setAttribute = function (name, value) {
    try {
      var lower = String(name).toLowerCase();
      if (resource(this, lower)) value = fixAttr(lower, value);
      else if (lower === "style") value = fixCSS(value);
    } catch (e) {}
    return osetAttribute.call(this, name, value);
  };
  // The same attributes set by namespace (xlink:href on SVG <use>/<image>)
  // or through their Attr node (el.attributes.style.value = …).
  function fixNamed(el, name, value) {
    var lower = String(name).toLowerCase();
    var colon = lower.indexOf(":");
    if (colon >= 0 && lower.slice(0, colon) === "xlink") lower = lower.slice(colon + 1);
    if (resource(el, lower)) return fixAttr(lower, value);
    if (lower === "style") return fixCSS(value);
    return value;
  }
  var osetAttributeNS = Element.prototype.setAttributeNS;
  if (osetAttributeNS) {
    Element.prototype.setAttributeNS = function (ns, name, value) {
      try {
        if (arguments.length > 2 && (ns == null || ns === "" || ns === "http://www.w3.org/1999/xlink")) {
          arguments[2] = fixNamed(this, name, value);
        }
      } catch (e) {}
      return osetAttributeNS.apply(this, arguments);
    };
  }
  function attrValue(attr, value) {
    try {
      if (attr && attr.ownerElement && !attr.namespaceURI) return fixNamed(attr.ownerElement, attr.name, value);
    } catch (e) {}
    return value;
  }
  function patchAttrSetter(proto, prop) {
    var desc = proto && Object.getOwnPropertyDescriptor(proto, prop);
    if (!desc || !desc.set || desc.configurable === false) return;
    Object.defineProperty(proto, prop, {
      configurable: true,
      enumerable: desc.enumerable,
      get: desc.get,
      set: function (value) {
        return desc.set.call(this, this && this.nodeType === 2 ? attrValue(this, value) : value);
      },
    });
  }
  if (window.Attr) patchAttrSetter(Attr.prototype, "value");
  function patchProperty(Ctor, prop, fixer) {
    var proto = Ctor && Ctor.prototype;
    var desc = proto && Object.getOwnPropertyDescriptor(proto, prop);
    if (!desc || !desc.set || desc.configurable === false) return;
    Object.defineProperty(proto, prop, {
      configurable: true,
      enumerable: desc.enumerable,
      get: desc.get,
      set: function (value) {
        try {
          if (fixer) value = fixer(value);
          else if (typeof value === "string" || value instanceof URL) value = fix(String(value));
        } catch (e) {}
        return desc.set.call(this, value);
      },
    });
  }
  [
    [window.HTMLImageElement, "src"],
    [window.HTMLScriptElement, "src"],
    [window.HTMLLinkElement, "href"],
    [window.HTMLSourceElement, "src"],
    [window.HTMLMediaElement, "src"],
    [window.HTMLVideoElement, "poster"],
    [window.HTMLIFrameElement, "src"],
    [window.HTMLTrackElement, "src"],
    [window.HTMLEmbedElement, "src"],
    [window.HTMLObjectElement, "data"],
    [window.HTMLInputElement, "src"],
  ].forEach(function (pair) {
    patchProperty(pair[0], pair[1]);
  });
  patchProperty(window.HTMLImageElement, "srcset", fixSrcset);
  patchProperty(window.HTMLSourceElement, "srcset", fixSrcset);
  patchProperty(window.HTMLLinkElement, "imageSrcset", fixSrcset);
  // Markup inserted from script (innerHTML and friends) resolves root paths
  // against the bare origin, and the sandboxed page sends no Referer that
  // would let the gateway move them back, so its resource URLs are fixed
  // before the browser parses it for real. The markup is first parsed into
  // an inert template, which loads nothing.
  var resourceSelector = "[src],[href],[poster],[data],[srcset],[imagesrcset]";
  var fixAttrs = ["src", "href", "poster", "data", "srcset", "imagesrcset"];
  var innerHTML = Object.getOwnPropertyDescriptor(Element.prototype, "innerHTML");
  function fixMarkup(markup) {
    if (typeof markup !== "string" || markup.indexOf("/") < 0 || !innerHTML || !innerHTML.get || !innerHTML.set) return markup;
    try {
      var t = document.createElement("template");
      innerHTML.set.call(t, markup);
      var changed = false;
      var found = t.content.querySelectorAll(resourceSelector);
      for (var i = 0; i < found.length; i++) {
        for (var j = 0; j < fixAttrs.length; j++) {
          var name = fixAttrs[j];
          var value = found[i].getAttribute(name);
          if (value == null || !resource(found[i], name)) continue;
          var next = fixAttr(name, value);
          if (next !== value) {
            osetAttribute.call(found[i], name, next);
            changed = true;
          }
        }
      }
      var styled = t.content.querySelectorAll("style,[style]");
      for (var si = 0; si < styled.length; si++) {
        var el = styled[si];
        var inline = el.getAttribute("style");
        if (inline != null) {
          var nextInline = fixCSS(inline);
          if (nextInline !== inline) {
            osetAttribute.call(el, "style", nextInline);
            changed = true;
          }
        }
        if (el.tagName === "STYLE") {
          var text = el.textContent;
          var nextText = fixCSS(text);
          if (nextText !== text) {
            el.textContent = nextText;
            changed = true;
          }
        }
      }
      return changed ? innerHTML.get.call(t) : markup;
    } catch (e) {
      return markup;
    }
  }
  function patchMarkupSetter(proto, prop) {
    var desc = proto && Object.getOwnPropertyDescriptor(proto, prop);
    if (!desc || !desc.set || desc.configurable === false) return;
    Object.defineProperty(proto, prop, {
      configurable: true,
      enumerable: desc.enumerable,
      get: desc.get,
      set: function (value) {
        var style = prop === "innerHTML" && this && this.tagName === "STYLE";
        return desc.set.call(this, style ? fixCSS(value) : fixMarkup(value));
      },
    });
  }
  patchMarkupSetter(Element.prototype, "innerHTML");
  patchMarkupSetter(Element.prototype, "outerHTML");
  if (window.ShadowRoot) patchMarkupSetter(ShadowRoot.prototype, "innerHTML");
  var oinsertHTML = Element.prototype.insertAdjacentHTML;
  if (oinsertHTML) {
    Element.prototype.insertAdjacentHTML = function (where, markup) {
      return oinsertHTML.call(this, where, fixMarkup(markup));
    };
  }
  // CSSOM and <style> text set from script.
  function patchCSSMethod(proto, name, index) {
    var orig = proto && proto[name];
    if (typeof orig !== "function") return;
    proto[name] = function () {
      if (arguments.length > index) arguments[index] = fixCSS(arguments[index]);
      return orig.apply(this, arguments);
    };
  }
  // Every property setter of a declaration can take a url(): camelCase,
  // dashed (style["background-image"]) and vendor names alike, and Firefox
  // keeps them on CSS2Properties. All of them go through fixCSS, which
  // leaves values without a root url() untouched.
  var declarationProtos = [];
  function patchDeclarations(Ctor) {
    var proto = Ctor && Ctor.prototype;
    if (!proto || declarationProtos.indexOf(proto) >= 0) return;
    declarationProtos.push(proto);
    var names = Object.getOwnPropertyNames(proto);
    for (var i = 0; i < names.length; i++) {
      if (names[i] === "parentRule" || names[i] === "length") continue;
      var desc = Object.getOwnPropertyDescriptor(proto, names[i]);
      if (desc && desc.set) patchProperty(Ctor, names[i], fixCSS);
    }
  }
  if (window.CSSStyleDeclaration) {
    patchCSSMethod(CSSStyleDeclaration.prototype, "setProperty", 1);
    patchDeclarations(window.CSSStyleDeclaration);
  }
  if (window.CSS2Properties) patchDeclarations(window.CSS2Properties);
  // Newer engines keep the property setters on CSSStyleProperties (the
  // prototype of element.style) rather than CSSStyleDeclaration; patch every
  // prototype of an inline style object, whatever it is called.
  if (window.CSSStyleProperties) patchDeclarations(window.CSSStyleProperties);
  try {
    var seen = [];
    for (var sp = Object.getPrototypeOf(document.createElement("div").style); sp && sp !== Object.prototype; sp = Object.getPrototypeOf(sp)) {
      if (seen.indexOf(sp) >= 0) break;
      seen.push(sp);
      if (sp.constructor && sp.constructor.prototype === sp) patchDeclarations(sp.constructor);
    }
  } catch (e) {}
  // Chromium keeps the property names of a style object (backgroundImage,
  // "background-image", …) as its own interceptor properties rather than
  // prototype accessors, so the patches above never see
  // el.style.backgroundImage = "url(/a.png)". There the style objects that
  // pages write to (element.style and rule.style) are handed out through a
  // Proxy that fixes every string written to them; one proxy per object, so
  // el.style === el.style still holds, and methods run on the real object.
  function styleNeedsProxy() {
    try {
      var probe = document.createElement("div").style;
      if (!Object.prototype.hasOwnProperty.call(probe, "backgroundImage")) return false;
      for (var pr = Object.getPrototypeOf(probe); pr; pr = Object.getPrototypeOf(pr)) {
        if (Object.getOwnPropertyDescriptor(pr, "backgroundImage")) return false;
      }
      return true;
    } catch (e) {
      return false;
    }
  }
  if (typeof Proxy === "function" && typeof WeakMap === "function" && styleNeedsProxy()) {
    var styleProxies = new WeakMap();
    var proxyOf = function (decl) {
      if (!decl || typeof decl !== "object") return decl;
      var known = styleProxies.get(decl);
      if (known) return known;
      var methods = {};
      known = new Proxy(decl, {
        get: function (target, prop) {
          var value = Reflect.get(target, prop, target);
          if (typeof value !== "function") return value;
          if (!methods[prop] || methods[prop].orig !== value) {
            var bound = function () {
              return value.apply(target, arguments);
            };
            bound.orig = value;
            methods[prop] = bound;
          }
          return methods[prop];
        },
        set: function (target, prop, value) {
          if (typeof value === "string" && typeof prop === "string") value = fixCSS(value);
          return Reflect.set(target, prop, value, target);
        },
      });
      styleProxies.set(decl, known);
      return known;
    };
    [window.HTMLElement, window.SVGElement, window.MathMLElement, window.CSSStyleRule, window.CSSKeyframeRule, window.CSSPageRule].forEach(function (Ctor) {
      var proto = Ctor && Ctor.prototype;
      var desc = proto && Object.getOwnPropertyDescriptor(proto, "style");
      if (!desc || !desc.get || desc.configurable === false) return;
      Object.defineProperty(proto, "style", {
        configurable: true,
        enumerable: desc.enumerable,
        get: function () {
          return proxyOf(desc.get.call(this));
        },
        set: desc.set
          ? function (value) {
              return desc.set.call(this, typeof value === "string" ? fixCSS(value) : value);
            }
          : undefined,
      });
    });
  }
  // element.style = "background: url(/a.png)" forwards to style.cssText
  // natively, without going through the patched cssText setter.
  [window.HTMLElement, window.SVGElement, window.MathMLElement, window.Element].forEach(function (Ctor) {
    patchProperty(Ctor, "style", function (value) {
      return typeof value === "string" ? fixCSS(value) : value;
    });
  });
  // An Attr filled in before it is attached (createAttribute("style"),
  // then setAttributeNode or attributes.setNamedItem) has no element yet
  // when its value is set; it is fixed when attached.
  function fixAttrNode(el, attr) {
    try {
      if (!el || !attr || attr.nodeType !== 2) return;
      var ns = attr.namespaceURI;
      if (ns && ns !== "http://www.w3.org/1999/xlink") return;
      var value = attr.value;
      var next = fixNamed(el, ns ? "xlink:" + attr.localName : attr.name, value);
      if (next !== value) attr.value = next;
    } catch (e) {}
  }
  ["setAttributeNode", "setAttributeNodeNS"].forEach(function (name) {
    var orig = Element.prototype[name];
    if (typeof orig !== "function") return;
    Element.prototype[name] = function (attr) {
      fixAttrNode(this, attr);
      return orig.apply(this, arguments);
    };
  });
  if (window.NamedNodeMap) {
    var ownerOf = function (map) {
      try {
        var any = map.length ? map.item(0) : null;
        if (any && any.ownerElement) return any.ownerElement;
      } catch (e) {}
      return mapOwners && mapOwners.get(map);
    };
    var mapOwners = typeof WeakMap === "function" ? new WeakMap() : null;
    var attributesDesc = Object.getOwnPropertyDescriptor(Element.prototype, "attributes");
    if (mapOwners && attributesDesc && attributesDesc.get && attributesDesc.configurable !== false) {
      Object.defineProperty(Element.prototype, "attributes", {
        configurable: true,
        enumerable: attributesDesc.enumerable,
        get: function () {
          var map = attributesDesc.get.call(this);
          try {
            if (map && !mapOwners.has(map)) mapOwners.set(map, this);
          } catch (e) {}
          return map;
        },
      });
    }
    ["setNamedItem", "setNamedItemNS"].forEach(function (name) {
      var orig = NamedNodeMap.prototype[name];
      if (typeof orig !== "function") return;
      NamedNodeMap.prototype[name] = function (attr) {
        fixAttrNode(ownerOf(this), attr);
        return orig.apply(this, arguments);
      };
    });
  }
  // CSS Typed OM: el.attributeStyleMap.set("background-image", "url(/a.png)")
  // and CSSStyleValue.parse("background-image", "url(/a.png)").
  function patchCSSValues(proto, name, from) {
    var orig = proto && proto[name];
    if (typeof orig !== "function") return;
    proto[name] = function () {
      for (var i = from; i < arguments.length; i++) {
        if (typeof arguments[i] === "string") arguments[i] = fixCSS(arguments[i]);
      }
      return orig.apply(this, arguments);
    };
  }
  if (window.StylePropertyMap) {
    patchCSSValues(StylePropertyMap.prototype, "set", 1);
    patchCSSValues(StylePropertyMap.prototype, "append", 1);
  }
  if (window.CSSStyleValue) {
    patchCSSValues(CSSStyleValue, "parse", 1);
    patchCSSValues(CSSStyleValue, "parseAll", 1);
  }
  if (window.CSSStyleSheet) {
    patchCSSMethod(CSSStyleSheet.prototype, "insertRule", 0);
    patchCSSMethod(CSSStyleSheet.prototype, "replace", 0);
    patchCSSMethod(CSSStyleSheet.prototype, "replaceSync", 0);
  }
  if (window.CSSGroupingRule) patchCSSMethod(CSSGroupingRule.prototype, "insertRule", 0);
  function inStyle(node) {
    return node && node.tagName === "STYLE";
  }
  var textContent = Object.getOwnPropertyDescriptor(Node.prototype, "textContent");
  if (textContent && textContent.set && textContent.configurable !== false) {
    Object.defineProperty(Node.prototype, "textContent", {
      configurable: true,
      enumerable: textContent.enumerable,
      get: textContent.get,
      set: function (value) {
        if (this && this.nodeType === 2) value = attrValue(this, value);
        else if (inStyle(this)) value = fixCSS(value);
        return textContent.set.call(this, value);
      },
    });
  }
  // style.appendChild(document.createTextNode(css)), as style loaders do.
  function fixStyleText(parent, node) {
    try {
      if (inStyle(parent) && node && node.nodeType === 3) {
        var next = fixCSS(node.data);
        if (next !== node.data) node.data = next;
      }
    } catch (e) {}
  }
  // Text of a <style> changed in place, or added as strings (nodeValue of
  // an Attr goes through attrValue, like Attr.value).
  if (window.CharacterData) {
    var dataDesc = Object.getOwnPropertyDescriptor(CharacterData.prototype, "data");
    if (dataDesc && dataDesc.set && dataDesc.configurable !== false) {
      Object.defineProperty(CharacterData.prototype, "data", {
        configurable: true,
        enumerable: dataDesc.enumerable,
        get: dataDesc.get,
        set: function (value) {
          return dataDesc.set.call(this, this && this.nodeType === 3 && inStyle(this.parentNode) ? fixCSS(value) : value);
        },
      });
    }
  }
  var nodeValueDesc = Object.getOwnPropertyDescriptor(Node.prototype, "nodeValue");
  if (nodeValueDesc && nodeValueDesc.set && nodeValueDesc.configurable !== false) {
    Object.defineProperty(Node.prototype, "nodeValue", {
      configurable: true,
      enumerable: nodeValueDesc.enumerable,
      get: nodeValueDesc.get,
      set: function (value) {
        if (this && this.nodeType === 2) value = attrValue(this, value);
        else if (this && this.nodeType === 3 && inStyle(this.parentNode)) value = fixCSS(value);
        return nodeValueDesc.set.call(this, value);
      },
    });
  }
  if (window.HTMLElement) {
    ["innerText", "outerText"].forEach(function (prop) {
      var desc = Object.getOwnPropertyDescriptor(HTMLElement.prototype, prop);
      if (!desc || !desc.set || desc.configurable === false) return;
      Object.defineProperty(HTMLElement.prototype, prop, {
        configurable: true,
        enumerable: desc.enumerable,
        get: desc.get,
        set: function (value) {
          return desc.set.call(this, prop === "innerText" && inStyle(this) ? fixCSS(value) : value);
        },
      });
    });
  }
  ["append", "prepend", "replaceChildren"].forEach(function (name) {
    var orig = Element.prototype[name];
    if (typeof orig !== "function") return;
    Element.prototype[name] = function () {
      if (inStyle(this)) {
        for (var i = 0; i < arguments.length; i++) {
          if (typeof arguments[i] === "string") arguments[i] = fixCSS(arguments[i]);
          else fixStyleText(this, arguments[i]);
        }
      }
      return orig.apply(this, arguments);
    };
  });
  var oappendChild = Node.prototype.appendChild;
  Node.prototype.appendChild = function (node) {
    fixStyleText(this, node);
    return oappendChild.call(this, node);
  };
  var oinsertBefore = Node.prototype.insertBefore;
  Node.prototype.insertBefore = function (node, ref) {
    fixStyleText(this, node);
    return oinsertBefore.call(this, node, ref);
  };
  // Forms submit to their action; a root one would leave the preview the
  // same way. The browser reads the action only after the submit event has
  // run, so the rewrite happens last: in the window's bubble phase, after
  // the page's own handlers (a client router reading form.action sees what
  // the page wrote), and not at all when they cancelled the submission. The
  // page's attributes are put back once the browser has read them. The
  // patched submit(), which fires no event, does the same around the call.
  function fixForm(form, submitter) {
    var undo = [];
    function swap(el, name) {
      var value = el && el.getAttribute && el.getAttribute(name);
      if (!value || value.charAt(0) !== "/") return;
      var fixed = fix(value);
      if (fixed === value) return;
      osetAttribute.call(el, name, fixed);
      undo.push(function () {
        if (el.getAttribute(name) === fixed) osetAttribute.call(el, name, value);
      });
    }
    try {
      swap(form, "action");
      swap(submitter, "formaction");
    } catch (e) {}
    return function () {
      for (var i = 0; i < undo.length; i++) {
        try {
          undo[i]();
        } catch (e) {}
      }
    };
  }
  // A page handler that stops propagation without cancelling keeps the
  // bubble listener from running, and a root POST would then leave the
  // preview (the stray recovery only replays GETs). A capture listener on
  // window, which runs before any page handler, wraps the event's
  // stopPropagation and stopImmediatePropagation so the rewrite happens
  // there instead; a later preventDefault puts the page's attributes back.
  var formSubmits = typeof WeakMap === "function" ? new WeakMap() : null;
  window.addEventListener(
    "submit",
    function (e) {
      var form = e.target;
      if (!formSubmits || !form || form.tagName !== "FORM") return;
      var restore = null;
      function apply() {
        if (restore || e.defaultPrevented) return;
        restore = fixForm(form, e.submitter);
        setTimeout(restore, 0);
      }
      function wrap(name, after) {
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
      wrap("stopPropagation", apply);
      wrap("stopImmediatePropagation", apply);
      wrap("preventDefault", function () {
        if (restore && e.defaultPrevented) restore();
      });
      formSubmits.set(e, apply);
    },
    true,
  );
  window.addEventListener("submit", function (e) {
    if (e.defaultPrevented || !e.target || e.target.tagName !== "FORM") return;
    var apply = formSubmits && formSubmits.get(e);
    if (apply) apply();
    else setTimeout(fixForm(e.target, e.submitter), 0);
  });
  if (window.HTMLFormElement) {
    var osubmit = HTMLFormElement.prototype.submit;
    HTMLFormElement.prototype.submit = function () {
      var restore = fixForm(this, null);
      try {
        return osubmit.apply(this, arguments);
      } finally {
        restore();
      }
    };
  }
  // New windows (window.open, target=_blank and named-target links, modifier
  // and middle clicks) are moved under the prefix by the history shim
  // (history_shim.js), which run previews share; it uses fix() above.
})();
