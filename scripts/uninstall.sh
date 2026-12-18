#!/bin/bash
# Removes PIXY for macOS for the current user.
#
#   scripts/uninstall.sh           stop the service, remove it and the programs
#   scripts/uninstall.sh --purge   also remove settings and logs
#
# The lens is raised first so the camera stays usable. Hardware Privacy
# Mode, if you turned it on, is left on.
#
# Only named files are removed, never a folder with its contents. Every path
# is built from a checked HOME, so an empty variable cannot widen a removal.
set -euo pipefail

: "${HOME:?HOME is not set}"
case "$HOME" in /*) ;; *) echo "HOME is not an absolute path."; exit 1 ;; esac

data="$HOME/Library/Application Support/PixyForMacOS"
logs="$HOME/Library/Logs/PixyForMacOS"
plist="$HOME/Library/LaunchAgents/com.pixyformacos.pixyd.plist"

if [ -x "${data:?}/bin/pixyctl" ]; then
  "${data:?}/bin/pixyctl" service uninstall || true
else
  launchctl bootout "gui/$(id -u)/com.pixyformacos.pixyd" 2>/dev/null || true
  rm -f "${plist:?}"
fi
rm -f "${data:?}/bin/pixyd" "${data:?}/bin/pixyctl" "${data:?}/pixyd.sock"
rmdir "${data:?}/bin" 2>/dev/null || true

if [ "${1:-}" = "--purge" ]; then
  rm -f "${data:?}/config.json" "${data:?}/state.json" "${logs:?}/pixyd.log" "${logs:?}/pixyd.log.1"
  rmdir "${data:?}" 2>/dev/null || true
  rmdir "${logs:?}" 2>/dev/null || true
  echo "Removed the programs, settings and logs."
else
  echo "Removed the programs. Settings and logs were kept; remove them with --purge."
fi
echo "If you added a pixyctl alias to ~/.zshrc, delete that line."
