// Dock Analytics (ADR 0037). Cookieless: nothing is stored in the browser.
// Page views, single-page app route changes, outbound link clicks and
// dock.track(name, props). Served by Dock at /_dock/a/s.js with the site's
// settings as c, and with ev.js in place of the ev marker when the site
// collects errors and Web Vitals. A site that records sessions has c.r,
// the percent of page loads to record (c.m: mask all text); those load
// the recorder, /_dock/a/r.js.
//
// Consent (ADR 0085): c.c is what waits for dock.consent(true), 1 replay
// and 2 everything; without it everything runs at load. The page gives
// consent with dock.consent(true), before this script loads with
// window.dock = { consent: true }, or with data-consent="granted" on the
// script tag; dock.consent(false) withdraws it and stops the recorder.
//
// Dock's Caddy adds the tag to pages itself, marked data-dock-auto (ADR
// 0106). That tag takes itself out of the page, so a framework hydrating
// the whole document never meets it, and gives way to a tag the page has
// of its own, whose data-consent counts.
(function (c) {
  var w = window, d = document, l = location, n = navigator, last = "", first = true, rec, pre = w.dock && w.dock.consent;
  var tag = d.currentScript;
  if (tag && tag.hasAttribute("data-dock-auto")) {
    tag.remove();
    if (d.querySelector('script[src*="/_dock/a/s.js"]:not([data-dock-auto])')) return;
  }
  if (w.dock && w.dock.track) return;
  var ok = pre === true || (tag && tag.getAttribute("data-consent") === "granted") || (!c.c && pre !== false);
  var sampled = c.r && w.CompressionStream && Math.random() * 100 < c.r;
  function send(k, x) {
    if (c.c > 1 && !ok) return;
    var e = { k: k, u: l.href, w: screen.width, h: screen.height, l: n.language }, i;
    var a = automated();
    if (a) e.a = a;
    for (i in x) e[i] = x[i];
    if (k === 1 && first) {
      e.r = d.referrer;
      // The wait for the page's first byte, for the map's Servers layer;
      // a prerendered page counts from when it was shown.
      var t = w.performance && performance.getEntriesByType && performance.getEntriesByType("navigation")[0];
      if (t && t.responseStart - (t.activationStart || 0) > 0) e.f = Math.round(t.responseStart - (t.activationStart || 0));
      // The ingest counts a page view only after a page request it saw
      // from this address; one from the browser's cache, a service worker
      // or a prefetch (perhaps through another address) says so.
      if (t && (t.transferSize === 0 || t.workerStart > 0 || t.deliveryType)) e.c = 1;
      first = false;
    }
    if (k === 1 && !eng && !held) held = [];
    if (held) held.push(e);
    else post(e);
  }
  // A page view waits for the visitor, for the ingest's bot check: until
  // they press, type, touch or move the pointer, or the page has been
  // visible for 5 s, it is held with every beacon after it, and sent when
  // the page is hidden. g says whether the visitor engaged by then.
  var held, eng = 0, wait;
  function post(e) {
    if (!eng && gl) e.a |= 32;
    e.g = eng;
    var b = JSON.stringify(e);
    if (!(n.sendBeacon && n.sendBeacon("/_dock/a/e", b))) {
      fetch("/_dock/a/e", { method: "POST", body: b, keepalive: true }).catch(function () {});
    }
  }
  function release() {
    var h = held;
    held = 0;
    if (h) {
      if (!eng) soft();
      h.forEach(post);
    }
  }
  function engage(ev) {
    if (eng || (ev && !ev.isTrusted)) return;
    clearTimeout(wait);
    eng = 1;
    release();
  }
  function shown() {
    clearTimeout(wait);
    if (d.visibilityState !== "visible") release();
    else if (!eng) wait = setTimeout(engage, 5000);
  }
  "pointerdown pointermove keydown touchstart wheel".split(" ").forEach(function (t) {
    w.addEventListener(t, engage, true);
  });
  d.addEventListener("visibilitychange", shown);
  w.addEventListener("pagehide", release);
  shown();
  function page() {
    if (l.href === last) return;
    last = l.href;
    send(1);
  }
  var push = history.pushState;
  history.pushState = function () {
    push.apply(this, arguments);
    page();
  };
  w.addEventListener("popstate", page);
  d.addEventListener("click", function (ev) {
    var a = ev.target && ev.target.closest && ev.target.closest("a[href]");
    if (a && a.host && a.host !== l.host) send(3, { n: a.href });
  }, true);
  // automated is what the page sees of automation, for the ingest's bot
  // check (ADR 0116): 1 navigator.webdriver, 2 a test driver's globals,
  // 4 no outer window (headless; a prerendered page has none yet either),
  // 8 no window.chrome, 16 no plugins, 64 no languages, 128 no
  // navigator.userAgentData in a secure context, the only one Chrome gives
  // it to (the ingest weighs 8, 16 and 128 only for the browsers that have
  // them).
  function automated() {
    return (n.webdriver ? 1 : 0) |
      (w.callPhantom || w._phantom || w.__nightmare || w.domAutomation || w.domAutomationController ||
        w._Selenium_IDE_Recorder || w.__selenium_unwrapped || w.__webdriver_evaluate || w.__driver_evaluate ||
        w.Cypress || w.__playwright__binding__ ? 2 : 0) |
      (!w.outerWidth && !w.outerHeight && !d.prerendering && d.visibilityState != "prerender" ? 4 : 0) |
      (w.chrome ? 0 : 8) | (n.plugins && !n.plugins.length ? 16 : 0) |
      (n.languages && !n.languages.length ? 64 : 0) | (n.userAgentData || !w.isSecureContext ? 0 : 128);
  }
  // soft is 32 when WebGL renders in software (SwiftShader, llvmpipe), as
  // headless Chrome on a server does. A context takes milliseconds to
  // make, so only a page view the visitor never engaged with asks, once,
  // as the page is hidden; every beacon until the visitor engages carries
  // the answer.
  var gl;
  function soft() {
    if (gl == null) {
      gl = 0;
      try {
        var x = d.createElement("canvas").getContext("webgl");
        x.getExtension("WEBGL_debug_renderer_info");
        // UNMASKED_RENDERER_WEBGL
        if (/swiftshader|llvmpipe/i.test(x.getParameter(37446))) gl = 32;
        x.getExtension("WEBGL_lose_context").loseContext();
      } catch (_) {}
    }
    return gl;
  }
  // record loads the recorder on a sampled page load once there is
  // consent; an automated page records nothing, as the ingest keeps
  // nothing of it.
  function record() {
    if (!sampled || !ok || rec || automated() & 3) return;
    rec = w.dock.r = { m: c.m };
    var r = d.createElement("script");
    r.src = "/_dock/a/r.js";
    r.async = true;
    (d.head || d.documentElement).appendChild(r);
  }
  w.dock = {
    track: function (name, props) { send(2, { n: String(name), p: props }); },
    consent: function (yes) {
      var was = ok;
      ok = !!yes;
      // Withdrawn consent drops a page view still held for the visitor.
      if (!ok && c.c > 1) held = held && [];
      if (!ok && rec) {
        rec.off = 1;
        if (rec.stop) rec.stop();
      }
      if (ok && !was && c.c > 1) {
        last = "";
        page();
      }
      record();
    },
  };
  /*ev*/
  record();
  // A page still streaming waits until it is all there, so the proxy has
  // logged its request before the page view arrives.
  if (d.visibilityState === "prerender") d.addEventListener("visibilitychange", page, { once: true });
  else if (d.readyState === "loading") d.addEventListener("DOMContentLoaded", page);
  else page();
})(/*c*/{});
