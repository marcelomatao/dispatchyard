#!/usr/bin/env bash
# Writes the Homebrew formula of one release (plan task P5-01) to stdout:
#
#   scripts/homebrew-formula.sh VERSION CHECKSUMS [BASE_URL]
#
# VERSION has no v in front, CHECKSUMS is the release's checksums.txt, and
# BASE_URL is where the archives are, the GitHub release when it is left out.
set -euo pipefail

if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
  echo "usage: scripts/homebrew-formula.sh VERSION CHECKSUMS [BASE_URL]" >&2
  exit 2
fi
version="$1" checksums="$2"
base="${3:-https://github.com/marcelomatao/dispatchyard/releases/download/v$version}"
case "$version" in
  *[!0-9A-Za-z.+-]* | v* | "") echo "homebrew-formula.sh: $version is not a version" >&2; exit 2 ;;
esac

# block OS ARCH prints the archive's url and sha256 lines.
block() {
  local file="dispatchyard_${version}_$1_$2.tar.gz" sum
  sum="$(awk -v f="$file" '$2 == f || $2 == "*" f { print $1 }' "$checksums")"
  if ! [[ "$sum" =~ ^[0-9a-f]{64}$ ]]; then
    echo "homebrew-formula.sh: $checksums has no sha256 of $file" >&2
    exit 1
  fi
  printf '      url "%s/%s"\n      sha256 "%s"\n' "$base" "$file" "$sum"
}
darwin_arm="$(block darwin arm64)" darwin_amd="$(block darwin amd64)"
linux_arm="$(block linux arm64)" linux_amd="$(block linux amd64)"

cat <<RUBY
class Dispatchyard < Formula
  desc "Broker between AI agents and the machines and people they depend on"
  homepage "https://github.com/marcelomatao/dispatchyard"
  version "$version"
  license "Apache-2.0"

  on_macos do
    on_arm do
$darwin_arm
    end
    on_intel do
$darwin_amd
    end
  end

  on_linux do
    on_arm do
$linux_arm
    end
    on_intel do
$linux_amd
    end
  end

  def install
    bin.install "dispatchyard"
  end

  service do
    run [opt_bin/"dispatchyard", "up"]
    keep_alive crashed: true
  end

  def caveats
    <<~TEXT
      Start your broker with:
        dispatchyard up
      or keep it running with:
        brew services start dispatchyard
    TEXT
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/dispatchyard version")
  end
end
RUBY
