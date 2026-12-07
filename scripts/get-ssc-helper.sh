#!/bin/bash
# Download the latest SSC Helper, verify its checksum and start it with sudo.
#
#   bash get-ssc-helper.sh              open the window
#   bash get-ssc-helper.sh --install    any ssc-helper option works (--report, --rebuild, ...)
#
# The binary is kept in ~/.local/bin/ssc-helper, so later you can run: sudo ~/.local/bin/ssc-helper

set -euo pipefail

REPO=enaimami/pipewire-codec-ssc
ASSET=ssc-helper-linux-amd64
BASE=https://github.com/$REPO/releases/latest/download
DEST=${SSC_HELPER_DIR:-$HOME/.local/bin}/ssc-helper

case "$(uname -m)" in
	x86_64|amd64) ;;
	*) echo "SSC Helper is only built for x86_64 so far (this is $(uname -m))." >&2
	   echo "Install from source instead: https://github.com/$REPO#install" >&2
	   exit 1 ;;
esac
command -v curl >/dev/null || { echo "curl is required" >&2; exit 1; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "==> downloading SSC Helper (latest release)"
curl -fL --progress-bar -o "$tmp/$ASSET" "$BASE/$ASSET"
curl -fsSL -o "$tmp/$ASSET.sha256" "$BASE/$ASSET.sha256"

echo "==> verifying checksum"
(cd "$tmp" && sha256sum -c --quiet "$ASSET.sha256") || { echo "checksum mismatch, aborting" >&2; exit 1; }

mkdir -p "$(dirname "$DEST")"
install -m755 "$tmp/$ASSET" "$DEST"
echo "==> installed $("$DEST" --version) to $DEST"

echo "==> starting it with sudo (root is needed to install the codec)"
exec sudo "$DEST" "$@"
