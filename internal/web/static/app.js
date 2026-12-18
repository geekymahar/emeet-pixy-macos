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
