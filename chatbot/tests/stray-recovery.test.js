// The stray-frame recovery page (internal/preview/stray_recovery.js) runs on
// the platform origin with the viewer's session. It must send the frame
// under the preview's prefix and never request the platform path itself.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { expect, test } from "vitest";

const source = readFileSync(resolve(__dirname, "../../internal/preview/stray_recovery.js"), "utf8");
const origin = "https://platform.test";

function recover(here, attrs) {
  const loc = new URL(here, origin);
  const replaced = [];
  const fakeLocation = {
    href: loc.href,
    origin: loc.origin,
    pathname: loc.pathname,
    search: loc.search,
    hash: loc.hash,
    replace: (u) => replaced.push(u),
  };
  const frameElement = attrs ? { getAttribute: (name) => attrs[name] ?? null } : null;
  const note = { hidden: true };
  const doc = { getElementById: (id) => (id === "af-stray" ? note : null) };
  const historyCalls = [];
  const hist = { replaceState: (...a) => historyCalls.push(a) };
  new Function("window", "location", "document", "history", source)({ frameElement }, fakeLocation, doc, hist);
  return { replaced, noteShown: !note.hidden, historyCalls };
}

test("dev server and build preview frames go under their prefix", () => {
  expect(recover("/login?next=%2F#top", { src: "/devpreview/run-1~tok/3000/app/" }).replaced).toEqual([
    `${origin}/devpreview/run-1~tok/3000/login?next=%2F#top`,
  ]);
  expect(recover("/login", { src: "/preview/abc_DEF-1/index.html" }).replaced).toEqual([`${origin}/preview/abc_DEF-1/login`]);
  expect(recover("/x", { "data-session-url": "/preview/tok/_loopforge-sites/2/a" }).replaced).toEqual([
    `${origin}/preview/tok/_loopforge-sites/2/x`,
  ]);
});

test("workspace files and unknown frames never replay the platform path", () => {
  for (const attrs of [
    null,
    { src: "/devpreview/run-1/file/tmp/evil.html" },
    { src: "/devpreview/run-1~tok/file/evil.html", "data-session-url": "/devpreview/run-1/file/x" },
    { src: "/devpreview/../3000/x" },
    { src: "/devpreview/run-1/0/x" },
    { src: "https://other.test/preview/tok/x" },
    { src: "/api/platform/admins" },
  ]) {
    const r = recover("/api/platform/admins", attrs);
    expect(r.replaced).toEqual([]);
    expect(r.historyCalls).toEqual([]);
    expect(r.noteShown).toBe(true);
  }
});

test("paths that would climb out of the prefix are refused", () => {
  const r = recover("/%2e%2e/%2e%2e/api/platform/admins", { src: "/preview/tok/x" });
  for (const u of r.replaced) expect(new URL(u).pathname.startsWith("/preview/tok/")).toBe(true);
});
