#!/usr/bin/env bash

# install.sh - GoDoctor Installer
# 1. Downloads prebuilt release binary (verified via checksums.txt) or compiles via 'go install' (--build)
# 2. Automatically executes 'godoctor install' to configure MCP server and Agent Skills

set -euo pipefail

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
BOLD='\033[1m'
NC='\033[0m' # No Color

REPO="danicat/godoctor"
VERSION="latest"
BUILD_FROM_SOURCE="false"
INIT_ARGS=()

print_usage() {
  cat << 'EOF'
GoDoctor Installer

Usage:
  install.sh [components] [options]
  curl -fsSL https://raw.githubusercontent.com/danicat/godoctor/main/install.sh | bash -s -- [components] [options]

Components (default: all):
  --mcp                    Register the MCP server in mcp_config.json
  --skills                 Unpack embedded skills (@godoctor, @selene, @testquery)

Options:
  -g, --global             Initialize in global user config (Default: ~/.gemini/config)
  -w, --workspace          Initialize in workspace scope (.agents/)
  -v, --version <v>        Target GoDoctor release version (Default: latest)
      --build              Build from source via 'go install' instead of prebuilt binary
  -f, --force              Force overwrite of existing skill files
  -q, --quiet              Quiet / script-friendly output
  -c, --config <path>      Explicit path to mcp_config.json
  -s, --skills-dir <dir>   Explicit directory for skills installation
  -h, --help               Show this help message

Examples:
  ./install.sh                      # Install binary + configure MCP & Skills globally
  ./install.sh -w                   # Install binary + configure MCP & Skills in workspace (.agents/)
  ./install.sh --mcp                # Install binary + configure MCP server only
  ./install.sh --skills             # Install binary + configure Skills only
  ./install.sh --build              # Explicitly build from source via 'go install'
EOF
}

