// Picture page: live preview in the browser, and sliders and buttons that
// act without reloading the page (a reload would stop the preview). The
// page works without this script: every control is a normal form.
(function () {
  "use strict";
  var msg = document.getElementById("msg");
  var hideTimer = 0;

  function say(text, bad) {
    if (!msg) { return; }
    msg.textContent = text;
    msg.className = "note " + (bad ? "note-bad" : "note-ok");
    msg.hidden = false;
    window.clearTimeout(hideTimer);
    hideTimer = window.setTimeout(function () { msg.hidden = true; }, 6000);
  }

  // What the service says the picture is now.
  function show(d) {
    (d.controls || []).forEach(function (c) {
      var form = document.querySelector('form[data-control="' + c.Name + '"]');
      if (!form) { return; }
      var range = form.querySelector('input[type="range"]');
      if (range && document.activeElement !== range) {
        range.value = c.Value;
        form.querySelector("output").textContent = c.Value;
      }
      form.querySelectorAll("button[data-value]").forEach(function (b) {
        b.setAttribute("aria-pressed", String(Number(b.getAttribute("data-value")) === c.Value));
      });
      form.querySelector("[data-mode]").textContent = c.Manual ? "by hand" : "auto";
      form.querySelector('button[name="auto"]').disabled = !c.Manual;
    });
    (d.looks || []).forEach(function (l) {
      var b = document.querySelector('button[data-look="' + l.Key + '"]');
      if (!b) { return; }
      b.setAttribute("aria-pressed", String(l.On));
      b.value = l.Key + (l.On ? "-off" : "-on");
    });
  }

  function send(form, submitter) {
    var body = new URLSearchParams();
    new FormData(form).forEach(function (v, k) { body.append(k, v); });
    if (submitter && submitter.name) {
      body.delete(submitter.name); // a button wins over a field of the same name
      body.append(submitter.name, submitter.value);
      if (submitter.name === "auto") { body.delete("value"); }
    }
    fetch(form.getAttribute("action"), {
      method: "POST", body: body, credentials: "same-origin",
      headers: { "Accept": "application/json" }
    }).then(function (r) {
      if (r.status === 401) { window.location.reload(); return null; }
      if (!r.ok) { return r.text().then(function (t) { throw new Error(t); }); }
      return r.json();
    }).then(function (d) {
      if (!d) { return; }
      var text = d.message;
      if (d.ok && d.tracking_paused) { text += " Tracking is paused while you position the lens."; }
      say(text, !d.ok);
      show(d);
    }).catch(function (e) { say(String(e.message || e).trim() || "The service is not answering.", true); });
  }

  document.querySelectorAll("form[data-live]").forEach(function (form) {
    form.addEventListener("submit", function (e) {
      e.preventDefault();
      send(form, e.submitter);
    });
    var range = form.querySelector('input[type="range"]');
    if (range) {
      var out = form.querySelector("output");
      range.addEventListener("input", function () { out.textContent = range.value; });
      range.addEventListener("change", function () { send(form, null); });
    }
  });
  document.documentElement.classList.add("js");

  // Live preview. The browser opens the camera; the service never does.
  var button = document.getElementById("preview-toggle");
  var video = document.getElementById("video");
  var empty = document.getElementById("preview-empty");
  var stream = null;
  if (!button || !video) { return; }
  button.hidden = false;

  function stop() {
    if (stream) { stream.getTracks().forEach(function (t) { t.stop(); }); }
    stream = null;
    video.srcObject = null;
    video.hidden = true;
    empty.hidden = false;
    empty.textContent = "The preview is off.";
    button.textContent = "Show preview";
  }

  function play(s) {
    stream = s;
    video.srcObject = s;
    video.hidden = false;
    empty.hidden = true;
    button.textContent = "Stop preview";
  }

  function isPixy(label) { return /pixy/i.test(label || ""); }

  function start() {
    var media = navigator.mediaDevices;
    if (!media || !media.getUserMedia) {
      say("This browser does not offer the camera to this page. Open http://localhost:" + window.location.port + "/picture instead, or use another browser.", true);
      return;
    }
    empty.textContent = "Starting the camera…";
    media.getUserMedia({ video: true, audio: false }).then(function (s) {
      var track = s.getVideoTracks()[0];
      if (isPixy(track && track.label)) { play(s); return null; }
      // The browser picked another camera. Find the PIXY now that names are visible.
      return media.enumerateDevices().then(function (list) {
        var pixy = list.filter(function (d) { return d.kind === "videoinput" && isPixy(d.label); })[0];
        if (!pixy) {
          play(s);
          say("The browser opened \u201c" + (track ? track.label : "another camera") + "\u201d, not the PIXY. Choose EMEET PIXY in the browser\u2019s camera setting for this page.", true);
          return null;
        }
        s.getTracks().forEach(function (t) { t.stop(); });
        return media.getUserMedia({ video: { deviceId: { exact: pixy.deviceId } }, audio: false }).then(play);
      });
    }).catch(function (e) {
      stop();
      say(e && e.name === "NotAllowedError"
        ? "The browser did not allow the camera. Allow it for this page in the browser\u2019s site settings, then try again."
        : "The camera could not be opened: " + (e && e.message ? e.message : "unknown reason") + ".", true);
    });
  }

  button.addEventListener("click", function () { if (stream) { stop(); } else { start(); } });
  window.addEventListener("pagehide", stop);
})();
