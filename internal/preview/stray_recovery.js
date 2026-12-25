(function () {
  // A sandboxed preview page (opaque origin) navigated its frame to a root
  // path of the platform, e.g. location.href = "/login". Such navigations
  // carry no Referer and cannot be intercepted by the page, so the gateway
  // cannot tell which preview they belong to. This page runs with the
  // platform origin inside the panel's frame: it takes the preview address
  // from the frame element, puts it in its own address so the next request
  // names it as Referer, and repeats the navigation same-origin. The
  // gateway's Referer rule then moves it under the preview prefix.
  var here = location.href;
  var frame = null;
  try {
    frame = window.frameElement;
  } catch (e) {}
  var from = null;
  if (frame) {
    var candidates = [frame.getAttribute("src"), frame.getAttribute("data-session-url")];
    for (var i = 0; i < candidates.length && !from; i++) {
      try {
        var u = candidates[i] ? new URL(candidates[i], here) : null;
        if (u && u.origin === location.origin && /^\/(dev)?preview\/[^/]+\//.test(u.pathname)) from = u;
      } catch (e) {}
    }
  }
  if (!from) {
    var note = document.getElementById("af-stray");
    if (note) note.hidden = false;
    return;
  }
  history.replaceState(null, "", from.pathname + from.search);
  location.replace(here);
})();
