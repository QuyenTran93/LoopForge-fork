// Run previews (/preview/<token>/) get the history shim
// (internal/preview/history_shim.js) but not the dev server intercept. A new
// window opened from the sandboxed page sends no Referer, so a root path in
// it would load the platform page at that path instead of the preview's.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { beforeAll, expect, test, vi } from "vitest";

const source = readFileSync(resolve(__dirname, "../../internal/preview/history_shim.js"), "utf8");
const prefix = "/preview/tok-1";
const opened = vi.fn(() => null);
const at = (p) => `${location.origin}${prefix}${p}`;

beforeAll(() => {
  history.replaceState(null, "", `${prefix}/index.html`);
  const base = document.createElement("base");
  base.setAttribute("href", `${prefix}/`);
  document.head.appendChild(base);
  window.open = opened;
  delete window.__AGENTFLOW_DEV_SERVER__;
  (0, eval)(source.replace("__AF_PREFIX__", JSON.stringify(prefix)).replace("__AF_ROUTED__", "false"));
});

function link(attrs, parent = document.body) {
  const a = document.createElement("a");
  for (const [k, v] of Object.entries(attrs)) a.setAttribute(k, v);
  // tests/setup.js cancels anchor clicks it finds with closest("a[href]").
  const closest = Element.prototype.closest;
  a.closest = function (selector) {
    return selector === "a[href]" ? null : closest.call(this, selector);
  };
  parent.appendChild(a);
  return a;
}

function clickAndRead(a, init = {}, type = "click") {
  let read = null;
  const last = () => (read = a.getAttribute("href"));
  window.addEventListener(type, last);
  a.dispatchEvent(new MouseEvent(type, { bubbles: true, composed: true, cancelable: true, button: 0, ...init }));
  window.removeEventListener(type, last);
  return read;
}

test("new-tab root links move under the preview and are put back", async () => {
  const a = link({ href: "/about?x=1#h", target: "_blank" });
  expect(clickAndRead(a)).toBe(at("/about?x=1#h"));
  await new Promise((r) => setTimeout(r, 0));
  expect(a.getAttribute("href")).toBe("/about?x=1#h");
  expect(clickAndRead(link({ href: "/m" }), { ctrlKey: true })).toBe(at("/m"));
  expect(clickAndRead(link({ href: "/mid" }), { button: 1 }, "auxclick")).toBe(at("/mid"));
});

test("relative, preview, other-origin and same-frame links are left alone", () => {
  expect(clickAndRead(link({ href: "page.html", target: "_blank" }))).toBe("page.html");
  expect(clickAndRead(link({ href: "/preview/other/", target: "_blank" }))).toBe("/preview/other/");
  expect(clickAndRead(link({ href: `${prefix}/in`, target: "_blank" }))).toBe(`${prefix}/in`);
  expect(clickAndRead(link({ href: "https://example.test/x", target: "_blank" }))).toBe("https://example.test/x");
});

test("window.open moves root paths under the preview", () => {
  window.open("/report", "_blank");
  window.open("rel.html");
  window.open("https://example.test/e");
  expect(opened.mock.calls.map((c) => c[0])).toEqual([at("/report"), "rel.html", "https://example.test/e"]);
});

test("links in a closed shadow root move under the preview", () => {
  const host = document.createElement("div");
  document.body.appendChild(host);
  const root = host.attachShadow({ mode: "closed" });
  const a = link({ href: "/in-shadow", target: "_blank" }, root);
  expect(clickAndRead(a)).toBe(at("/in-shadow"));
});
