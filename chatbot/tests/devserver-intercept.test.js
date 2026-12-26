// The dev server intercept script (internal/preview/devserver_intercept.js)
// runs in a page sandboxed into an opaque origin: credentialed requests to
// the preview would fail CORS, and root paths in markup inserted from script
// would leave the preview, since such pages send no Referer.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { beforeAll, describe, expect, test, vi } from "vitest";

const source = readFileSync(resolve(__dirname, "../../internal/preview/devserver_intercept.js"), "utf8");
// New windows are handled by the history shim, which dev server pages get
// right after the intercept (and run previews share).
const historyShim = readFileSync(resolve(__dirname, "../../internal/preview/history_shim.js"), "utf8");
const prefix = "/devpreview/run-i/3000";
let fetched;
const opened = vi.fn(() => null);

// jsdom has no CSS Typed OM; stand-ins record what the patched methods pass.
const typedOM = [];
function StylePropertyMapStub() {}
StylePropertyMapStub.prototype.set = (p, v) => typedOM.push([p, v]);
StylePropertyMapStub.prototype.append = (p, v) => typedOM.push([p, v]);
const CSSStyleValueStub = { parse: (p, v) => typedOM.push([p, v]), parseAll: (p, v) => typedOM.push([p, v]) };

beforeAll(() => {
  window.StylePropertyMap = StylePropertyMapStub;
  window.CSSStyleValue = CSSStyleValueStub;
  history.replaceState(null, "", `${prefix}/app/`);
  fetched = vi.fn(async () => new Response("ok"));
  window.fetch = fetched;
  window.open = opened;
  delete window.__AGENTFLOW_DEV_SERVER__;
  (0, eval)(
    source
      .replace("__AF_PREFIX__", JSON.stringify(prefix))
      .replace("__AF_PORT__", "3000")
      .replace("__AF_COOKIE__", JSON.stringify("af_devpreview_run-i_3000_")),
  );
  (0, eval)(historyShim.replace("__AF_PREFIX__", JSON.stringify(prefix)).replace("__AF_ROUTED__", "false"));
});

test("credentialed fetches to the preview become same-origin ones", async () => {
  await window.fetch("/api/me", { credentials: "include", method: "POST" });
  let [input, init] = fetched.mock.calls.at(-1);
  expect(input).toBe(`${location.origin}${prefix}/api/me`);
  expect(init).toEqual({ credentials: "same-origin", method: "POST" });
  // Other origins keep what the page asked for.
  await window.fetch("https://api.example.test/x", { credentials: "include" });
  [input, init] = fetched.mock.calls.at(-1);
  expect(init.credentials).toBe("include");
});

test("credentialed XHR to the preview is sent without credentials", () => {
  const xhr = new XMLHttpRequest();
  xhr.open("GET", "/api/me");
  xhr.withCredentials = true;
  xhr.send();
  expect(xhr.withCredentials).toBe(false);
  xhr.abort();
  const other = new XMLHttpRequest();
  other.open("GET", "https://api.example.test/x");
  other.withCredentials = true;
  other.send();
  expect(other.withCredentials).toBe(true);
  other.abort();
});

test("root resource paths in inserted markup move under the prefix", () => {
  const div = document.createElement("div");
  div.innerHTML = '<img src="/logo.png"><a href="/login">in</a><img src="//cdn.test/x.png">';
  expect(div.querySelector("img").getAttribute("src")).toBe(`${location.origin}${prefix}/logo.png`);
  // Anchors are left to the history shim; other origins are untouched.
  expect(div.querySelector("a").getAttribute("href")).toBe("/login");
  expect(div.querySelectorAll("img")[1].getAttribute("src")).toBe("//cdn.test/x.png");
  div.insertAdjacentHTML("beforeend", '<script src="/s.js"></script>');
  expect(div.querySelector("script").getAttribute("src")).toBe(`${location.origin}${prefix}/s.js`);
});

test("forms submitting to root paths stay inside the preview", () => {
  const form = document.createElement("form");
  form.setAttribute("action", "/login");
  document.body.appendChild(form);
  form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
  expect(form.getAttribute("action")).toBe(`${location.origin}${prefix}/login`);
  form.remove();
});

