#!/bin/sh
# Installs styr into ~/.local/bin (or $PREFIX/bin). No root needed.
#   from a checkout or unpacked archive:  sh install.sh
#   straight from GitHub:
#     curl -fsSL https://raw.githubusercontent.com/pynezz/styr/main/install.sh | bash
#   with the GitHub CLI (the only way while the repository is private):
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

fail() {
	echo "styr: $1" >&2
	exit 1
}

checksum() {
	if command -v sha256sum >/dev/null; then
		sha256sum <"$1"
	else
		shasum -a 256 <"$1"
	fi | cut -d ' ' -f 1
}

matches() { # file, the SHA256SUMS that should list it as $asset
	want=$(grep " $asset\$" "$2" | cut -d ' ' -f 1)
	[ -n "$want" ] && [ "$(checksum "$1")" = "$want" ]
}

fetch() { # url, output file
	if command -v curl >/dev/null; then
		curl -fsSL -o "$2" "$1" 2>/dev/null
	elif command -v wget >/dev/null; then
		wget -qO "$2" "$1" 2>/dev/null
	else
		return 1
	fi
}

# Sets $tag. Takes the first of the list, because "latest" skips pre-releases.
find_newest() {
	tag=
	if fetch "https://api.github.com/repos/$repo/releases?per_page=1" "$tmp/releases.json"; then
		tag=$(tr ',' '\n' <"$tmp/releases.json" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)
	fi
	if [ -z "$tag" ] && command -v gh >/dev/null; then
		tag=$(gh release list --repo "$repo" --exclude-drafts --limit 1 --json tagName --jq '.[].tagName') || tag=
	fi
	[ -n "$tag" ]
}

download() { # name of a file in release $tag
	fetch "https://github.com/$repo/releases/download/$tag/$1" "$tmp/$1" && return
	command -v gh >/dev/null &&
		gh release download "$tag" --repo "$repo" --pattern "$1" --dir "$tmp" --clobber
}

path_hint() {
	case ":$PATH:" in
	*":$bindir:"*) ;;
	*) echo "Add it to your PATH:  export PATH=\"$bindir:\$PATH\"" ;;
	esac
}

# On a real terminal a shine sweeps across the logo (about half a second).
# Anywhere else it is plain text.
banner() { # version
	shiny=0
	if [ -t 1 ] && [ -z "${NO_COLOR:-}" ] && [ "${TERM:-dumb}" != dumb ]; then shiny=1; fi
	awk -v shiny="$shiny" -v version="${1:+v$1}" '
	function color(row, col, pos,   d) {
		d = col + row - pos # the shine leans like the y does
		if (d < 0) d = -d
		if (d < 1) return 231
		if (d < 3) return 229
		if (d < 4) return 221
		if (col >= 10 && col <= 15) return orange[row]
		return cream[row]
	}
	function draw(pos,   row, col, c, last, out) {
		for (row = 1; row <= NR; row++) {
			out = ""; last = -1
			for (col = 1; col <= length(art[row]); col++) {
				c = color(row, col, pos)
				if (c != last) out = out "\033[38;5;" c "m"
				out = out substr(art[row], col, 1)
				last = c
			}
			print out "\033[0m"
		}
	}
	BEGIN {
		split("220 220 214 208 208 202", orange, " ")
		split("230 230 230 223 223 180", cream, " ")
	}
	{ art[NR] = $0 }
	END {
		if (version != "") art[NR] = art[NR] "  " version
		if (!shiny) { for (i = 1; i <= NR; i++) print art[i]; exit }
		for (pos = -3; pos <= 42; pos += 3) {
			draw(pos)
			system("sleep 0.04 2>/dev/null") # also flushes the frame
			printf "\033[%dA", NR
		}
		draw(-99)
	}' <<'ART' || :
     _
 ___| |_ _   _ _ __
/ __| __| | | | '__|
\__ \ |_| |_| | | no hassle project management
|___/\__|\__, |_|
         |___/
ART
	echo
}

# The version is part of the banner, so find out what there is to install first.
if [ -n "$here" ] && [ -f "$here/dist/$asset" ]; then
	matches "$here/dist/$asset" "$here/dist/SHA256SUMS" || fail "checksum of $asset does not match, not installing"
	cp "$here/dist/$asset" "$tmp/styr"
	chmod 755 "$tmp/styr"
	banner "$("$tmp/styr" version 2>/dev/null | sed 's/^styr //')"
elif [ -n "$here" ] && command -v go >/dev/null; then
	# Always installs: unreleased changes still carry the last version number.
	banner "$(sed -n 's/^var version = "\(.*\)"$/\1/p' "$here/main.go")"
	echo "Building from source..."
	(cd "$here" && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$tmp/styr" .)
else
	missing="from github.com/$repo (tried curl/wget, then gh)"
	find_newest || fail "could not find a release $missing"
	banner "${tag#v}"
	download SHA256SUMS || fail "could not download SHA256SUMS $missing"
	if [ -x "$bindir/styr" ] && matches "$bindir/styr" "$tmp/SHA256SUMS"; then
		echo -e "You already have the latest version. Exiting."
		path_hint
		exit 0
	fi
	echo "Downloading $tag..."
	download "$asset" || fail "could not download $asset $missing"
	matches "$tmp/$asset" "$tmp/SHA256SUMS" || fail "checksum of $asset does not match, not installing"
	mv "$tmp/$asset" "$tmp/styr"
fi

mkdir -p "$bindir"
chmod 755 "$tmp/styr"
mv "$tmp/styr" "$bindir/styr"

echo "Installed $bindir/styr"
echo "A free and standalone plug-n-play project management software."
path_hint
echo "Next, in any folder:  styr"
