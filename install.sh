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

fetch() { # url, output file
	if command -v curl >/dev/null; then
		curl -fsSL -o "$2" "$1" 2>/dev/null
	elif command -v wget >/dev/null; then
		wget -qO "$2" "$1" 2>/dev/null
	else
		return 1
	fi
}

# Both take the newest release from the list: "latest" skips pre-releases.
download_plain() {
	fetch "https://api.github.com/repos/$repo/releases?per_page=1" "$tmp/releases.json" || return 1
	tag=$(tr ',' '\n' <"$tmp/releases.json" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)
	[ -n "$tag" ] || return 1
	fetch "https://github.com/$repo/releases/download/$tag/$asset" "$tmp/$asset" &&
		fetch "https://github.com/$repo/releases/download/$tag/SHA256SUMS" "$tmp/SHA256SUMS"
}

download_gh() {
	command -v gh >/dev/null || return 1
	tag=$(gh release list --repo "$repo" --exclude-drafts --limit 1 --json tagName --jq '.[].tagName') || return 1
	[ -n "$tag" ] || return 1
	gh release download "$tag" --repo "$repo" --pattern "$asset" --pattern SHA256SUMS --dir "$tmp" --clobber
}

# On a real terminal a shine sweeps across the logo (about half a second).
# Anywhere else it is plain text.
banner() {
	shiny=0
	if [ -t 1 ] && [ -z "${NO_COLOR:-}" ] && [ "${TERM:-dumb}" != dumb ]; then shiny=1; fi
	awk -v shiny="$shiny" '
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
		if (!shiny) { for (i = 1; i <= NR; i++) print art[i]; exit }
		for (pos = -3; pos <= 36; pos += 3) {
			draw(pos)
			system("sleep 0.04 2>/dev/null") # also flushes the frame
			printf "\033[%dA", NR
		}
		draw(-99)
	}' <<'ART' || :
     _
 ___| |_ _   _ _ __
/ __| __| | | | '__|
\__ \ |_| |_| | |
|___/\__|\__, |_|
         |___/   no hassle.
ART
	echo
}

banner
if [ -n "$here" ] && [ -f "$here/dist/$asset" ]; then
	verify "$here/dist"
	cp "$here/dist/$asset" "$tmp/styr"
elif [ -n "$here" ] && command -v go >/dev/null; then
	echo "Building from source..."
	(cd "$here" && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$tmp/styr" .)
else
	echo "Downloading the newest release..."
	download_plain || download_gh || {
		echo "styr: could not download $asset from github.com/$repo (tried curl/wget, then gh)" >&2
		exit 1
	}
	verify "$tmp"
	cp "$tmp/$asset" "$tmp/styr"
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