test("client routers see the page's own form action; the browser gets the prefixed one", () => {
  vi.useFakeTimers();
  try {
    const form = document.createElement("form");
    form.setAttribute("action", "/search");
    const button = document.createElement("button");
    button.setAttribute("formaction", "/go");
    form.appendChild(button);
    document.body.appendChild(form);
    const seen = [];
    document.addEventListener("submit", () => seen.push(form.getAttribute("action")), true);
    form.addEventListener("submit", () => seen.push(button.getAttribute("formaction")));
    const event = new SubmitEvent("submit", { bubbles: true, cancelable: true, submitter: button });
    form.dispatchEvent(event);
    expect(seen).toEqual(["/search", "/go"]);
    // After all page handlers, while the browser reads them:
    expect(form.getAttribute("action")).toBe(`${location.origin}${prefix}/search`);
    expect(button.getAttribute("formaction")).toBe(`${location.origin}${prefix}/go`);
    vi.runAllTimers();
    expect(form.getAttribute("action")).toBe("/search");
    expect(button.getAttribute("formaction")).toBe("/go");
    // A submission the page cancelled is left alone.
    form.addEventListener("submit", (e) => e.preventDefault(), { once: true });
    form.dispatchEvent(new SubmitEvent("submit", { bubbles: true, cancelable: true }));
    expect(form.getAttribute("action")).toBe("/search");
    form.remove();
  } finally {
    vi.useRealTimers();
  }
});

test("root POST forms stay inside the preview when a handler stops propagation", () => {
  vi.useFakeTimers();
  try {
    const form = document.createElement("form");
    form.setAttribute("method", "post");
    form.setAttribute("action", "/submit");
    const wrapper = document.createElement("div");
    wrapper.appendChild(form);
    document.body.appendChild(wrapper);
    let seen;
    // The page's handler reads its own action, then stops propagation
    // without cancelling: the window bubble listener never runs.
    const stop = (e) => {
      seen = form.getAttribute("action");
      e.stopPropagation();
    };
    wrapper.addEventListener("submit", stop);
    form.dispatchEvent(new SubmitEvent("submit", { bubbles: true, cancelable: true }));
    expect(seen).toBe("/submit");
    expect(form.getAttribute("action")).toBe(`${location.origin}${prefix}/submit`);
    vi.runAllTimers();
    expect(form.getAttribute("action")).toBe("/submit");
    wrapper.removeEventListener("submit", stop);

    // stopImmediatePropagation on the form itself does the same.
    const immediate = (e) => e.stopImmediatePropagation();
    form.addEventListener("submit", immediate);
    form.dispatchEvent(new SubmitEvent("submit", { bubbles: true, cancelable: true }));
    expect(form.getAttribute("action")).toBe(`${location.origin}${prefix}/submit`);
    vi.runAllTimers();
    form.removeEventListener("submit", immediate);

    // Stopping and then cancelling leaves the page's action alone.
    const cancel = (e) => {
      e.stopPropagation();
      e.preventDefault();
      seen = form.getAttribute("action");
    };
    form.addEventListener("submit", cancel);
    form.dispatchEvent(new SubmitEvent("submit", { bubbles: true, cancelable: true }));
    expect(seen).toBe("/submit");
    expect(form.getAttribute("action")).toBe("/submit");
    form.removeEventListener("submit", cancel);
    wrapper.remove();
  } finally {
    vi.useRealTimers();
  }
});

test("root candidates of srcset move under the prefix", () => {
  const at = (p) => `${location.origin}${prefix}${p}`;
  const img = document.createElement("img");
  img.setAttribute("srcset", "/a.png 1x, /b.png 2x");
  expect(img.getAttribute("srcset")).toBe(`${at("/a.png")} 1x, ${at("/b.png")} 2x`);
  // Other origins, protocol-relative URLs and data: URLs (with their commas)
  // are left alone; descriptors and separators are kept.
  img.setAttribute("srcset", "data:image/png;base64,AA== 1x,//cdn.test/c.png 2x,/d.png, /e.png 3x");
  expect(img.getAttribute("srcset")).toBe(`data:image/png;base64,AA== 1x,//cdn.test/c.png 2x,${at("/d.png")}, ${at("/e.png")} 3x`);
  img.srcset = "/f.png 480w";
  expect(img.getAttribute("srcset")).toBe(`${at("/f.png")} 480w`);
  const div = document.createElement("div");
  div.innerHTML = '<picture><source srcset="/g.webp"><img srcset="/h.png 2x"></picture><link rel="preload" as="image" imagesrcset="/i.png 1x">';
  expect(div.querySelector("source").getAttribute("srcset")).toBe(at("/g.webp"));
  expect(div.querySelector("img").getAttribute("srcset")).toBe(`${at("/h.png")} 2x`);
  expect(div.querySelector("link").getAttribute("imagesrcset")).toBe(`${at("/i.png")} 1x`);
  // Already prefixed candidates are not prefixed twice (the test page's
  // origin is localhost:3000, the dev server's own address, so fix() makes
  // them absolute).
  img.setAttribute("srcset", `${prefix}/j.png 1x`);
  expect(img.getAttribute("srcset")).toBe(`${at("/j.png")} 1x`);
});

