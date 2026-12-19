#!/bin/sh
# Builds everything a release holds into dist/. .github/workflows/release.yml runs
# it on every push, and publishes the result when a tag is pushed.
set -eu
cd "$(dirname "$0")"

version=$(go run ./cmd/ymir version | cut -d' ' -f2)
if [ "${GITHUB_REF_TYPE:-}" = tag ] && [ "$GITHUB_REF_NAME" != "v$version" ]; then
    echo "release.sh: the tag is $GITHUB_REF_NAME, and cmd/ymir says $version" >&2
    exit 1
fi
url=${YMIR_DOWNLOAD_URL:-https://github.com/bjornaer/ymir/releases/download/v$version}

rm -rf dist
mkdir dist
for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64; do
    os=${target%/*} arch=${target#*/} exe=ymir
    [ "$os" = windows ] && exe=ymir.exe
    # No cgo: it would need a C compiler for each target, and would turn off the
    # deadlock detection of the Go runtime.
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags="-s -w" -o "dist/$exe" ./cmd/ymir
    # The names have no version, so that releases/latest/download/ has fixed URLs.
    tar -czf "dist/ymir_${os}_$arch.tar.gz" -C dist "$exe" -C .. LICENSE
    rm "dist/$exe"
done

sha256() { if command -v sha256sum >/dev/null; then sha256sum "$@"; else shasum -a 256 "$@"; fi; }
(cd dist && sha256 ./*.tar.gz | sed 's, \./, ,' >checksums.txt)
sum() { grep " ymir_$1.tar.gz\$" dist/checksums.txt | cut -d' ' -f1; }

# The Homebrew formula, to copy to Formula/ymir.rb in bjornaer/homebrew-ymir.
{
    cat <<EOF
class Ymir < Formula
  desc "Statically typed language with a linearly typed quantum fragment"
  homepage "https://github.com/bjornaer/ymir"
  version "$version"
  license "MIT"

EOF
    for os in darwin linux; do
        [ $os = darwin ] && echo "  on_macos do" || echo "  on_linux do"
        for arch in arm64 amd64; do
            [ $arch = arm64 ] && echo "    on_arm do" || echo "    on_intel do"
            echo "      url \"$url/ymir_${os}_$arch.tar.gz\""
            echo "      sha256 \"$(sum ${os}_$arch)\""
            echo "    end"
        done
        echo "  end"
    done
    cat <<'EOF'

  def install
    bin.install "ymir"
  end

  test do
    (testpath/"hello.ymr").write <<~YMIR
      module hello

      func main() {
          print("hello")
      }
    YMIR
    assert_equal "hello\n", shell_output("#{bin}/ymir run hello.ymr")
  end
end
EOF
} >dist/ymir.rb
ls -l dist
