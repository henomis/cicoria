#!/bin/sh
# Installs cicoria from its releases on GitHub:
#
#   curl -fsSL https://simonevellei.com/cicoria/install.sh | sh
#
# CICORIA_VERSION picks a release, such as v0.0.4, instead of the latest.
# CICORIA_INSTALL_DIR is where the binary goes, instead of ~/.local/bin.

set -eu

repo="https://github.com/henomis/cicoria"
docs="https://simonevellei.com/cicoria/docs.html"

fail() {
	echo "cicoria: $*" >&2
	exit 1
}

# Everything runs from a function, so that a script cut short while it was
# downloaded does nothing.
main() {
	command -v curl >/dev/null || fail "curl is needed to download it"
	command -v tar >/dev/null || fail "tar is needed to unpack it"

	# The archives are named as "uname" names the system and the processor.
	os=$(uname -s)
	arch=$(uname -m)
	case "$arch" in
	amd64) arch=x86_64 ;;
	aarch64) arch=arm64 ;;
	esac
	# A terminal under Rosetta reports x86_64 on Apple Silicon: take the
	# native build.
	if [ "$os" = Darwin ] && [ "$arch" = x86_64 ] &&
		[ "$(sysctl -n hw.optional.arm64 2>/dev/null)" = 1 ]; then
		arch=arm64
	fi
	case "${os}_${arch}" in
	Linux_x86_64 | Linux_arm64 | Darwin_x86_64 | Darwin_arm64) ;;
	*) fail "there is no release for $os on $arch: build it with 'go install github.com/henomis/cicoria@latest'" ;;
	esac

	# The page of the latest release leads to the one of its tag.
	version=${CICORIA_VERSION:-}
	if [ -z "$version" ]; then
		url=$(curl -fsSL -o /dev/null -w '%{url_effective}' "$repo/releases/latest") ||
			fail "could not find the latest release"
		version=${url##*/}
	fi
	case "$version" in
	v[0-9]*) ;;
	*) fail "'$version' is not a release: one is named like v0.0.4" ;;
	esac

	dir=${CICORIA_INSTALL_DIR:-$HOME/.local/bin}

	# What is installed already, so the end can say it was updated.
	old=""
	if [ -x "$dir/cicoria" ]; then
		old=$("$dir/cicoria" -version 2>/dev/null | awk '{ print $2 }') || old=""
	fi
	if [ "$old" = "$version" ]; then
		echo "cicoria $version is installed already in $dir"
		next_steps
		return
	fi
	archive="cicoria_${os}_${arch}.tar.gz"
	sums="cicoria_${version#v}_checksums.txt"
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 130' INT TERM

	echo "downloading cicoria $version for $os on $arch"
	curl -fsSL -o "$tmp/$archive" "$repo/releases/download/$version/$archive" ||
		fail "could not download $archive of $version"
	curl -fsSL -o "$tmp/$sums" "$repo/releases/download/$version/$sums" ||
		fail "could not download the checksums of $version"

	# What was downloaded must be what was released.
	want=$(awk -v name="$archive" '$2 == name { print $1 }' "$tmp/$sums")
	if command -v sha256sum >/dev/null; then
		got=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
	elif command -v shasum >/dev/null; then
		got=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
	else
		fail "sha256sum or shasum is needed to check the download"
	fi
	[ -n "$want" ] && [ "$want" = "$got" ] || fail "the checksum of $archive is wrong: nothing was installed"

	tar -xzf "$tmp/$archive" -C "$tmp" cicoria
	mkdir -p "$dir"
	# Moved into place in one step, so that a cicoria that is running keeps
	# the file it was started from.
	cp "$tmp/cicoria" "$dir/.cicoria.new"
	chmod 755 "$dir/.cicoria.new"
	mv "$dir/.cicoria.new" "$dir/cicoria"

	case "$old" in
	"") echo "installed cicoria $version in $dir" ;;
	*) echo "updated cicoria from $old to $version in $dir" ;;
	esac
	next_steps
}

# What the user still needs, and how to start.
next_steps() {
	case ":$PATH:" in
	*":$dir:"*) cmd=cicoria ;;
	*)
		cmd="$dir/cicoria"
		echo
		echo "$dir is not on your PATH. To add it:"
		case "${SHELL:-}" in
		*/zsh) echo "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.zshrc" ;;
		*/bash) echo "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.bashrc" ;;
		*/fish) echo "  fish_add_path $dir" ;;
		*) echo "  add $dir to PATH in your shell's startup file" ;;
		esac
		echo "then open a new terminal."
		;;
	esac

	command -v git >/dev/null || {
		echo
		echo "git is missing: cicoria needs it to show changes and make worktrees."
	}

	found=""
	for a in claude codex copilot grok; do
		command -v "$a" >/dev/null && found="$found $a"
	done
	echo
	if [ -n "$found" ]; then
		echo "agents found:$found"
	else
		echo "no agent found: install Claude Code, Codex CLI, Copilot CLI or Grok CLI first."
		echo "other agents work too: $docs#agents"
	fi

	echo
	echo "start it in a project:"
	echo "  cd your-project && $cmd"
}

main