test("the intercept exposes its URL fix to the worker shim", () => {
  expect(window.__AGENTFLOW_DEV_SERVER__.fix("/w.js")).toBe(`${location.origin}${prefix}/w.js`);
});

test("root url() in CSS set from script moves under the prefix", () => {
  const moved = `url(${location.origin}${prefix}/bg.png)`;
  const el = document.createElement("div");
  el.setAttribute("style", "background-image: url(/bg.png)");
  expect(el.getAttribute("style")).toContain(moved);
  el.style.cssText = "background: url('/bg.png')";
  expect(el.style.cssText).toContain(`${prefix}/bg.png`);
  el.style.setProperty("background-image", 'url("/bg.png")');
  expect(el.style.getPropertyValue("background-image")).toContain(`${prefix}/bg.png`);
  // Protocol-relative and other origins are untouched.
  el.setAttribute("style", "background-image: url(//cdn.test/x.png)");
  expect(el.getAttribute("style")).toContain("url(//cdn.test/x.png)");
  const style = document.createElement("style");
  style.textContent = '@import "/theme.css"; .a { background: url(/bg.png) }';
  expect(style.textContent).toBe(`@import "${location.origin}${prefix}/theme.css"; .a { background: ${moved} }`);
  const loader = document.createElement("style");
  loader.appendChild(document.createTextNode(".b { background: url(/bg.png) }"));
  expect(loader.textContent).toBe(`.b { background: ${moved} }`);
  const holder = document.createElement("div");
  holder.innerHTML = '<style>.c{background:url(/bg.png)}</style><p style="background:url(/bg.png)"></p>';
  expect(holder.querySelector("style").textContent).toBe(`.c{background:${moved}}`);
  expect(holder.querySelector("p").getAttribute("style")).toContain(`${prefix}/bg.png`);
  // Text elsewhere is left alone.
  const p = document.createElement("p");
  p.textContent = "url(/bg.png)";
  expect(p.textContent).toBe("url(/bg.png)");
});

test("rules inserted into a stylesheet move root url() under the prefix", () => {
  const style = document.createElement("style");
  document.head.appendChild(style);
  style.sheet.insertRule(".d { background-image: url(/bg.png) }", 0);
  expect(style.sheet.cssRules[0].cssText).toContain(`${prefix}/bg.png`);
  style.remove();
});

test("root url() set through any style property, attribute node or typed OM moves under the prefix", () => {
  const moved = `${prefix}/bg.png`;
  const el = document.createElement("div");
  el.style.backgroundImage = "url(/bg.png)";
  expect(el.style.backgroundImage).toContain(moved);
  el.style["background-image"] = "url(/bg2.png)";
  expect(el.style.backgroundImage).toContain(`${prefix}/bg2.png`);
  el.style.listStyleImage = "url(/li.png)";
  expect(el.style.listStyleImage).toContain(`${prefix}/li.png`);
  el.style = "background: url(/st.png)";
  expect(el.getAttribute("style")).toContain(`${prefix}/st.png`);
  // Values without a root url() are untouched.
  el.style.color = "red";
  expect(el.style.color).toBe("red");
  el.setAttributeNS(null, "style", "background-image: url(/ns.png)");
  expect(el.getAttribute("style")).toContain(`${prefix}/ns.png`);
  el.attributes.style.value = "background-image: url(/attr.png)";
  expect(el.getAttribute("style")).toContain(`${prefix}/attr.png`);
  el.attributes.style.nodeValue = "background-image: url(/nv.png)";
  expect(el.getAttribute("style")).toContain(`${prefix}/nv.png`);
  el.attributes.style.textContent = "background-image: url(/tc.png)";
  expect(el.getAttribute("style")).toContain(`${prefix}/tc.png`);
  const attr = document.createAttribute("style");
  attr.value = "background-image: url(/detached.png)";
  expect(attr.value).toBe("background-image: url(/detached.png)");
  const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
  use.setAttributeNS("http://www.w3.org/1999/xlink", "xlink:href", "/sprite.svg#i");
  expect(use.getAttributeNS("http://www.w3.org/1999/xlink", "href")).toBe(`${location.origin}${prefix}/sprite.svg#i`);
});

