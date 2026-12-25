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