# Parse installer arguments
while [[ $# -gt 0 ]]; do
  case "$1" in
    -h|--help)
      print_usage
      exit 0
      ;;
    --build)
      BUILD_FROM_SOURCE="true"
      shift
      ;;
    -v|--version)
      if [[ $# -lt 2 ]] || [[ -z "$2" ]]; then
        echo -e "${RED}❌ Error: --version requires a version value (for example, v0.35.5 or latest).${NC}" >&2
        exit 1
      fi
      VERSION="$2"
      shift 2
      ;;
    *)
      INIT_ARGS+=("$1")
      shift
      ;;
  esac
done

SEMVER_RE='^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'
if [ "${VERSION}" != "latest" ] && [[ ! "${VERSION}" =~ ${SEMVER_RE} ]]; then
  echo -e "${RED}❌ Error: Invalid --version value '${VERSION}' (expected 'latest' or SemVer like 'v0.35.5').${NC}" >&2
  exit 1
fi

echo -e "${BLUE}===============================================${NC}"
echo -e "${BLUE}         GoDoctor Installer                    ${NC}"
echo -e "${BLUE}===============================================${NC}"
echo -e "Version: ${BOLD}${VERSION}${NC}"
echo ""

# Determine target install directory for binary
GOPATH_BIN=""
if command -v go &> /dev/null; then
  GOBIN="$(go env GOBIN)"
  if [ -n "${GOBIN}" ]; then
    INSTALL_BIN_DIR="${GOBIN}"
  else
    INSTALL_BIN_DIR="$(go env GOPATH)/bin"
  fi
else
  INSTALL_BIN_DIR="${HOME}/.local/bin"
fi

mkdir -p "${INSTALL_BIN_DIR}"
BIN_PATH="${INSTALL_BIN_DIR}/godoctor"

# 1. Download prebuilt release binary and verify SHA-256 against checksums.txt
if [ "${BUILD_FROM_SOURCE}" != "true" ]; then
  OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
  ARCH="$(uname -m)"
  case "${ARCH}" in
    x86_64|amd64) ARCH="amd64" ;;
    arm64|aarch64) ARCH="arm64" ;;
    *) ARCH="" ;;
  esac

  if [ -z "${ARCH}" ] || [[ ! "${OS}" =~ ^(darwin|linux)$ ]]; then
    echo -e "${RED}❌ Error: Unsupported OS (${OS}) or Architecture (${ARCH}).${NC}" >&2
    echo -e "   Please build from source using: ${BOLD}curl -fsSL ... | bash -s -- --build${NC}" >&2
    exit 1
  fi

  if [ "${VERSION}" = "latest" ]; then
    LATEST_URL="$(curl --proto '=https' --tlsv1.2 -fsSL -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest")" || {
      echo -e "${RED}❌ Error: Failed to resolve latest release version for ${REPO}.${NC}" >&2
      echo -e "   To build from source instead, re-run with: ${BOLD}--build${NC}" >&2
      exit 1
    }
    TAG="${LATEST_URL##*/}"
    CLEAN_VER="${TAG#v}"
    if [ -z "${CLEAN_VER}" ] || [ "${TAG}" = "releases" ] || [ "${TAG}" = "latest" ] || [[ ! "${CLEAN_VER}" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
      echo -e "${RED}❌ Error: Could not determine valid latest release tag from ${LATEST_URL}.${NC}" >&2
      exit 1
    fi
  else
    CLEAN_VER="${VERSION#v}"
  fi

  ASSET_NAME="godoctor-v${CLEAN_VER}-${OS}-${ARCH}"
  BASE_URL="https://github.com/${REPO}/releases/download/v${CLEAN_VER}"
  RELEASE_URL="${BASE_URL}/${ASSET_NAME}"
  CHECKSUMS_URL="${BASE_URL}/checksums.txt"

  echo -e "📦 ${BLUE}[Binary] Fetching ${ASSET_NAME} (v${CLEAN_VER})...${NC}"

  TMP_DIR="$(mktemp -d)"
  trap 'rm -rf "${TMP_DIR}"' EXIT
  BIN_TMP="${TMP_DIR}/${ASSET_NAME}"
  CHECKSUMS_TMP="${TMP_DIR}/checksums.txt"

  if ! curl --proto '=https' --tlsv1.2 -fsSL "${RELEASE_URL}" -o "${BIN_TMP}" 2>/dev/null; then
    echo -e "${RED}❌ Error: Failed to download prebuilt release binary ${ASSET_NAME}.${NC}" >&2
    echo -e "   URL: ${RELEASE_URL}" >&2
    echo "" >&2
    echo -e "   To build from source instead, re-run with: ${BOLD}--build${NC}" >&2
    exit 1
  fi

  if ! curl --proto '=https' --tlsv1.2 -fsSL "${CHECKSUMS_URL}" -o "${CHECKSUMS_TMP}" 2>/dev/null; then
    echo -e "${RED}❌ Error: Failed to download checksums.txt for SHA-256 verification.${NC}" >&2
    echo -e "   URL: ${CHECKSUMS_URL}" >&2
    exit 1
  fi

  EXPECTED_SHA="$(awk -v target="${ASSET_NAME}" '{
    f = $2
    sub(/^\*/, "", f)
    if (f == target) { print $1; exit }
  }' "${CHECKSUMS_TMP}")"

  if [ -z "${EXPECTED_SHA}" ] || [[ ! "${EXPECTED_SHA}" =~ ^[0-9a-fA-F]{64}$ ]]; then
    echo -e "${RED}❌ Error: No valid SHA-256 checksum entry found for ${ASSET_NAME} in checksums.txt.${NC}" >&2
    exit 1
  fi

  if command -v sha256sum &> /dev/null; then
    ACTUAL_SHA="$(sha256sum "${BIN_TMP}" | awk '{print $1}')"
  elif command -v shasum &> /dev/null; then
    ACTUAL_SHA="$(shasum -a 256 "${BIN_TMP}" | awk '{print $1}')"
  else
    echo -e "${RED}❌ Error: Neither 'sha256sum' nor 'shasum' is available to verify binary integrity.${NC}" >&2
    exit 1
  fi

  if [ "${ACTUAL_SHA}" != "${EXPECTED_SHA}" ]; then
    echo -e "${RED}❌ Error: SHA-256 checksum mismatch for ${ASSET_NAME}!${NC}" >&2
    echo -e "   Expected: ${EXPECTED_SHA}" >&2
    echo -e "   Actual:   ${ACTUAL_SHA}" >&2
    exit 1
  fi

  chmod +x "${BIN_TMP}"
  mv "${BIN_TMP}" "${BIN_PATH}"
  echo -e "  ${GREEN}✓ Verified SHA-256 and installed to ${BIN_PATH}${NC}"
  rm -rf "${TMP_DIR}"

else
  # 2. Build from source (Explicitly requested via --build)
  echo -e "🔨 ${BLUE}[Binary] Compiling from source via 'go install'...${NC}"
  if ! command -v go &> /dev/null; then
    echo -e "${RED}❌ Error: 'go' toolchain is required to build from source.${NC}" >&2
    exit 1
  fi

  INSTALL_TARGET="github.com/${REPO}/cmd/godoctor@${VERSION}"
  go install "${INSTALL_TARGET}"
  if [ -f "${BIN_PATH}" ]; then
    echo -e "  ${GREEN}✓ Installed to ${BIN_PATH}${NC}"
  else
    echo -e "${RED}❌ Error: Binary not found at ${BIN_PATH} after go install.${NC}" >&2
    exit 1
  fi
fi

# 3. Check if binary directory is in PATH
if ! command -v godoctor &> /dev/null; then
  echo -e "${YELLOW}⚠️  Note: '${INSTALL_BIN_DIR}' is not currently in your \$PATH.${NC}"
  echo "  Add it to your shell profile (~/.zshrc or ~/.bashrc):"
  echo -e "  ${BLUE}export PATH=\"${INSTALL_BIN_DIR}:\$PATH\"${NC}"
  echo ""
fi

# 4. Delegate surface initialization to 'godoctor install'
echo -e "⚙️  ${BLUE}[Surfaces] Running 'godoctor install'...${NC}"
"${BIN_PATH}" install "${INIT_ARGS[@]+"${INIT_ARGS[@]}"}"
