#!/bin/bash
# Builds PIXY for macOS and installs it for the current user.
# No admin rights, no system files: everything goes under your home folder.
#
#   ~/Library/Application Support/PixyForMacOS/bin/   pixyd and pixyctl
#   ~/Library/LaunchAgents/com.pixyformacos.pixyd.plist
#   ~/Library/Logs/PixyForMacOS/pixyd.log
#
# Options:
#   --port N         serve the dashboard on port N (1024 to 65535) instead of 8377
#   --no-shortcuts   do not offer the "Camera up" and "Camera down" Siri shortcuts
set -euo pipefail
cd "$(dirname "$0")/.."

want_port=""
shortcuts=yes
while [ $# -gt 0 ]; do
  case "$1" in
    --port) want_port="${2:-}"; shift 2 || { echo "--port needs a number."; exit 2; } ;;
    --no-shortcuts) shortcuts=no; shift ;;
    *) echo "Unknown option: $1 (options: --port N, --no-shortcuts)"; exit 2 ;;
  esac
done
if [ -n "$want_port" ]; then
  case "$want_port" in
    *[!0-9]*|"") echo "--port needs a number from 1024 to 65535."; exit 2 ;;
  esac
  if [ "$want_port" -lt 1024 ] || [ "$want_port" -gt 65535 ]; then echo "--port needs a number from 1024 to 65535."; exit 2; fi
fi

: "${HOME:?HOME is not set}"
command -v go >/dev/null || { echo "Go is needed to build (https://go.dev/dl/ or: brew install go)."; exit 1; }
xcode-select -p >/dev/null 2>&1 || { echo "The Xcode command line tools are needed: xcode-select --install"; exit 1; }

data="$HOME/Library/Application Support/PixyForMacOS"
dest="$data/bin"
make build
mkdir -p "$dest"
chmod 700 "$data"

# Stop a running copy before replacing its binary.
if [ -x "$dest/pixyctl" ]; then "$dest/pixyctl" service stop >/dev/null 2>&1 || true; fi
install -m 755 bin/pixyd bin/pixyctl "$dest/"

# The dashboard port. Our own service is stopped now, so anything still
# listening there is another program.
cfg="$data/config.json"
if [ -n "$want_port" ]; then
  if [ -f "$cfg" ]; then plutil -replace dashboard_port -integer "$want_port" "$cfg"; else printf '{"dashboard_port": %s}\n' "$want_port" > "$cfg"; fi
  chmod 600 "$cfg"
fi
port=8377
if [ -f "$cfg" ]; then
  found=$(sed -n 's/.*"dashboard_port" *: *\([0-9][0-9]*\).*/\1/p' "$cfg" | head -1)
  [ -n "$found" ] && port=$found
fi
port_busy=""
if /usr/bin/nc -z -G 1 127.0.0.1 "$port" >/dev/null 2>&1; then
  port_busy=$(lsof -nP -iTCP:"$port" -sTCP:LISTEN 2>/dev/null | awk 'NR==2 {print $1}')
  [ -n "$port_busy" ] || port_busy="another program"
fi

"$dest/pixyctl" service install

if [ -n "$port_busy" ]; then
  cat <<MSG

Port $port on this Mac is already used by $port_busy, so the dashboard
cannot start. Parking, the modes and pixyctl work without it.
To put the dashboard on another port, run for example:
  scripts/install.sh --port 8400
MSG
else
  echo
  echo "Dashboard: http://pixy.localhost:$port  (this Mac only, no sign-in)"
fi

if [ "$shortcuts" = yes ]; then
  echo
  "$dest/pixyctl" shortcuts install || echo "The Siri shortcuts were not added. Try later with: pixyctl shortcuts install"
fi

cat <<MSG

To use pixyctl from any Terminal window, add this line to ~/.zshrc:
  alias pixyctl='"\$HOME/Library/Application Support/PixyForMacOS/bin/pixyctl"'

Then:  pixyctl status      pixyctl dashboard      pixyctl doctor
Quit EMEET STUDIO while this runs: it keeps the camera busy.
MSG
