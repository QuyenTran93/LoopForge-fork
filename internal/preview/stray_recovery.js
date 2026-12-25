(function () {
  // A sandboxed preview page (opaque origin) navigated its frame to a root
  // path of the platform, e.g. location.href = "/login". Such navigations
  // carry no Referer and cannot be intercepted by the page, so the gateway
  // cannot tell which preview they belong to. This page runs with the
  // platform origin inside the panel's frame: it takes the preview address
  // from the frame element and sends the frame to the same path under that
  // preview's prefix. It never requests the root path itself: that request
  // would carry the viewer's session to a platform route. Frames showing a
  // workspace file (/devpreview/<run>/file/...) have no root to map to, and
  // anything that would not stay under the prefix is refused.
  var here = location;
  var frame = null;
  try {
    frame = window.frameElement;
  } catch (e) {}
  var shapes = [
    // Build preview, optionally one site of a multi-repository preview.
    /^\/preview\/[A-Za-z0-9_-]+(?:\/_loopforge-sites\/[1-9][0-9]*(?=\/))?(?=\/)/,
    // Dev server, with or without a path token.
    /^\/devpreview\/(?!\.{1,2}[~/])[A-Za-z0-9_.-]+(?:~[A-Za-z0-9_.-]+)?\/[1-9][0-9]{0,4}(?=\/)/,
  ];
  var target = null;
  if (frame) {
    var candidates = [frame.getAttribute("src"), frame.getAttribute("data-session-url")];
    for (var i = 0; i < candidates.length && !target; i++) {
      try {
        var u = candidates[i] ? new URL(candidates[i], here.href) : null;
        if (!u || u.origin !== here.origin) continue;
        for (var j = 0; j < shapes.length && !target; j++) {
          var m = shapes[j].exec(u.pathname);
          if (!m) continue;
          var prefix = m[0];
          var to = new URL(prefix + here.pathname + here.search + here.hash, here.href);
          if (to.origin === here.origin && to.pathname.indexOf(prefix + "/") === 0) target = to;
        }
      } catch (e) {}
    }
  }
  if (!target) {
    var note = document.getElementById("af-stray");
    if (note) note.hidden = false;
    return;
  }
  location.replace(target.href);
})();
