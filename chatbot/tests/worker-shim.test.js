// The worker shim (internal/preview/worker_shim.js) starts workers of a page
// sandboxed into an opaque origin from a blob: bootstrap that loads the real
// script, since the browser refuses a worker script from another origin.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { afterEach, expect, test, vi } from "vitest";

const source = readFileSync(resolve(__dirname, "../../internal/preview/worker_shim.js"), "utf8");
const blobs = [];

function load({ origin = "null", fix } = {}) {
  delete window.__AGENTFLOW_WORKER_SHIM__;
  delete window.__AGENTFLOW_DEV_SERVER__;
  if (fix) window.__AGENTFLOW_DEV_SERVER__ = { fix };
  const created = [];
  window.Worker = function (url, options) {
    created.push({ url: String(url), options });
  };
  Object.defineProperty(window, "origin", { configurable: true, value: origin });
  // jsdom's Blob cannot be read back; keep the parts.
  window.Blob = function (parts, options) {
    this.parts = parts;
    this.type = options && options.type;
  };
  window.Blob.prototype.text = function () {
    return Promise.resolve(this.parts.join(""));
  };
  URL.createObjectURL = vi.fn((blob) => {
    blobs.push(blob);
    return `blob:test/${blobs.length}`;
  });
  (0, eval)(source);
  return created;
}

afterEach(() => {
  blobs.length = 0;
});

test("an opaque page starts workers from a blob bootstrap", async () => {
  const created = load();
  new window.Worker("/preview/t/worker.js");
  new window.Worker(new URL("/preview/t/m.js", location.href), { type: "module", name: "m" });
  expect(created.map((c) => c.url)).toEqual(["blob:test/1", "blob:test/2"]);
  // Browsers refuse blob: module workers in an opaque origin; the module
  // bootstrap is a classic worker that import()s the script.
  expect(created[1].options).toEqual({ name: "m" });
  expect(blobs[0].type).toBe("text/javascript");
  const classic = await blobs[0].text();
  expect(classic).toContain(`importScripts(${JSON.stringify(`${location.origin}/preview/t/worker.js`)});`);
  const module = await blobs[1].text();
  expect(module).toContain(`import(${JSON.stringify(`${location.origin}/preview/t/m.js`)})`);
  // Relative URLs inside the worker resolve against the script, not blob:.
  expect(classic).toContain("new URL(String(u instanceof URL?u.href:u),b)");
});

test("dev server pages move root worker scripts under the prefix", async () => {
  const created = load({ fix: (u) => (u === "/w.js" ? `${location.origin}/devpreview/r~t/3000/w.js` : u) });
  new window.Worker("/w.js");
  expect(created[0].url).toBe("blob:test/1");
  expect(await blobs[0].text()).toContain(JSON.stringify(`${location.origin}/devpreview/r~t/3000/w.js`));
});

test("pages that kept their origin and non-http scripts are left alone", () => {
  let created = load({ origin: location.origin });
  new window.Worker("/w.js");
  expect(created[0].url).toBe("/w.js");
  created = load();
  new window.Worker("data:text/javascript,1");
  expect(created[0].url).toBe("data:text/javascript,1");
});