test("typed OM style values move root url() under the prefix", () => {
  new StylePropertyMapStub().set("background-image", "url(/a.png)");
  new StylePropertyMapStub().append("mask-image", "url(/b.png)");
  CSSStyleValueStub.parse("background-image", "url(/c.png)");
  CSSStyleValueStub.parseAll("background-image", "url(//cdn.test/d.png)");
  expect(typedOM).toEqual([
    ["background-image", `url(${location.origin}${prefix}/a.png)`],
    ["mask-image", `url(${location.origin}${prefix}/b.png)`],
    ["background-image", `url(${location.origin}${prefix}/c.png)`],
    ["background-image", "url(//cdn.test/d.png)"],
  ]);
});

test("style text changed in place or appended as strings moves root url() under the prefix", () => {
  const moved = `url(${location.origin}${prefix}/bg.png)`;
  const style = document.createElement("style");
  style.append(".a { background: url(/bg.png) }");
  expect(style.textContent).toBe(`.a { background: ${moved} }`);
  style.replaceChildren(document.createTextNode(".b { background: url(/bg.png) }"));
  expect(style.textContent).toBe(`.b { background: ${moved} }`);
  style.firstChild.data = ".c { background: url(/bg.png) }";
  expect(style.textContent).toBe(`.c { background: ${moved} }`);
  style.firstChild.nodeValue = ".d { background: url(/bg.png) }";
  expect(style.textContent).toBe(`.d { background: ${moved} }`);
  style.prepend(".e { background: url(/bg.png) }");
  expect(style.firstChild.data).toBe(`.e { background: ${moved} }`);
  // Text outside <style> is left alone.
  const p = document.createElement("p");
  p.append("url(/bg.png)");
  p.firstChild.data = "url(/bg.png)";
  expect(p.textContent).toBe("url(/bg.png)");
});

test("root url() assigned to element.style or attached through an Attr node moves under the prefix", () => {
  const moved = `url(${location.origin}${prefix}/bg.png)`;
  const a = document.createElement("div");
  a.style = "background-image: url(/bg.png)";
  expect(a.getAttribute("style")).toContain(`${prefix}/bg.png`);
  const b = document.createElement("div");
  const attr = document.createAttribute("style");
  attr.value = "background: url(/bg.png)";
  b.setAttributeNode(attr);
  expect(b.getAttribute("style")).toBe(`background: ${moved}`);
  const c = document.createElement("div");
  const named = document.createAttribute("style");
  named.value = "background: url(/bg.png)";
  c.attributes.setNamedItem(named);
  expect(c.getAttribute("style")).toBe(`background: ${moved}`);
  const img = document.createElementNS("http://www.w3.org/2000/svg", "image");
  const xlink = document.createAttributeNS("http://www.w3.org/1999/xlink", "xlink:href");
  xlink.value = "/pic.png";
  img.setAttributeNodeNS(xlink);
  expect(img.getAttributeNS("http://www.w3.org/1999/xlink", "href")).toBe(`${location.origin}${prefix}/pic.png`);
});

