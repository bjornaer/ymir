#!/bin/sh
# Installs the ymir command:
#
#   curl -fsSL https://raw.githubusercontent.com/bjornaer/ymir/main/install.sh | sh
#
# YMIR_INSTALL_DIR    where to put it (default ~/.local/bin)
# YMIR_DOWNLOAD_URL   the release to take it from (default the latest)
set -eu

fail() {
    echo "install.sh: $1" >&2
    exit 1
}

main() {
    dir=${YMIR_INSTALL_DIR:-$HOME/.local/bin}
    url=${YMIR_DOWNLOAD_URL:-https://github.com/bjornaer/ymir/releases/latest/download}

    case $(uname -s) in
        Darwin) os=darwin ;;
        Linux) os=linux ;;
        *) fail "no build for $(uname -s); see https://github.com/bjornaer/ymir/releases" ;;
    esac
    case $(uname -m) in
        x86_64 | amd64) arch=amd64 ;;
        arm64 | aarch64) arch=arm64 ;;
        *) fail "no build for $(uname -m)" ;;
    esac
    archive=ymir_${os}_$arch.tar.gz

    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    curl -fsSL "$url/$archive" -o "$tmp/$archive" || fail "cannot download $url/$archive"
    curl -fsSL "$url/checksums.txt" -o "$tmp/checksums.txt" || fail "cannot download $url/checksums.txt"

    want=$(grep " $archive\$" "$tmp/checksums.txt" | cut -d' ' -f1)
    if command -v sha256sum >/dev/null; then
        got=$(sha256sum "$tmp/$archive" | cut -d' ' -f1)
    else
        got=$(shasum -a 256 "$tmp/$archive" | cut -d' ' -f1)
    fi
    [ -n "$want" ] && [ "$got" = "$want" ] || fail "the checksum of $archive is wrong; nothing was installed"

    tar -xzf "$tmp/$archive" -C "$tmp"
    mkdir -p "$dir"
    mv "$tmp/ymir" "$dir/ymir"
    echo "installed $("$dir/ymir" version) in $dir"
    case :$PATH: in
        *":$dir:"*) ;;
        *) echo "$dir is not on your PATH; add it to run \`ymir\`" ;;
    esac
}

main # last, so that a download cut short runs nothing
