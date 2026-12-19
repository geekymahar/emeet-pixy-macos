// Settings page: record the keyboard shortcut by pressing it. Without this
// script the box is a plain text field (for example ctrl+opt+cmd+U).
(function () {
  "use strict";
  var box = document.getElementById("hotkey");
  var clear = document.getElementById("hotkey-clear");
  var shown = document.getElementById("hotkey-shown");
  if (!box) { return; }
  var symbols = { ctrl: "\u2303", opt: "\u2325", shift: "\u21e7", cmd: "\u2318" };

  function show() {
    var parts = box.value.split("+");
    var key = parts.pop();
    shown.textContent = box.value ? "Now: " + parts.map(function (p) { return symbols[p] || ""; }).join("") + key + "." : "Now: none.";
    clear.hidden = !box.value;
  }

  box.addEventListener("keydown", function (e) {
    if (e.key === "Tab") { return; } // keep keyboard navigation working
    e.preventDefault();
    if ((e.key === "Backspace" || e.key === "Delete") && !e.ctrlKey && !e.altKey && !e.metaKey) { box.value = ""; show(); return; }
    var m = /^(?:Key([A-Z])|Digit([0-9])|(F(?:[1-9]|1[0-2])))$/.exec(e.code);
    if (!m) { return; } // a modifier alone, or a key the shortcut cannot use
    var mods = [];
    if (e.ctrlKey) { mods.push("ctrl"); }
    if (e.altKey) { mods.push("opt"); }
    if (e.shiftKey) { mods.push("shift"); }
    if (e.metaKey) { mods.push("cmd"); }
    if (mods.length < 2) { shown.textContent = "Hold at least two of Control, Option, Shift and Command."; return; }
    box.value = mods.concat(m[1] || m[2] || m[3]).join("+");
    show();
  });
  clear.addEventListener("click", function () { box.value = ""; show(); box.focus(); });
  show();
})();