describe("links that open a new window", () => {
  function link(attrs) {
    const a = document.createElement("a");
    for (const [k, v] of Object.entries(attrs)) a.setAttribute(k, v);
    a.textContent = "go";
    // tests/setup.js cancels every anchor click it finds with
    // closest("a[href]") so that jsdom never navigates; hide these anchors
    // from that lookup only, so cancellation stays up to the test.
    const closest = Element.prototype.closest;
    a.closest = function (selector) {
      return selector === "a[href]" ? null : closest.call(this, selector);
    };
    document.body.appendChild(a);
    return a;
  }
  // The href the browser reads: after every listener has run.
  function clickAndRead(a, init = {}, type = "click") {
    let read = null;
    const last = () => (read = a.getAttribute("href"));
    window.addEventListener(type, last);
    a.dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, button: 0, ...init }));
    window.removeEventListener(type, last);
    return read;
  }
  const at = (p) => `${location.origin}${prefix}${p}`;

  test("root and localhost hrefs move under the prefix and are put back", async () => {
    const a = link({ href: "/docs?q=1#x", target: "_blank" });
    expect(clickAndRead(a)).toBe(at("/docs?q=1#x"));
    // Page code reading the href later sees what it wrote.
    await new Promise((r) => setTimeout(r, 0));
    expect(a.getAttribute("href")).toBe("/docs?q=1#x");
    const local = link({ href: "http://localhost:3000/a", target: "named" });
    expect(clickAndRead(local)).toBe(at("/a"));
    a.remove();
    local.remove();
  });

  test("modifier and middle clicks count as new windows", () => {
    const a = link({ href: "/m" });
    expect(clickAndRead(a, { ctrlKey: true })).toBe(at("/m"));
    expect(clickAndRead(a, { metaKey: true })).toBe(at("/m"));
    expect(clickAndRead(a, { shiftKey: true })).toBe(at("/m"));
    expect(clickAndRead(a, { button: 1 }, "auxclick")).toBe(at("/m"));
    a.remove();
  });

  test("same-frame clicks, other origins, preview paths and cancelled clicks are left alone", () => {
    const self = link({ href: "/s" });
    expect(clickAndRead(self)).toBe("/s");
    const other = link({ href: "https://example.test/x", target: "_blank" });
    expect(clickAndRead(other)).toBe("https://example.test/x");
    const inside = link({ href: `${prefix}/in`, target: "_blank" });
    expect(clickAndRead(inside)).toBe(`${prefix}/in`);
    const family = link({ href: "/preview/t/", target: "_blank" });
    expect(clickAndRead(family)).toBe("/preview/t/");
    const cancelled = link({ href: "/c", target: "_blank" });
    cancelled.addEventListener("click", (e) => e.preventDefault());
    expect(clickAndRead(cancelled)).toBe("/c");
    for (const a of [self, other, inside, family, cancelled]) a.remove();
  });

  test("a page handler that stops propagation still gets the rewrite", () => {
    const a = link({ href: "/stop", target: "_blank" });
    let readByPage = null;
    a.addEventListener("click", (e) => {
      readByPage = a.getAttribute("href");
      e.stopPropagation();
    });
    a.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
    expect(readByPage).toBe("/stop");
    expect(a.getAttribute("href")).toBe(at("/stop"));
    // A later preventDefault puts it back.
    const b = link({ href: "/stop2", target: "_blank" });
    b.addEventListener("click", (e) => {
      e.stopPropagation();
      e.preventDefault();
    });
    b.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
    expect(b.getAttribute("href")).toBe("/stop2");
    a.remove();
    b.remove();
  });

  test("links inside shadow trees, open or closed, move under the prefix", () => {
    for (const mode of ["open", "closed"]) {
      const host = document.createElement("div");
      document.body.appendChild(host);
      const root = host.attachShadow({ mode });
      const a = document.createElement("a");
      a.setAttribute("href", `/shadow-${mode}`);
      a.setAttribute("target", "_blank");
      root.appendChild(a);
      let read = null;
      const last = () => (read = a.getAttribute("href"));
      window.addEventListener("click", last);
      a.dispatchEvent(new MouseEvent("click", { bubbles: true, composed: true, cancelable: true, button: 0 }));
      window.removeEventListener("click", last);
      expect(read).toBe(at(`/shadow-${mode}`));
      host.remove();
    }
  });

  test("links clicked while detached from the document move under the prefix", async () => {
    const a = document.createElement("a");
    a.setAttribute("href", "/detached");
    a.setAttribute("target", "_blank");
    const wrapper = document.createElement("div");
    wrapper.appendChild(a);
    let read = null;
    // Added during dispatch, so it runs after the shim's listener on the top.
    a.addEventListener("click", () => wrapper.addEventListener("click", () => (read = a.getAttribute("href")), { once: true }));
    a.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
    expect(read).toBe(at("/detached"));
    await new Promise((r) => setTimeout(r, 0));
    expect(a.getAttribute("href")).toBe("/detached");
    // click() on a detached element (tests/setup.js stubs the anchor one).
    const stub = Object.getOwnPropertyDescriptor(HTMLAnchorElement.prototype, "click");
    delete HTMLAnchorElement.prototype.click;
    try {
      const b = document.createElement("a");
      b.setAttribute("href", "/detached-click");
      b.setAttribute("target", "_blank");
      const box = document.createElement("div");
      box.appendChild(b);
      let seen = null;
      // Added during dispatch, so it runs after the shim's listener on the top.
      b.addEventListener("click", () => box.addEventListener("click", () => (seen = b.getAttribute("href")), { once: true }));
      b.click();
      expect(seen).toBe(at("/detached-click"));
    } finally {
      if (stub) Object.defineProperty(HTMLAnchorElement.prototype, "click", stub);
    }
  });

  test("window.open moves root and localhost addresses under the prefix", () => {
    window.open("/w?x=1", "_blank");
    window.open("http://localhost:3000/l");
    window.open("https://example.test/e");
    expect(opened.mock.calls.map((c) => c[0])).toEqual([at("/w?x=1"), at("/l"), "https://example.test/e"]);
    expect(opened.mock.calls[0][1]).toBe("_blank");
  });
});
