#!/usr/bin/env bash
# Builds dist/Solo-x86_64.AppImage: the Go app. Claude Code isn't bundled: Solo runs the user's own (see
# agent.FindClaude).
# Needs go, mksquashfs and readelf. The AppImage runtime is downloaded once into
# ~/.cache/solo-build, or taken from $APPIMAGE_RUNTIME.
# A release build (VERSION set) says in its update information that its updates are the AppImage of
# Solo's latest GitHub release, so that an app store such as uas updates it. A local build says
# nothing, so that one is not replaced by a release.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"
app_id=io.github.tyler_builds.solo
dist=$root/dist
appdir=$dist/Solo.AppDir
out=$dist/Solo${VERSION:+-$VERSION}-x86_64.AppImage

runtime=${APPIMAGE_RUNTIME:-$HOME/.cache/solo-build/runtime-x86_64}
if [ ! -f "$runtime" ]; then
	mkdir -p "$(dirname "$runtime")"
	curl -fsSL -o "$runtime.part" \
		https://github.com/AppImage/type2-runtime/releases/download/continuous/runtime-x86_64
	mv "$runtime.part" "$runtime"
fi

if [ ! -f internal/remote/bundle/files/worker.js ]; then
	echo "note: building without the relay and the web client (scripts/bundle.sh makes them):" >&2
	echo "      this Solo can use a relay that is already set up, and can't set one up" >&2
fi
echo "building solo"
rm -rf "$appdir"
mkdir -p "$appdir/usr/bin" "$appdir/usr/share/applications" "$appdir/usr/share/icons/hicolor/256x256/apps"
# The version Settings shows (scripts/version.sh).
CGO_ENABLED=0 go build -trimpath \
	-ldflags "-s -w -X github.com/tyler-builds/solo/internal/version.Version=$(scripts/version.sh)" \
	-o "$appdir/usr/bin/solo" ./cmd/solo

cp cmd/solo/icon.png "$appdir/usr/share/icons/hicolor/256x256/apps/$app_id.png"
cp "$appdir/usr/share/icons/hicolor/256x256/apps/$app_id.png" "$appdir/$app_id.png"
ln -s "$app_id.png" "$appdir/.DirIcon"

cat >"$appdir/usr/share/applications/$app_id.desktop" <<EOF
[Desktop Entry]
Type=Application
Name=Solo
Comment=Code with Claude agents
Exec=solo
Icon=$app_id
Categories=Development;
Terminal=false
StartupWMClass=$app_id
EOF
ln -s "usr/share/applications/$app_id.desktop" "$appdir/$app_id.desktop"

cat >"$appdir/AppRun" <<'EOF'
#!/bin/sh
here=$(dirname "$(readlink -f "$0")")
exec "$here/usr/bin/solo" "$@"
EOF
chmod +x "$appdir/AppRun"

echo "packing"
rm -f "$out" "$dist/solo.squashfs"
mksquashfs "$appdir" "$dist/solo.squashfs" -root-owned -noappend -comp zstd -quiet
cat "$runtime" "$dist/solo.squashfs" >"$out"
chmod +x "$out"

if [ -n "${VERSION:-}" ]; then
	# The runtime keeps the update information in its .upd_info section, zeroed. The runtime comes first in
	# the AppImage, so the section is at the same offset there.
	info="gh-releases-direct|tyler-builds|solo|latest|Solo-*-x86_64.AppImage"
	read -r offset size < <(readelf -S -W "$runtime" |
		sed -n 's/.*\] \.upd_info  *PROGBITS  *[0-9a-f]*  *\([0-9a-f]*\)  *\([0-9a-f]*\) .*/\1 \2/p')
	if [ -z "${offset:-}" ] || [ "${#info}" -ge $((16#$size)) ]; then
		echo "the AppImage runtime has no .upd_info section that fits the update information" >&2
		exit 1
	fi
	printf '%s' "$info" | dd of="$out" bs=1 seek=$((16#$offset)) conv=notrunc status=none
fi
rm "$dist/solo.squashfs"
echo "$out ($(du -h "$out" | cut -f1))"
