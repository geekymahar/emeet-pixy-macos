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

  function paint() {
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
    if (e.key === "Escape" && !recording && cam.classList.contains("is-adjusting")) { cam.classList.remove("is-adjusting"); paint(); }
  });
  doc.addEventListener("visibilitychange", function () { sync(); poll(); });
  window.addEventListener("pagehide", stop);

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

  after();
})();
