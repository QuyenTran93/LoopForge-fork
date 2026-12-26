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
  if (fix) window.__AGENTFLOW_DEV_SERVER__ = { fix, prefix: "/devpreview/r~t/3000", port: 3000 };
  const created = [];
  window.Worker = function (url, options) {
    created.push({ url: String(url), options });
  };
  window.SharedWorker = function SharedWorker(url) {
    created.push({ url: String(url), shared: true });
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

// Runs a bootstrap in a fake worker scope; import() is replaced by load.
// onmessage is an accessor on its prototype, or (as in browsers, which put
// the attributes of the [Global] worker scope on the instance) its own.
function runBootstrap(code, load, { ownOnmessage = false } = {}) {
  const listeners = [];
  let handler = null;
  const proto = {};
  Object.defineProperty(proto, "onmessage", {
    configurable: true,
    get: () => handler,
    set(fn) {
      if (handler) listeners.splice(listeners.indexOf(handler), 1);
      handler = fn;
      if (fn) listeners.push(fn);
    },
  });
  const scope = Object.assign(Object.create(proto), {
    importScripts: vi.fn(),
    fetch: vi.fn(),
    addEventListener: (type, fn) => listeners.push(fn),
    removeEventListener: (type, fn) => listeners.splice(listeners.indexOf(fn), 1),
    dispatchEvent(event) {
      for (const fn of [...listeners]) {
        fn.call(scope, event);
        if (event.__stopped) break;
      }
    },
  });
  function post(data) {
    const event = new MessageEvent("message", { data });
    event.stopImmediatePropagation = () => {
      event.__stopped = true;
    };
    scope.dispatchEvent(event);
  }
  if (ownOnmessage) Object.defineProperty(scope, "onmessage", Object.getOwnPropertyDescriptor(proto, "onmessage"));
  const original = {
    fetch: scope.fetch,
    importScripts: scope.importScripts,
    addEventListener: scope.addEventListener,
    onmessage: Object.getOwnPropertyDescriptor(scope, "onmessage"),
  };
  new Function("self", "__load", "XMLHttpRequest", "importScripts", code.replace(/import\(/g, "__load("))(
    scope,
    load,
    undefined,
    (...urls) => scope.importScripts(...urls),
  );
  return { scope, post, listeners, original };
}

test("a module worker gets the messages posted before its module loaded", async () => {
  load();
  new window.Worker("/preview/t/m.js", { type: "module" });
  const code = await blobs[0].text();
  let resolveModule;
  const { scope, post } = runBootstrap(code, () => new Promise((r) => (resolveModule = r)));
  post("early-1");
  post("early-2");
  const got = [];
  // The module registers its listener when it runs.
  scope.addEventListener("message", (e) => got.push(e.data));
  resolveModule();
  await Promise.resolve();
  await Promise.resolve();
  // Held messages are dispatched one per task, like real ones.
  expect(got).toEqual(["early-1"]);
  // A message that arrives while the queue drains keeps its place.
  post("mid");
  await new Promise((r) => setTimeout(r, 5));
  expect(got).toEqual(["early-1", "early-2", "mid"]);
  post("late");
  expect(got).toEqual(["early-1", "early-2", "mid", "late"]);
});

test("a module worker awaiting its first message still gets the next queued one", async () => {
  load();
  new window.Worker("/preview/t/m.js", { type: "module" });
  const code = await blobs[0].text();
  const { scope, post } = runBootstrap(code, () => new Promise(() => {}));
  post("first");
  post("second");
  // const first = await new Promise((r) => addEventListener("message", r, { once: true }));
  // addEventListener("message", (e) => got.push(e.data));
  const first = await new Promise((resolve) => {
    const once = (e) => {
      scope.removeEventListener("message", once);
      resolve(e);
    };
    scope.addEventListener("message", once);
  });
  const got = [];
  scope.addEventListener("message", (e) => got.push(e.data));
  expect(first.data).toBe("first");
  await new Promise((r) => setTimeout(r, 5));
  expect(got).toEqual(["second"]);
  post("third");
  expect(got).toEqual(["second", "third"]);
});

test("worker requests of a dev server preview keep root paths under the prefix", async () => {
  load({ fix: (u) => (u === "/w.js" ? `${location.origin}/devpreview/r~t/3000/w.js` : u) });
  new window.Worker("/w.js");
  const { scope, original } = runBootstrap(await blobs[0].text(), () => Promise.resolve());
  const fetched = original.fetch;
  expect(original.importScripts).toHaveBeenCalledWith(`${location.origin}/devpreview/r~t/3000/w.js`);
  scope.fetch("/api/x");
  scope.fetch("http://localhost:3000/api/y?q=1");
  scope.fetch("rel.json");
  scope.fetch("https://other.test/z");
  expect(fetched.mock.calls.map((c) => c[0])).toEqual([
    `${location.origin}/devpreview/r~t/3000/api/x`,
    `${location.origin}/devpreview/r~t/3000/api/y?q=1`,
    `${location.origin}/devpreview/r~t/3000/rel.json`,
    "https://other.test/z",
  ]);
});

test("SharedWorker is not wrapped: browsers refuse it in an opaque origin", () => {
  const created = load();
  new window.SharedWorker("/preview/t/s.js");
  expect(created).toEqual([{ url: "/preview/t/s.js", shared: true }]);
});

test("a module worker whose top-level await waits for a message gets it", async () => {
  load();
  new window.Worker("/preview/t/m.js", { type: "module" });
  const code = await blobs[0].text();
  // import() does not resolve until the module's top-level await does.
  const { scope, post, original } = runBootstrap(code, () => new Promise(() => {}));
  post("hello");
  const got = [];
  await new Promise((resolve) => {
    scope.addEventListener("message", (e) => {
      got.push(e.data);
      resolve();
    });
  });
  expect(got).toEqual(["hello"]);
  // The bootstrap gets out of the way once it has handed the queue over.
  expect(scope.addEventListener).toBe(original.addEventListener);
  post("next");
  expect(got).toEqual(["hello", "next"]);
});

test("a module worker that sets onmessage gets the early messages", async () => {
  load();
  new window.Worker("/preview/t/m.js", { type: "module" });
  const code = await blobs[0].text();
  const { scope, post } = runBootstrap(code, () => new Promise(() => {}));
  post("a");
  post("b");
  const got = [];
  scope.onmessage = (e) => got.push(e.data);
  expect(got).toEqual([]);
  await new Promise((r) => setTimeout(r, 5));
  expect(got).toEqual(["a", "b"]);
  expect(Object.prototype.hasOwnProperty.call(scope, "onmessage")).toBe(false);
  post("c");
  expect(got).toEqual(["a", "b", "c"]);
});

test("a module worker awaiting onmessage on the worker scope itself gets the early message", async () => {
  load();
  new window.Worker("/preview/t/m.js", { type: "module" });
  const code = await blobs[0].text();
  // const first = await new Promise((r) => { onmessage = r; }): import()
  // cannot resolve before a message arrives.
  const { scope, post, original } = runBootstrap(code, () => new Promise(() => {}), { ownOnmessage: true });
  post("hello");
  const first = await new Promise((resolve) => {
    scope.onmessage = resolve;
  });
  expect(first.data).toBe("hello");
  // The scope's own accessor is put back, not deleted.
  expect(Object.getOwnPropertyDescriptor(scope, "onmessage")).toEqual(original.onmessage);
  const got = [];
  scope.onmessage = (e) => got.push(e.data);
  post("next");
  expect(got).toEqual(["next"]);
});

test("held module worker messages are replayed without waiting on timers", async () => {
  load();
  new window.Worker("/preview/t/m.js", { type: "module" });
  const code = await blobs[0].text();
  // Nested timers are clamped to 4ms, and far more in a hidden tab; the
  // replay must not depend on them to keep up with a page that keeps posting.
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  try {
    const { scope, post } = runBootstrap(code, () => new Promise(() => {}));
    for (let i = 0; i < 20; i++) post(i);
    const got = [];
    scope.addEventListener("message", (e) => got.push(e.data));
    const tick = () => new Promise((r) => setImmediate(r));
    for (let i = 0; i < 100 && got.length < 21; i++) {
      if (i === 5) post("mid");
      await tick();
    }
    expect(vi.getTimerCount()).toBe(0);
    expect(got).toEqual([...Array.from({ length: 20 }, (_, i) => i), "mid"]);
    post("late");
    expect(got.at(-1)).toBe("late");
  } finally {
    vi.useRealTimers();
  }
});
