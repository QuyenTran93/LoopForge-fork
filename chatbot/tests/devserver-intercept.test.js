// The dev server intercept script (internal/preview/devserver_intercept.js)
// runs in a page sandboxed into an opaque origin: credentialed requests to
// the preview would fail CORS, and root paths in markup inserted from script
// would leave the preview, since such pages send no Referer.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { beforeAll, expect, test, vi } from "vitest";

const source = readFileSync(resolve(__dirname, "../../internal/preview/devserver_intercept.js"), "utf8");
const prefix = "/devpreview/run-i/3000";
let fetched;

beforeAll(() => {
  history.replaceState(null, "", `${prefix}/app/`);
  fetched = vi.fn(async () => new Response("ok"));
  window.fetch = fetched;
  delete window.__AGENTFLOW_DEV_SERVER__;
  (0, eval)(
    source
      .replace("__AF_PREFIX__", JSON.stringify(prefix))
      .replace("__AF_PORT__", "3000")
      .replace("__AF_COOKIE__", JSON.stringify("af_devpreview_run-i_3000_")),
  );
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
