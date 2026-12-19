// The dashboard's one script. The camera picture on the left stays alive
// while the rest of the page is replaced: page changes, button presses and
// status updates fetch the new page and swap in its two changing parts.
// Without this script every link and form still works, with full reloads
// and no picture.
(function () {
  "use strict";
  var doc = document;
  var cam = doc.getElementById("cam");
  var video = doc.getElementById("video");
  var empty = doc.getElementById("preview-empty");
  if (!cam || !video || !doc.getElementById("view") || !doc.getElementById("controls")) { return; }
  doc.documentElement.classList.add("js");

  function part(id) { return doc.getElementById(id); }
  var busy = 0;
  var recording = false;

  // ---- Swapping the changing parts -------------------------------------

  function focusKey(el) {
    if (!el || !el.form || !el.name) { return null; }
    return { action: el.form.getAttribute("action"), name: el.name, value: el.value, type: el.type };
  }

  function refocus(key) {
    if (!key) { return; }
    var list = doc.querySelectorAll('form[action="' + key.action + '"] [name="' + key.name + '"]');
    for (var i = 0; i < list.length; i++) {
      var el = list[i];
      // A toggle changes its value (on to off), so the same name is enough for one-button forms.
      if (el.type === key.type && (el.value === key.value || list.length === 1 || key.type === "range") && !el.disabled) { el.focus(); return; }
    }
  }

  function swap(html, what) {
    var next = new DOMParser().parseFromString(html, "text/html");
    var key = focusKey(doc.activeElement);
    var held = doc.activeElement;
    var dragging = held && what.gentle && (held.type === "range" || (held.type === "text" && held.closest("#controls")) || held.matches("[data-quality]"));
    var nv = next.getElementById("view");
    var nc = next.getElementById("controls");
    if (!nv || !nc) { return false; }
    var was = { badge: text(".cam-badge"), mode: picked(), lens: lensAt() };
    if (what.view) {
      part("view").replaceWith(doc.adoptNode(nv));
      doc.title = part("view").getAttribute("data-title") || doc.title;
      var page = part("view").getAttribute("data-page");
      doc.querySelectorAll("nav a[data-page]").forEach(function (a) {
        if (a.getAttribute("data-page") === page) { a.setAttribute("aria-current", "page"); } else { a.removeAttribute("aria-current"); }
      });
    }
    if (!dragging) {
      var panel = part("adjust");
      var top = panel ? panel.scrollTop : 0;
      part("controls").replaceWith(doc.adoptNode(nc));
      if (part("adjust")) { part("adjust").scrollTop = top; }
      var note = next.getElementById("camnote");
      if (note && part("camnote")) { part("camnote").replaceWith(doc.adoptNode(note)); }
    } else { part("controls").setAttribute("data-sig", nc.getAttribute("data-sig")); }
    refocus(key);
    placeLens(was.lens);
    // Motion for what actually changed, and nothing for a plain refresh.
    var badge = doc.querySelector(".cam-badge");
    if (badge && was.badge && text(".cam-badge") !== was.badge) { badge.classList.add("is-changed"); }
    var tile = doc.querySelector(".mode[aria-pressed=\"true\"]");
    if (tile && was.mode && picked() !== was.mode) { tile.classList.add("is-picked"); }
    if (what.nav) { part("view").classList.add("is-entering"); }
    if (what.moved && badge && text(".cam-badge") === was.badge) {
      var pad = doc.querySelector(".joy-pad");
      if (pad) { pad.classList.add("band-" + what.moved); }
    }
    after();
    return true;
  }

  // The lens map: the dot starts where the old one was and glides to the new place.
  function lensAt() {
    var dot = doc.querySelector(".lens-dot");
    return dot ? { x: dot.style.getPropertyValue("--x"), y: dot.style.getPropertyValue("--y") } : null;
  }
  function placeLens(from) {
    var map = doc.querySelector(".lens-map");
    if (!map) { return; }
    var dot = map.querySelector(".lens-dot");
    var n = function (k) { return Number(map.getAttribute(k)); };
    var unit = function (v) { return String(Math.min(1, Math.max(0, v))); };
    var x = unit((n("data-pan") + n("data-pan-max")) / (2 * n("data-pan-max")));
    var y = unit((n("data-tilt-max") - n("data-tilt")) / (n("data-tilt-max") - n("data-tilt-min")));
    map.hidden = false;
    if (from && from.x) {
      dot.style.setProperty("--x", from.x);
      dot.style.setProperty("--y", from.y);
      void dot.offsetWidth; // start the glide from the old place
    }
    dot.style.setProperty("--x", x);
    dot.style.setProperty("--y", y);
  }

  function text(sel) { var n = doc.querySelector(sel); return n ? n.textContent : ""; }
  function picked() { var n = doc.querySelector(".mode[aria-pressed=\"true\"]"); return n ? n.value : ""; }

  // Runs a page change inside a view transition where the browser has them.
  var calm = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)");
  function change(fn) {
    if (doc.startViewTransition && !doc.hidden && !(calm && calm.matches)) {
      try { doc.startViewTransition(fn).ready.catch(function () { /* skipped by a newer one */ }); return; } catch (e) { /* fall through */ }
    }
    fn();
  }

  var flashTimer = 0;
  function after() {
    window.clearTimeout(flashTimer);
    if (doc.querySelector("[data-flash]")) {
      flashTimer = window.setTimeout(function () {
        doc.querySelectorAll("[data-flash]").forEach(function (n) {
          n.classList.add("is-leaving");
          window.setTimeout(function () { n.hidden = true; }, 240);
        });
      }, 6500);
    }
    var rec = doc.querySelector("[data-record]");
    if (rec) { rec.hidden = false; }
    sync();
  }

  function say(text) {
    var lost = part("lost");
    if (!lost) { return; }
    lost.textContent = text;
    lost.hidden = false;
  }

  function get(url, what, push) {
    busy++;
    return fetch(url, { credentials: "same-origin", cache: "no-store" })
      .then(function (r) { return r.text(); })
      .then(function (html) {
        if (what.nav) {
          var probe = new DOMParser().parseFromString(html, "text/html");
          if (!probe.getElementById("view") || !probe.getElementById("controls")) { window.location.assign(url); return; }
          if (push) { window.history.pushState(null, "", url); }
          change(function () { swap(html, what); if (push) { window.scrollTo(0, 0); } });
          return;
        }
        if (!swap(html, what)) { window.location.assign(url); return; }
        if (push) { window.history.pushState(null, "", url); window.scrollTo(0, 0); }
      })
      .catch(function () { say("The service is not answering. This page updates when it is back."); })
      .then(function () { busy--; });
  }

  function here() { return window.location.pathname; }
  function isPage(path) { return path === "/" || path === "/settings"; }

  doc.addEventListener("click", function (e) {
    var a = e.target.closest && e.target.closest("a[href]");
    if (!a || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) { return; }
    var url = new URL(a.href, window.location.href);
    if (url.origin !== window.location.origin || !isPage(url.pathname)) { return; }
    e.preventDefault();
    if (url.pathname !== here()) { go(url.pathname, true); }
  });
  window.addEventListener("popstate", function () { go(here(), false); });

  // The page column arrives from the side its link is on: Settings from the right, Status from the left.
  var shown = here();
  function go(path, push) {
    doc.documentElement.style.setProperty("--nav-dir", path === "/settings" && shown !== "/settings" ? "1" : "-1");
    shown = path;
    get(path, { view: true, nav: true }, push);
  }

  doc.addEventListener("submit", function (e) {
    var form = e.target;
    if ((form.getAttribute("method") || "").toLowerCase() !== "post") { return; }
    e.preventDefault();
    var body = new URLSearchParams();
    new FormData(form).forEach(function (v, k) { body.append(k, v); });
    var by = e.submitter;
    if (form.classList.contains("cam-save")) { asking = false; }
    if (by && by.name) {
      body.delete(by.name); // a button wins over a field of the same name
      body.append(by.name, by.value);
      if (by.name === "auto") { body.delete("value"); }
    }
    // The pressed control answers at once; the page follows when the camera has.
    var moved = by && by.name === "do" && /^move-(left|right|up|down)$/.test(by.value) ? by.value.slice(5) : "";
    if (by) { by.classList.add("is-busy"); by.setAttribute("aria-busy", "true"); }
    var idle = function () { if (by) { by.classList.remove("is-busy"); by.removeAttribute("aria-busy"); } };
    busy++;
    fetch(form.getAttribute("action"), { method: "POST", body: body, credentials: "same-origin" })
      .then(function (r) {
        return r.text().then(function (text) {
          var html = (r.headers.get("Content-Type") || "").indexOf("text/html") === 0;
          if (!html) { say(text.trim() || "The request was refused."); return; }
          var path = new URL(r.url).pathname;
          swap(text, { view: true, moved: moved });
          if (isPage(path) && path !== here()) { window.history.pushState(null, "", path); }
        });
      })
      .catch(function () { say("The service is not answering. This page updates when it is back."); })
      .then(function () { busy--; idle(); });
  });

  // Sliders: show the number while dragging, send it on release.
  doc.addEventListener("input", function (e) {
    if (e.target.type !== "range") { return; }
    var out = e.target.form && e.target.form.querySelector("output");
    if (out) { out.textContent = e.target.value; }
  });
  doc.addEventListener("change", function (e) {
    if (e.target.matches && e.target.matches("[data-quality]")) {
      try { window.localStorage.setItem("pixy-quality", e.target.value); } catch (err) { /* private window */ }
      var track = stream && stream.getVideoTracks()[0];
      if (track) { track.applyConstraints(videoWant()).then(paint, function () { stop(); sync(); }); }
      return;
    }
    if (e.target.type === "range" && e.target.form) { e.target.form.requestSubmit(); }
  });

  // ---- Status updates ---------------------------------------------------

  function poll() {
    if (doc.hidden || busy || recording) { return; }
    fetch("/status.json", { credentials: "same-origin", cache: "no-store" })
      .then(function (r) { if (!r.ok) { throw new Error("status"); } return r.json(); })
      .then(function (d) {
        var lost = part("lost");
        if (lost) { lost.hidden = true; }
        if (busy || d.sig === part("controls").getAttribute("data-sig")) { return; }
        // On Settings the form may be half filled in: leave it alone.
        get(here(), { view: here() === "/", gentle: true }, false);
      })
      .catch(function () { say("The service is not answering. This page updates when it is back."); });
  }
  window.setInterval(poll, 2000);

  // ---- The live picture -------------------------------------------------
  // The browser opens the camera; the service never does. The picture runs
  // only while this page is in front, so a forgotten tab does not keep the
  // lens up.

  var stream = null;
  var starting = false;
  var problem = "";

  function wanted() {
    try { return window.localStorage.getItem("pixy-picture") !== "off"; } catch (e) { return true; }
  }
  function want(on) {
    try { window.localStorage.setItem("pixy-picture", on ? "on" : "off"); } catch (e) { /* private window */ }
  }
  // Picture quality: what the page asks the browser for. The browser and the
  // camera decide what is delivered; the size shown is what arrived.
  var sizes = { "720": [1280, 720], "1080": [1920, 1080], "2160": [3840, 2160] };
  function quality() {
    var q = null;
    try { q = window.localStorage.getItem("pixy-quality"); } catch (e) { /* private window */ }
    return sizes[q] ? q : "1080";
  }
  function videoWant(deviceId) {
    var z = sizes[quality()];
    var v = { width: { ideal: z[0] }, height: { ideal: z[1] }, frameRate: { ideal: 30 } };
    if (deviceId) { v.deviceId = { exact: deviceId }; }
    return v;
  }
  function why() { return part("controls").getAttribute("data-preview-why") || ""; }

  function stop() {
    if (stream) { stream.getTracks().forEach(function (t) { t.stop(); }); }
    stream = null;
    video.srcObject = null;
    video.hidden = true;
  }

  function play(s) {
    starting = false;
    if (why() || !wanted() || doc.hidden) { s.getTracks().forEach(function (t) { t.stop(); }); paint(); return; }
    stream = s;
    video.srcObject = s;
    video.hidden = false;
    paint();
  }

  function isPixy(label) { return /pixy/i.test(label || ""); }

  function start() {
    var media = navigator.mediaDevices;
    if (!media || !media.getUserMedia) {
      problem = "This browser does not offer the camera to this page. Open it as localhost:" + window.location.port + " instead, or use another browser.";
      paint();
      return;
    }
    starting = true;
    paint();
    media.getUserMedia({ video: videoWant(), audio: false }).then(function (s) {
      var track = s.getVideoTracks()[0];
      if (isPixy(track && track.label)) { play(s); return null; }
      // The browser picked another camera. Find the PIXY now that names are visible.
      return media.enumerateDevices().then(function (list) {
        var pixy = list.filter(function (d) { return d.kind === "videoinput" && isPixy(d.label); })[0];
        s.getTracks().forEach(function (t) { t.stop(); });
        if (!pixy) {
          starting = false;
          problem = "The browser offers \u201c" + (track ? track.label : "another camera") + "\u201d, not the PIXY. Choose EMEET PIXY in the browser\u2019s camera setting for this page.";
          paint();
          return null;
        }
        return media.getUserMedia({ video: videoWant(pixy.deviceId), audio: false }).then(play);
      });
    }).catch(function (e) {
      starting = false;
      stop();
      problem = e && e.name === "NotAllowedError"
        ? "The browser did not allow the camera. Allow it for this page in the browser\u2019s site settings, then press Turn picture on."
        : "The camera could not be opened: " + (e && e.message ? e.message : "unknown reason") + ".";
      paint();
    });
  }

  // Save position with no saved position in use asks for a name first.
  var asking = false;
  function paintAsk() {
    var f = doc.querySelector(".cam-save[data-ask]");
    if (f) { f.classList.toggle("is-asking", asking); }
  }
  doc.addEventListener("click", function (e) {
    var b = e.target.closest && e.target.closest(".cam-save[data-ask] button");
    if (!b || asking) { return; }
    e.preventDefault();
    asking = true;
    paintAsk();
    var f = b.closest(".cam-save");
    var field = f && f.querySelector("input[type=text]");
    if (field && !field.disabled) { field.focus(); }
  });

  function paint() {
    paintAsk();
    if (!lensAt() || !lensAt().x) { placeLens(null); }
    var reason = why();
    cam.classList.toggle("is-mirrored", part("controls").getAttribute("data-mirror") === "true");
    var adjust = doc.querySelector("[data-adjust]");
    if (adjust) {
      adjust.hidden = false;
      adjust.setAttribute("aria-pressed", String(cam.classList.contains("is-adjusting")));
    }
    var tabs = doc.querySelector(".cam-tabs");
    if (tabs) {
      tabs.hidden = false;
      var cur = cam.getAttribute("data-tab");
      if (!cur || !tabs.querySelector("[data-tab=\"" + cur + "\"]")) { cur = "looks"; cam.setAttribute("data-tab", cur); }
      tabs.querySelectorAll("[data-tab]").forEach(function (t) { t.setAttribute("aria-pressed", String(t.getAttribute("data-tab") === cur)); });
    }
    var button = doc.querySelector("[data-preview-toggle]");
    if (button) {
      button.hidden = !!reason;
      button.textContent = stream || starting ? "Turn picture off" : "Turn picture on";
    }
    var pick = doc.querySelector("[data-quality]");
    if (pick) { pick.hidden = false; pick.value = quality(); }
    var size = doc.querySelector("[data-size]");
    if (size) {
      var got = stream && stream.getVideoTracks()[0] ? stream.getVideoTracks()[0].getSettings() : null;
      size.hidden = !(got && got.width);
      if (got && got.width) { size.textContent = got.width + " \u00d7 " + got.height + (got.frameRate ? ", " + Math.round(got.frameRate) + " frames a second" : ""); }
    }
    paintMeters();
    empty.hidden = !!stream;
    empty.textContent = reason || problem || (starting ? "Starting the camera\u2026" : (wanted() ? "The picture is paused." : "The picture is off."));
  }

  function sync() {
    var should = !why() && wanted() && !doc.hidden && !problem;
    if (should && !stream && !starting) { start(); }
    if (!should && stream) { stop(); }
    paint();
  }

  doc.addEventListener("click", function (e) {
    if (!e.target.closest || !e.target.closest("[data-preview-toggle]")) { return; }
    var on = !(stream || starting);
    problem = "";
    want(on);
    if (!on) { stop(); }
    sync();
  });
  // The picture settings open over the picture and stay open across updates.
  doc.addEventListener("click", function (e) {
    var tab = e.target.closest && e.target.closest("button[data-tab]");
    if (tab) { cam.setAttribute("data-tab", tab.getAttribute("data-tab")); paint(); return; }
    var opener = e.target.closest && e.target.closest("[data-adjust]");
    if (!opener) { return; }
    // Origin awareness: the panel grows from the button that opens it.
    var panel = part("adjust");
    if (panel) {
      var b = opener.getBoundingClientRect();
      var p = panel.getBoundingClientRect();
      // The panel is drawn at 94% while closed; its box is close enough to place the origin.
      cam.style.setProperty("--from-x", Math.round(b.left + b.width / 2 - p.left) + "px");
      cam.style.setProperty("--from-y", Math.round(b.top + b.height / 2 - p.top) + "px");
    }
    cam.classList.toggle("is-adjusting");
    paint();
  });
  doc.addEventListener("keydown", function (e) {
    if (e.key === "Escape" && asking) { asking = false; paintAsk(); return; }
    if (e.key === "Escape" && !recording && cam.classList.contains("is-adjusting")) { cam.classList.remove("is-adjusting"); paint(); }
  });
  doc.addEventListener("visibilitychange", function () { sync(); poll(); });
  window.addEventListener("pagehide", stop);

  // ---- Arrows: a press moves one step, holding keeps moving -----------
  // One request at a time, so the lens never gets a queue of moves: the
  // rate follows how fast the camera answers. A keyboard press still makes
  // one step through the normal form.

  var held = null;
  var swallow = false;

  function stopHold() {
    if (!held) { return; }
    var h = held;
    held = null;
    h.stopped = true;
    window.clearTimeout(h.timer);
    busy = Math.max(0, busy - 1);
    if (h.pad) { h.pad.classList.remove("is-held"); }
    poll();
  }

  function stepOnce(h) {
    if (h.stopped || h.inflight) { return; }
    h.inflight = true;
    var body = new URLSearchParams();
    body.append("csrf", h.csrf);
    body.append("do", h.value);
    fetch("/action", { method: "POST", body: body, credentials: "same-origin", headers: { "X-Pixy-Quick": "1" } })
      .then(function (r) {
        return r.json().then(function (d) {
          h.inflight = false;
          if (!d.ok) { say(d.error || "The request was refused."); stopHold(); return; }
          var map = doc.querySelector(".lens-map");
          if (map && !h.stopped) {
            map.setAttribute("data-pan", d.pan);
            map.setAttribute("data-tilt", d.tilt);
            placeLens(lensAt());
          }
          if (!h.stopped) { h.timer = window.setTimeout(function () { stepOnce(h); }, 0); }
        });
      })
      .catch(function () { h.inflight = false; say("The service is not answering. This page updates when it is back."); stopHold(); });
  }

  doc.addEventListener("pointerdown", function (e) {
    if (e.pointerType === "mouse" && e.button !== 0) { return; }
    var b = e.target.closest && e.target.closest(".joy-btn[name=\"do\"]");
    if (!b || b.disabled || !/^move-(left|right|up|down)$/.test(b.value)) { return; }
    var token = b.form && b.form.querySelector("[name=csrf]");
    if (!token) { return; }
    stopHold();
    held = { value: b.value, csrf: token.value, inflight: false, stopped: false, timer: null, pad: b.closest(".joy-pad") };
    busy++;
    swallow = true; // the click that follows this press is this press
    if (held.pad) { held.pad.classList.add("is-held"); }
    var h = held;
    stepOnce(h);
    // Keep going only if the press is still down after a moment.
    h.timer = window.setTimeout(function () { stepOnce(h); }, 320);
  });
  ["pointerup", "pointercancel", "blur"].forEach(function (t) { (t === "blur" ? window : doc).addEventListener(t, stopHold); });
  doc.addEventListener("click", function (e) {
    var b = e.target.closest && e.target.closest(".joy-btn[name=\"do\"]");
    if (b && swallow && /^move-(left|right|up|down)$/.test(b.value)) { swallow = false; e.preventDefault(); e.stopPropagation(); return; }
    swallow = false;
  }, true);
  doc.addEventListener("contextmenu", function (e) { if (e.target.closest && e.target.closest(".joy-btn")) { e.preventDefault(); } });

  // ---- Live meters ------------------------------------------------------
  // Lighting, noise, sharpness and the exposure map are estimated here from a
  // small copy of the picture the page already shows. The frame rate counts
  // the pictures this page really received. Nothing is sent anywhere.

  var meters = part("meters");
  var map = part("exposure-map");
  var W = 320, H = 180, BRIGHT = 245, DARK = 10;
  var probe = doc.createElement("canvas");
  probe.width = W; probe.height = H;
  var pctx = probe.getContext("2d", { willReadFrequently: true });
  var mctx = map ? map.getContext("2d") : null;
  var lum = new Float32Array(W * H);
  var stats = {};
  var metersOn = true, mapOn = true;
  try { metersOn = window.localStorage.getItem("pixy-meters") !== "0"; mapOn = window.localStorage.getItem("pixy-map") !== "0"; } catch (e) { /* private window */ }
  var seen = null;
  var lastFrames = null;

  function colour(name) {
    var c = doc.createElement("canvas");
    c.width = c.height = 1;
    var x = c.getContext("2d", { willReadFrequently: true });
    x.fillStyle = getComputedStyle(doc.documentElement).getPropertyValue(name).trim() || "red";
    x.fillRect(0, 0, 1, 1);
    return x.getImageData(0, 0, 1, 1).data;
  }

  function card(name) { return meters ? meters.querySelector('[data-meter="' + name + '"]') : null; }
  function resetMeter(name) { delete stats[name]; var c = card(name); if (c) { ["now", "min", "avg", "max"].forEach(function (k) { c.querySelector("[data-" + k + "]").textContent = "\u2013"; }); c.querySelector("[data-word]").textContent = ""; c.removeAttribute("data-tone"); } }
  function resetAll() { ["lighting", "noise", "sharpness", "fps"].forEach(resetMeter); }

  function put(name, value, digits, word, tone) {
    var c = card(name);
    if (!c) { return; }
    var s = stats[name] || (stats[name] = { min: value, max: value, sum: 0, n: 0 });
    s.min = Math.min(s.min, value); s.max = Math.max(s.max, value); s.sum += value; s.n++;
    c.querySelector("[data-now]").textContent = value.toFixed(digits);
    c.querySelector("[data-min]").textContent = s.min.toFixed(digits);
    c.querySelector("[data-avg]").textContent = (s.sum / s.n).toFixed(digits);
    c.querySelector("[data-max]").textContent = s.max.toFixed(digits);
    c.querySelector("[data-word]").textContent = word;
    c.setAttribute("data-tone", tone);
  }

  function analyse() {
    if (!stream || !metersOn || doc.hidden || video.readyState < 2 || !video.videoWidth) { return; }
    if (seen !== stream) { seen = stream; lastFrames = null; resetAll(); }
    pctx.drawImage(video, 0, 0, W, H);
    var d = pctx.getImageData(0, 0, W, H).data;
    var n = W * H, sum = 0, bright = 0, dark = 0;
    var img = mapOn && mctx ? mctx.createImageData(W, H) : null;
    var hi = img ? colour("--color-clip-bright") : null, lo = img ? colour("--color-clip-dark") : null;
    for (var i = 0, j = 0; i < n; i++, j += 4) {
      var l = 0.2126 * d[j] + 0.7152 * d[j + 1] + 0.0722 * d[j + 2];
      lum[i] = l; sum += l;
      if (l >= BRIGHT) { bright++; if (img) { img.data[j] = hi[0]; img.data[j + 1] = hi[1]; img.data[j + 2] = hi[2]; img.data[j + 3] = 200; } }
      else if (l <= DARK) { dark++; if (img) { img.data[j] = lo[0]; img.data[j + 1] = lo[1]; img.data[j + 2] = lo[2]; img.data[j + 3] = 200; } }
    }
    if (img) { mctx.putImageData(img, 0, 0); }
    var mean = sum / n;
    var clipped = (bright + dark) / n * 100;
    var light = Math.max(0, Math.min(100, Math.round(100 - Math.abs(mean - 130) * 0.9 - clipped * 0.5)));
    put("lighting", light, 0, light >= 75 ? "good" : light >= 50 ? "fair" : "poor", light >= 75 ? "ok" : light >= 50 ? "warn" : "bad");

    // Noise: the median of a high-pass response ignores edges, which are rare
    // next to flat areas. For plain grain its size is six times the grain.
    var bins = new Uint32Array(257), cnt = 0, lap = 0, lap2 = 0;
    for (var y = 1; y < H - 1; y++) {
      for (var x = 1; x < W - 1; x++) {
        var k = y * W + x;
        var v = lum[k - W - 1] - 2 * lum[k - W] + lum[k - W + 1] - 2 * lum[k - 1] + 4 * lum[k] - 2 * lum[k + 1] + lum[k + W - 1] - 2 * lum[k + W] + lum[k + W + 1];
        bins[Math.min(256, Math.floor(Math.abs(v) * 4))]++; cnt++;
        var q = lum[k - W] + lum[k - 1] + lum[k + 1] + lum[k + W] - 4 * lum[k];
        lap += q; lap2 += q * q;
      }
    }
    var half = cnt / 2, acc = 0, b = 0;
    while (b < 256 && acc + bins[b] < half) { acc += bins[b]; b++; }
    var noise = (b / 4) / 4.047;
    put("noise", noise, 1, noise < 1.5 ? "clean" : noise < 4 ? "some grain" : "grainy", noise < 1.5 ? "ok" : noise < 4 ? "warn" : "bad");
    var sharp = lap2 / cnt - Math.pow(lap / cnt, 2);
    put("sharpness", sharp, 0, sharp >= 400 ? "sharp" : sharp >= 150 ? "acceptable" : "soft", sharp >= 400 ? "ok" : sharp >= 150 ? "warn" : "bad");

    var bc = card("exposure");
    if (bc) {
      bc.querySelector("[data-bright]").textContent = (bright / n * 100).toFixed(1) + "%";
      bc.querySelector("[data-dark]").textContent = (dark / n * 100).toFixed(1) + "%";
    }
    var sz = meters.querySelector("[data-size-now]");
    if (sz) { sz.textContent = video.videoWidth + " \u00d7 " + video.videoHeight; }
  }

  function countFrames() {
    if (!stream || !metersOn || doc.hidden || !video.getVideoPlaybackQuality) { return; }
    var total = video.getVideoPlaybackQuality().totalVideoFrames;
    if (lastFrames !== null && total >= lastFrames) {
      var fps = total - lastFrames;
      put("fps", fps, 0, fps >= 27 ? "smooth" : fps >= 20 ? "slowing" : "choppy", fps >= 27 ? "ok" : fps >= 20 ? "warn" : "bad");
    }
    lastFrames = total;
  }

  function paintMeters() {
    var on = !!stream && metersOn;
    cam.classList.toggle("has-meters", on);
    if (meters) { meters.hidden = !on; }
    if (map) { map.hidden = !(on && mapOn); }
    var t = doc.querySelector("[data-meters-toggle]");
    if (t) { t.hidden = !stream; t.setAttribute("aria-pressed", String(metersOn)); }
    var m = doc.querySelector("[data-map-toggle]");
    if (m) { m.setAttribute("aria-pressed", String(mapOn)); }
  }

  doc.addEventListener("click", function (e) {
    var t = e.target.closest && e.target.closest("[data-meters-toggle]");
    if (t) { metersOn = !metersOn; try { window.localStorage.setItem("pixy-meters", metersOn ? "1" : "0"); } catch (x) { /* private window */ } paintMeters(); analyse(); return; }
    var m = e.target.closest && e.target.closest("[data-map-toggle]");
    if (m) { mapOn = !mapOn; try { window.localStorage.setItem("pixy-map", mapOn ? "1" : "0"); } catch (x) { /* private window */ } if (!mapOn && mctx) { mctx.clearRect(0, 0, W, H); } paintMeters(); analyse(); return; }
    var r = e.target.closest && e.target.closest("[data-reset]");
    if (r) { var c = r.closest("[data-meter]"); if (c) { resetMeter(c.getAttribute("data-meter")); } }
  });
  window.setInterval(analyse, 500);
  window.setInterval(countFrames, 1000);

  // ---- Recording the keyboard shortcut ---------------------------------

  var symbols = { ctrl: "\u2303", opt: "\u2325", shift: "\u21e7", cmd: "\u2318" };

  function hint(text) {
    var el = part("hotkey-hint");
    if (el) { el.textContent = text; }
  }

  function endRecording(button) {
    recording = false;
    if (button) { button.textContent = "Record shortcut"; button.setAttribute("aria-pressed", "false"); }
  }

  doc.addEventListener("click", function (e) {
    var button = e.target.closest && e.target.closest("[data-record]");
    if (!button) { return; }
    if (recording) { endRecording(button); hint(""); return; }
    recording = true;
    button.textContent = "Press the keys\u2026";
    button.setAttribute("aria-pressed", "true");
    hint("Press the combination now. Esc cancels.");
  });

  doc.addEventListener("keydown", function (e) {
    if (!recording) { return; }
    var button = doc.querySelector("[data-record]");
    var form = part("hotkey-form");
    if (!button || !form) { recording = false; return; }
    if (e.key === "Tab") { return; } // keep keyboard navigation working
    e.preventDefault();
    e.stopPropagation();
    if (e.key === "Escape") { endRecording(button); hint(""); return; }
    var mods = [];
    if (e.ctrlKey) { mods.push("ctrl"); }
    if (e.altKey) { mods.push("opt"); }
    if (e.shiftKey) { mods.push("shift"); }
    if (e.metaKey) { mods.push("cmd"); }
    var held = mods.map(function (m) { return symbols[m]; }).join("");
    var m = /^(?:Key([A-Z])|Digit([0-9])|(F(?:[1-9]|1[0-2])))$/.exec(e.code);
    if (!m) { hint(held ? held + "\u2026 now add a letter, digit or F-key." : "Hold at least two of Control, Option, Shift and Command."); return; }
    var key = m[1] || m[2] || m[3];
    if (mods.length < 2) { hint(held + key + " is too easy to hit by accident. Hold at least two of Control, Option, Shift and Command."); return; }
    form.querySelector('[name="combo"]').value = mods.concat(key).join("+");
    hint("Checking " + held + key + "\u2026");
    endRecording(button);
    form.requestSubmit(form.querySelector(".hotkey-save"));
  }, true);

  if (part("view")) { part("view").classList.add("is-entering"); }
  after();
})();
