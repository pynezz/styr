#!/bin/sh
# Installs styr into ~/.local/bin (or $PREFIX/bin). Uses the bundled binary for
# this machine, or builds from source when there is none. No root needed.
set -eu

here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
bindir=${PREFIX:-$HOME/.local}/bin

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case $(uname -m) in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) arch=unknown ;;
esac

mkdir -p "$bindir"
prebuilt=$here/dist/styr-$os-$arch
if [ -f "$prebuilt" ]; then
	if [ -f "$here/dist/SHA256SUMS" ] && command -v sha256sum >/dev/null; then
		(cd "$here/dist" && grep " styr-$os-$arch\$" SHA256SUMS | sha256sum -c --quiet -)
	fi
	cp "$prebuilt" "$bindir/styr.tmp"
elif command -v go >/dev/null; then
	echo "No binary for $os/$arch, building from source..."
	(cd "$here" && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$bindir/styr.tmp" .)
else
	echo "styr: no binary for $os/$arch and Go is not installed" >&2
	exit 1
fi
chmod 755 "$bindir/styr.tmp"
mv "$bindir/styr.tmp" "$bindir/styr"

echo "Installed $bindir/styr"
case ":$PATH:" in
*":$bindir:"*) ;;
*) echo "Add it to your PATH:  export PATH=\"$bindir:\$PATH\"" ;;
esac
echo "Next, in any project:  styr init && styr"
