#!/bin/bash
# Builds PIXY for macOS and installs it for the current user.
# No admin rights, no system files: everything goes under your home folder.
#
#   ~/Library/Application Support/PixyForMacOS/bin/   pixyd and pixyctl
#   ~/Library/LaunchAgents/com.pixyformacos.pixyd.plist
#   ~/Library/Logs/PixyForMacOS/pixyd.log
set -euo pipefail
cd "$(dirname "$0")/.."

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
"$dest/pixyctl" service install

cat <<MSG

To use pixyctl from any Terminal window, add this line to ~/.zshrc:
  alias pixyctl='"\$HOME/Library/Application Support/PixyForMacOS/bin/pixyctl"'

Then:  pixyctl status      pixyctl dashboard      pixyctl doctor
Quit EMEET STUDIO while this runs: it keeps the camera busy.
MSG
