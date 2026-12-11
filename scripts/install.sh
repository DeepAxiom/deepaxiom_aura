#!/bin/sh
# Install the aura binary from a GitHub release.
#
#   curl -fsSL https://raw.githubusercontent.com/DeepAxiom/deepaxiom_aura/main/scripts/install.sh | sh
#
# What it does, in order, and it stops at the first thing that fails:
#
#   1. works out the platform (linux or darwin, amd64 or arm64)
#   2. downloads that one binary and the release's SHA256SUMS
#   3. if cosign is installed, checks that SHA256SUMS was signed by this
#      repository's release workflow; if it is not installed, says so in so
#      many words and carries on with the checksum alone
#   4. checks the binary against SHA256SUMS
#   5. puts it at $AURA_INSTALL_DIR/aura (default ~/.local/bin)
#
# It installs the version written below unless AURA_VERSION says otherwise. The
# version is a line in this file rather than "whatever is latest" on purpose:
# what a command installs should not be able to change without a commit.
#
# Nothing here needs root, and nothing is written outside the install
# directory and a temporary directory that is removed on the way out.
#
#   AURA_VERSION=v0.4.0       another release
#   AURA_INSTALL_DIR=/opt/bin another place
#   AURA_REQUIRE_SIGNATURE=1  fail, rather than warn, when cosign is missing
set -eu

VERSION="${AURA_VERSION:-v0.5.0}"
REPO="DeepAxiom/deepaxiom_aura"
DIR="${AURA_INSTALL_DIR:-$HOME/.local/bin}"
WORKFLOW_IDENTITY="^https://github.com/${REPO}/.github/workflows/release.yml@.*$"
OIDC_ISSUER="https://token.actions.githubusercontent.com"

say() { printf '%s\n' "$*"; }
die() { printf 'install: %s\n' "$*" >&2; exit 1; }

case "$VERSION" in
  v[0-9]*.[0-9]*.[0-9]*) ;;
  *) die "AURA_VERSION must look like v0.5.0, not '$VERSION'" ;;
esac

case "$(uname -s)" in
  Linux)  os=linux ;;
  Darwin) os=darwin ;;
  *) die "no binary for $(uname -s) here; on Windows use scripts/install.ps1" ;;
esac
case "$(uname -m)" in
  x86_64|amd64)  arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) die "no binary for $(uname -m); the release has amd64 and arm64" ;;
esac

if command -v curl >/dev/null 2>&1; then
  fetch() { curl -fsSL --proto '=https' --tlsv1.2 -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
  fetch() { wget -q --https-only -O "$2" "$1"; }
else
  die "needs curl or wget"
fi

if command -v sha256sum >/dev/null 2>&1; then
  sha256() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
  sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }
else
  die "needs sha256sum or shasum to check what it downloaded"
fi

asset="aura-${os}-${arch}"
base="https://github.com/${REPO}/releases/download/${VERSION}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT INT TERM

say "aura ${VERSION} for ${os}/${arch}"
fetch "${base}/${asset}" "${tmp}/${asset}" \
  || die "could not download ${base}/${asset} (is there a ${VERSION} release?)"
fetch "${base}/SHA256SUMS" "${tmp}/SHA256SUMS" \
  || die "could not download SHA256SUMS for ${VERSION}"

# The signature first: a checksum only proves the file matches a list, and the
# list came from the same place the file did.
if command -v cosign >/dev/null 2>&1; then
  fetch "${base}/SHA256SUMS.sig" "${tmp}/SHA256SUMS.sig" || die "could not download SHA256SUMS.sig"
  fetch "${base}/SHA256SUMS.pem" "${tmp}/SHA256SUMS.pem" || die "could not download SHA256SUMS.pem"
  cosign verify-blob \
    --certificate-identity-regexp "$WORKFLOW_IDENTITY" \
    --certificate-oidc-issuer "$OIDC_ISSUER" \
    --signature "${tmp}/SHA256SUMS.sig" \
    --certificate "${tmp}/SHA256SUMS.pem" \
    "${tmp}/SHA256SUMS" >/dev/null 2>"${tmp}/cosign.err" \
    || { cat "${tmp}/cosign.err" >&2; die "SHA256SUMS is not signed by this repository's release workflow; nothing was installed"; }
  say "  signature   SHA256SUMS was signed by ${REPO}'s release workflow"
elif [ "${AURA_REQUIRE_SIGNATURE:-0}" = "1" ]; then
  die "cosign is not installed and AURA_REQUIRE_SIGNATURE=1; nothing was installed"
else
  say "  signature   NOT CHECKED: cosign is not installed, so who built this file was not verified"
  say "              (https://github.com/${REPO}/blob/main/SECURITY.md#verifying-a-release)"
fi

want="$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1 }' "${tmp}/SHA256SUMS")"
[ -n "$want" ] || die "SHA256SUMS for ${VERSION} does not list ${asset}"
got="$(sha256 "${tmp}/${asset}")"
[ "$want" = "$got" ] || die "checksum mismatch for ${asset}: SHA256SUMS says ${want}, the download is ${got}; nothing was installed"
say "  checksum    ${got}"

mkdir -p "$DIR"
chmod +x "${tmp}/${asset}"
mv "${tmp}/${asset}" "${DIR}/aura"
say "  installed   ${DIR}/aura"

case ":${PATH}:" in
  *":${DIR}:"*) say ""; say "Try it:  aura demo" ;;
  *)
    say ""
    case "$DIR" in
      /*)
        say "${DIR} is not on your PATH. Either add it:"
        say "  export PATH=\"${DIR}:\$PATH\""
        say "or run it by its path:  ${DIR}/aura demo"
        ;;
      # A relative directory is only right from here, so it is not something
      # to put on a PATH.
      *) say "Run it from this directory by its path:  ${DIR}/aura demo" ;;
    esac
    ;;
esac
