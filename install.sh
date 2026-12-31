#!/bin/sh
# Installs styr into ~/.local/bin (or $PREFIX/bin). No root needed.
#   from a checkout or unpacked archive:  sh install.sh
#   straight from GitHub (needs `gh auth login` while the repository is private):
#     gh api repos/pynezz/styr/contents/install.sh -H 'Accept: application/vnd.github.raw' | sh
set -eu

repo=pynezz/styr
bindir=${PREFIX:-$HOME/.local}/bin

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case $(uname -m) in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) arch=unknown ;;
esac
asset=styr-$os-$arch

# Local files are only trusted when this script is run from the styr tree. Piped
# into a shell, the current directory could be anyone's.
here=
case $0 in
*install.sh)
	here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
	grep -q "^module github.com/$repo\$" "$here/go.mod" 2>/dev/null || here=
	;;
esac

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

verify() { # directory holding $asset and SHA256SUMS
	(
		cd "$1"
		line=$(grep " $asset\$" SHA256SUMS) || exit 1
		if command -v sha256sum >/dev/null; then
			echo "$line" | sha256sum -c - >/dev/null
		else
			echo "$line" | shasum -a 256 -c - >/dev/null
		fi
	) || {
		echo "styr: checksum of $asset does not match, not installing" >&2
		exit 1
	}
}

if [ -n "$here" ] && [ -f "$here/dist/$asset" ]; then
	verify "$here/dist"
	cp "$here/dist/$asset" "$tmp/styr"
elif [ -n "$here" ] && command -v go >/dev/null; then
	echo "Building from source..."
	(cd "$here" && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$tmp/styr" .)
elif command -v gh >/dev/null; then
	echo "Downloading the latest release..."
	gh release download --repo "$repo" --pattern "$asset" --pattern SHA256SUMS --dir "$tmp"
	verify "$tmp"
	cp "$tmp/$asset" "$tmp/styr"
else
	echo "styr: need the GitHub CLI (gh) to download a release, or Go to build from a checkout" >&2
	exit 1
fi

mkdir -p "$bindir"
chmod 755 "$tmp/styr"
mv "$tmp/styr" "$bindir/styr"

echo "Installed $bindir/styr"
case ":$PATH:" in
*":$bindir:"*) ;;
*) echo "Add it to your PATH:  export PATH=\"$bindir:\$PATH\"" ;;
esac
echo "Next, in any project:  styr init && styr"
