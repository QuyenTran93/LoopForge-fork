// Messages from the bridge of a sandboxed preview frame
// (internal/preview/preview_bridge.js). The frame runs workspace code, so a
// message is untrusted input: bridgeMessage keeps only the known types and
// fields, as capped strings and finite numbers, and returns null otherwise.

const cap = (value, limit) => {
  if (typeof value !== "string") return "";
  return value.length > limit ? `${value.slice(0, limit)}…` : value;
};

const finite = (value) => typeof value === "number" && Number.isFinite(value);

function rect(value) {
  if (!value || typeof value !== "object") return null;
  const { x, y, width, height } = value;
  if (![x, y, width, height].every(finite) || width < 0 || height < 0) return null;
  return { x, y, width, height };
}

function size(value) {
  if (!value || typeof value !== "object" || !finite(value.width) || !finite(value.height)) return null;
  return { width: value.width, height: value.height };
}

function styles(value) {
  const out = {};
  if (!value || typeof value !== "object") return out;
  let count = 0;
  for (const [key, style] of Object.entries(value)) {
    if (count >= 40) break;
    if (!/^[a-z-]{1,40}$/.test(key) || typeof style !== "string") continue;
    out[key] = cap(style, 200);
    count += 1;
  }
  return out;
}

function element(value) {
  if (!value || typeof value !== "object") return null;
  const tag = typeof value.tag === "string" && /^[a-z][a-z0-9-]{0,39}$/i.test(value.tag) ? value.tag.toLowerCase() : "";
  if (!tag) return null;
  const out = {
    title: cap(value.title, 120),
    selector: cap(value.selector, 500),
    tag,
    text: cap(value.text, 200),
    html: cap(value.html, 3000),
    styles: styles(value.styles),
  };
  const box = rect(value.rect);
  if (box) out.rect = box;
  const viewport = size(value.viewport);
  if (viewport) out.viewport = viewport;
  return out;
}

// previewPath accepts a path the bridge reported for the page: absolute,
// bounded, and without dot segments, so that joined to the preview prefix it
// cannot resolve outside it.
export function previewPath(value) {
  if (typeof value !== "string" || value.length > 2048 || value[0] !== "/" || value[1] === "/") return null;
  if (/[\\\u0000-\u001f\u007f]/.test(value)) return null;
  const pathname = value.split(/[?#]/, 1)[0];
  let decoded;
  try {
    decoded = decodeURIComponent(pathname);
  } catch {
    return null;
  }
  for (const part of [pathname, decoded]) {
    if (part.split("/").some((segment) => segment === "." || segment === "..")) return null;
    if (part.includes("\\")) return null;
  }
  return value;
}

export function bridgeMessage(data) {
  if (!data || typeof data !== "object" || data.__afDevPreview !== 1) return null;
  switch (data.type) {
    case "ready":
    case "pickEnd":
      return { type: data.type };
    case "location": {
      const path = previewPath(data.path);
      return path == null ? null : { type: "location", path };
    }
    case "hover": {
      if (data.box == null) return { type: "hover", box: null, label: "" };
      const box = rect(data.box);
      return box ? { type: "hover", box, label: cap(data.label, 200) } : null;
    }
    case "box": {
      const box = rect(data.box);
      return box ? { type: "box", box } : null;
    }
    case "picked": {
      const box = rect(data.box);
      const picked = element(data.element);
      return box && picked ? { type: "picked", box, label: cap(data.label, 200), element: picked } : null;
    }
    default:
      return null;
  }
}
