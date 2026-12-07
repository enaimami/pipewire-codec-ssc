#!/bin/bash
# Generic installer for distributions without a native package (Debian/Ubuntu, Fedora, ...).
# On Arch Linux use packaging/arch/PKGBUILD instead.
#
#   sudo ./install.sh              install (or update) and build the plugin
#   sudo ./install.sh --uninstall  remove everything this script installed
#
# Installs:
#   /usr/src/pipewire-codec-ssc/        plugin + SSC encoder sources
#   /usr/lib/pipewire-codec-ssc/rebuild the rebuild script
#   a package-manager hook that runs the rebuild after PipeWire upgrades (apt or dnf)

set -euo pipefail

NAME=pipewire-codec-ssc
ENC_REPO=https://github.com/WillyBilly06/samsung-ssc-encoder
ENC_COMMIT=94f1896f1b80830554b0cc8deec47ab04130e19f
HERE=$(cd "$(dirname "$0")" && pwd)

SRC=/usr/src/$NAME
LIB=/usr/lib/$NAME
APT_HOOK=/etc/apt/apt.conf.d/99-$NAME
DNF4_HOOK=/etc/dnf/plugins/post-transaction-actions.d/$NAME.action
DNF5_HOOK=/etc/dnf/libdnf5-plugins/actions.d/$NAME.actions

[ "$(id -u)" -eq 0 ] || { echo "run as root: sudo $0 $*" >&2; exit 1; }

if [ "${1:-}" = "--uninstall" ]; then
	for d in /usr/lib/spa-0.2/bluez5 /usr/lib64/spa-0.2/bluez5 /usr/lib/*/spa-0.2/bluez5; do
		rm -f "$d/libspa-codec-bluez5-lc3plus.so"
	done
	rm -rf "$SRC" "$LIB" /var/cache/$NAME
	rm -f "$APT_HOOK" "$DNF4_HOOK" "$DNF5_HOOK"
	echo "==> $NAME removed. Run: systemctl --user restart wireplumber"
	exit 0
fi

command -v pacman >/dev/null && echo "==> Arch Linux detected: packaging/arch/PKGBUILD is the better choice." >&2

# Sources
echo "==> installing sources to $SRC"
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
curl -fsSL "$ENC_REPO/archive/$ENC_COMMIT.tar.gz" | tar -xz -C "$tmp"
enc=$tmp/samsung-ssc-encoder-$ENC_COMMIT
rm -rf "$SRC"
install -Dm644 "$HERE/src/a2dp-codec-ssc.c" "$SRC/a2dp-codec-ssc.c"
install -Dm644 -t "$SRC/encoder/include" "$enc"/include/*.h
install -Dm644 -t "$SRC/encoder/src" "$enc"/src/*.c "$enc"/src/*.h
install -Dm644 "$enc/LICENSE" "$SRC/LICENSE.encoder"
install -Dm644 "$HERE/LICENSE" "$SRC/LICENSE"
install -Dm755 "$HERE/scripts/pipewire-codec-ssc-rebuild" "$LIB/rebuild"

# Package-manager hook
if command -v apt-get >/dev/null; then
	install -Dm644 "$HERE/packaging/debian/99-$NAME" "$APT_HOOK"
	echo "==> apt hook installed: $APT_HOOK"
elif command -v dnf5 >/dev/null; then
	install -Dm644 "$HERE/packaging/fedora/$NAME.actions" "$DNF5_HOOK"
	echo "==> dnf5 hook installed: $DNF5_HOOK (needs the libdnf5-plugin-actions package)"
elif command -v dnf >/dev/null; then
	install -Dm644 "$HERE/packaging/fedora/$NAME.action" "$DNF4_HOOK"
	echo "==> dnf hook installed: $DNF4_HOOK (needs python3-dnf-plugin-post-transaction-actions)"
else
	echo "==> no supported package manager hook; after PipeWire upgrades run: sudo $LIB/rebuild" >&2
fi

"$LIB/rebuild" --force
