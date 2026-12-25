(function () {
  // Dev server pages and workspace files run sandboxed in an opaque origin,
  // so the platform's side panel can no longer read the frame's location,
  // drive its history or inspect its DOM. This bridge does it for the panel
  // over postMessage. It only talks to the platform (this URL's own origin,
  // which hosts the panel) and only takes commands from the parent window.
  var root = __AF_PREFIX__;
  var loc = window.location;
  var parentWin = window.parent;
  if (window.__AGENTFLOW_PREVIEW_BRIDGE__ || !parentWin || parentWin === window) return;
  window.__AGENTFLOW_PREVIEW_BRIDGE__ = true;
  var platform = loc.protocol + "//" + loc.host;
  function send(msg) {
    msg.__afDevPreview = 1;
    try {
      parentWin.postMessage(msg, platform);
    } catch (e) {}
  }
  function path() {
    var p = loc.pathname;
    if (p === root) p = "/";
    else if (p.indexOf(root + "/") === 0) p = p.slice(root.length);
    return p + loc.search + loc.hash;
  }
  var last = "";
  function report() {
    var now = path();
    if (now === last) return;
    last = now;
    send({ type: "location", path: now, title: document.title || "" });
  }
  // Client routers change the address without a load; poll like the panel
  // used to.
  setInterval(report, 500);
  window.addEventListener("popstate", report);
  window.addEventListener("hashchange", report);

  // Element picking. The description mirrors chatbot/src/element-context.js
  // (component detection aside).
  var styleKeys = ["display", "position", "width", "height", "margin", "padding", "gap", "flex-direction", "justify-content",
    "align-items", "color", "background-color", "font-size", "font-weight", "line-height", "border", "border-radius",
    "box-shadow", "opacity"];
  var layoutKeys = { gap: 1, "flex-direction": 1, "justify-content": 1, "align-items": 1 };
  var styleDefaults = { position: "static", opacity: "1", "font-weight": "400" };
  var boring = /^(none|normal|auto|0px|0px none.*|rgba\(0, 0, 0, 0\))$/;
  function clip(value, limit) {
    var text = String(value || "").replace(/\s+/g, " ").replace(/^\s+|\s+$/g, "");
    return text.length > limit ? text.slice(0, limit) + "\u2026" : text;
  }
  function esc(v) {
    return window.CSS && CSS.escape ? CSS.escape(v) : String(v).replace(/[^a-zA-Z0-9_-]/g, "\\$&");
  }
  function classes(el) {
    var out = [];
    var list = el.classList || [];
    for (var i = 0; i < list.length && out.length < 2; i++) {
      var c = list[i];
      if (!/^(css|sc|jsx|svelte|emotion)-|^[a-z]{1,3}[-_]?(?=[0-9a-z]*[0-9])[0-9a-z]{5,}$/i.test(c) && c.length <= 40) out.push(c);
    }
    return out;
  }
  function unique(sel, el) {
    try {
      var found = document.querySelectorAll(sel);
      return found.length === 1 && found[0] === el;
    } catch (e) {
      return false;
    }
  }
  function step(el) {
    var tag = el.tagName.toLowerCase();
    var testId = el.getAttribute("data-testid") || el.getAttribute("data-test-id");
    if (testId) return tag + '[data-testid="' + testId.replace(/"/g, '\\"') + '"]';
    return tag + classes(el).map(function (c) { return "." + esc(c); }).join("");
  }
  function nth(el, base) {
    var parent = el.parentElement;
    if (!parent) return base;
    var same = [];
    for (var i = 0; i < parent.children.length; i++) if (parent.children[i].tagName === el.tagName) same.push(parent.children[i]);
    return same.length > 1 ? base + ":nth-of-type(" + (same.indexOf(el) + 1) + ")" : base;
  }
  function selector(el) {
    if (el.id && unique("#" + esc(el.id), el)) return "#" + esc(el.id);
    var parts = [];
    for (var node = el; node && node.nodeType === 1 && node !== document.documentElement; node = node.parentElement) {
      if (node !== el && node.id && unique("#" + esc(node.id), node)) {
        parts.unshift("#" + esc(node.id));
        break;
      }
      parts.unshift(step(node));
      if (unique(parts.join(" > "), el)) return parts.join(" > ");
      parts[0] = nth(node, parts[0]);
      if (unique(parts.join(" > "), el)) return parts.join(" > ");
    }
    return parts.join(" > ");
  }
  function label(el) {
    var tag = el.tagName.toLowerCase();
    var id = el.id ? "#" + el.id : "";
    var cls = !id && classes(el)[0] ? "." + classes(el)[0] : "";
    var text = clip(el.innerText != null ? el.innerText : el.textContent, 16);
    return tag + id + cls + (text ? " \u300c" + text + "\u300d" : "");
  }
  function box(el) {
    var r = el.getBoundingClientRect();
    return { x: r.left, y: r.top, width: r.width, height: r.height };
  }
  function describe(el) {
    var computed = window.getComputedStyle(el);
    var styles = {};
    var layout = /flex|grid/.test(computed.getPropertyValue("display"));
    for (var i = 0; i < styleKeys.length; i++) {
      var key = styleKeys[i];
      var value = computed.getPropertyValue(key);
      if (!layout && layoutKeys[key]) continue;
      if (!value || boring.test(value) || styleDefaults[key] === value) continue;
      styles[key] = value;
    }
    var html = (el.outerHTML || "").replace(/ data-agentflow-ref="[^"]*"/g, "");
    var r = box(el);
    return {
      title: clip(document.title, 120),
      selector: selector(el),
      tag: el.tagName.toLowerCase(),
      text: clip(el.innerText != null ? el.innerText : el.textContent, 200),
      html: html.length > 3000 ? html.slice(0, 3000) + "\u2026" : html,
      rect: { x: Math.round(r.x), y: Math.round(r.y), width: Math.round(r.width), height: Math.round(r.height) },
      viewport: { width: window.innerWidth, height: window.innerHeight },
      styles: styles,
    };
  }
  var picking = false;
  var hovered = null;
  var picked = null;
  var cursor = null;
  var blocked = ["mousedown", "mouseup", "pointerdown", "pointerup", "dblclick", "contextmenu", "auxclick"];
  function target(event) {
    var el = event.target;
    return el && el.nodeType === 1 && el !== document.documentElement ? el : null;
  }
  function block(event) {
    event.preventDefault();
    event.stopPropagation();
    if (event.stopImmediatePropagation) event.stopImmediatePropagation();
  }
  function move(event) {
    var el = target(event);
    if (el === hovered) return;
    hovered = el;
    send({ type: "hover", box: el ? box(el) : null, label: el ? label(el) : "" });
  }
  function click(event) {
    block(event);
    var el = target(event);
    if (!el) return;
    picked = el;
    stopPicking();
    send({ type: "picked", box: box(el), label: label(el), element: describe(el) });
  }
  function key(event) {
    if (event.key !== "Escape") return;
    block(event);
    picked = null;
    stopPicking();
    send({ type: "pickEnd" });
  }
  function leave() {
    hovered = null;
    send({ type: "hover", box: null, label: "" });
  }
  function startPicking() {
    if (picking || !document.documentElement) return;
    picking = true;
    picked = null;
    cursor = document.createElement("style");
    cursor.setAttribute("data-af-pick", "");
    cursor.textContent = "*{cursor:crosshair!important}";
    (document.head || document.documentElement).appendChild(cursor);
    document.addEventListener("mousemove", move, true);
    document.addEventListener("click", click, true);
    document.addEventListener("keydown", key, true);
    document.documentElement.addEventListener("mouseleave", leave);
    for (var i = 0; i < blocked.length; i++) document.addEventListener(blocked[i], block, true);
  }
  function stopPicking() {
    if (!picking) return;
    picking = false;
    hovered = null;
    document.removeEventListener("mousemove", move, true);
    document.removeEventListener("click", click, true);
    document.removeEventListener("keydown", key, true);
    if (document.documentElement) document.documentElement.removeEventListener("mouseleave", leave);
    for (var i = 0; i < blocked.length; i++) document.removeEventListener(blocked[i], block, true);
    if (cursor) cursor.remove();
    cursor = null;
  }
  // The panel keeps outlines on the element while the page scrolls.
  function follow() {
    if (picked && picked.isConnected) send({ type: "box", box: box(picked) });
  }
  window.addEventListener("scroll", follow, true);
  window.addEventListener("resize", follow);

  window.addEventListener("message", function (event) {
    if (event.source !== parentWin || event.origin !== platform) return;
    var msg = event.data;
    if (!msg || msg.__afDevPreview !== 1) return;
    switch (msg.type) {
      case "history":
        history.go(Number(msg.step) || 0);
        break;
      case "pick":
        if (msg.on) startPicking();
        else {
          stopPicking();
          picked = null;
        }
        break;
      case "hello":
        last = "";
        report();
        break;
    }
  });
  send({ type: "ready" });
  report();
})();
