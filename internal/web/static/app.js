// Reloads the status page when the service reports a change. The page works
// without this script; it then refreshes itself every few seconds instead.
(function () {
  "use strict";
  var root = document.querySelector("[data-sig]");
  var lost = document.getElementById("lost");
  if (!root || !lost) { return; }
  var sig = root.getAttribute("data-sig");

  function check() {
    if (document.hidden) { return; }
    fetch("/status.json", { credentials: "same-origin", cache: "no-store" })
      .then(function (r) {
        if (r.status === 401) { window.location.reload(); return null; }
        if (!r.ok) { throw new Error("status " + r.status); }
        return r.json();
      })
      .then(function (d) {
        if (!d) { return; }
        lost.hidden = true;
        if (d.sig !== sig) { window.location.reload(); }
      })
      .catch(function () { lost.hidden = false; });
  }

  window.setInterval(check, 2000);
  document.addEventListener("visibilitychange", check);
})();

// Settings page: point the lens at the operating position while its numbers
// are being edited. Nothing is saved until the form is submitted.
(function () {
  "use strict";
  var pan = document.getElementById("operating_pan_degrees");
  var tilt = document.getElementById("operating_tilt_degrees");
  var toggle = document.getElementById("live_preview");
  var note = document.getElementById("preview");
  if (!pan || !tilt || !toggle || !note) { return; }
  var csrf = pan.form.elements.csrf.value;
  var timer = null;
  var last = pan.value + "," + tilt.value;

  function say(text, bad) {
    note.textContent = text;
    note.classList.toggle("note-bad", bad);
    note.classList.toggle("note-ok", !bad);
    note.hidden = false;
  }

  function send() {
    if (!toggle.checked) { return; }
    if (!pan.checkValidity() || !tilt.checkValidity()) {
      say("Outside the allowed range. Lens not moved.", true);
      return;
    }
    var now = pan.value + "," + tilt.value;
    if (now === last) { return; }
    last = now;
    var body = new URLSearchParams();
    body.set("csrf", csrf);
    body.set("operating_pan_degrees", pan.value);
    body.set("operating_tilt_degrees", tilt.value);
    fetch("/preview", { method: "POST", credentials: "same-origin", cache: "no-store", body: body })
      .then(function (r) {
        if (r.status === 401 || r.status === 403) { say("Signed out. Reload the page.", true); return null; }
        return r.json();
      })
      .then(function (d) { if (d) { say(d.message, !d.ok); } })
      .catch(function () { say("The service is not answering. Lens not moved.", true); });
  }

  function changed() {
    window.clearTimeout(timer);
    timer = window.setTimeout(send, 350);
  }

  pan.addEventListener("input", changed);
  tilt.addEventListener("input", changed);
})();
