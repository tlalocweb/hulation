#!/bin/bash
# Install the proto toolchain used by `make protobuf` into .bin/.
# Pins versions from external-versions.env.
#
# Usage:
#   ./hack/install-protoc.sh
#
# Produces .bin/protoc, .bin/include/, and .bin/protoc-gen-{go,go-grpc,grpc-gateway,openapiv2,gotag}.

set -euo pipefail

REPO_DIR="$(cd "$(dirname "$0")/.." && pwd)"
BIN_DIR="${REPO_DIR}/.bin"
EXTERNAL_DIR="${REPO_DIR}/.external"
GO_BIN="${BIN_DIR}/go/bin/go"

# Source pinned versions
if [ ! -f "${REPO_DIR}/external-versions.env" ]; then
    echo "error: ${REPO_DIR}/external-versions.env not found" >&2
    exit 1
fi
# shellcheck disable=SC1090
. "${REPO_DIR}/external-versions.env"

for v in PROTOC_VERSION PROTOC_GEN_GO_VERSION PROTOC_GEN_GO_GRPC_VERSION \
         PROTOC_GEN_GRPC_GATEWAY_VERSION PROTOC_GEN_OPENAPIV2_VERSION \
         PROTOC_GEN_GOTAG_VERSION; do
    if [ -z "${!v:-}" ]; then
        echo "error: ${v} not set in external-versions.env" >&2
        exit 1
    fi
done

mkdir -p "${BIN_DIR}" "${BIN_DIR}/include" "${EXTERNAL_DIR}/protoc"

# Detect platform for protoc
OS="$(uname -s)"
ARCH="$(uname -m)"
case "${OS}" in
    Linux)
        case "${ARCH}" in
            x86_64) PROTOC_ZIP="protoc-${PROTOC_VERSION}-linux-x86_64.zip" ;;
            aarch64|arm64) PROTOC_ZIP="protoc-${PROTOC_VERSION}-linux-aarch_64.zip" ;;
            *) echo "error: unsupported arch ${ARCH}" >&2; exit 1 ;;
        esac ;;
    Darwin)
        PROTOC_ZIP="protoc-${PROTOC_VERSION}-osx-universal_binary.zip" ;;
    *) echo "error: unsupported OS ${OS}" >&2; exit 1 ;;
esac

install_protoc() (
    set -euo pipefail
    umask 077

    local archive_name="$PROTOC_ZIP"
    local digest staging archive cached header relative
    digest=$(awk -v archive="$archive_name" '$2 == archive {print $1}' "${REPO_DIR}/protoc.sha512")
    if [[ ! "$digest" =~ ^[0-9a-f]{128}$ ]]; then
        printf 'No approved SHA-512 for %s\n' "$archive_name" >&2
        exit 1
    fi

    mkdir -p "${EXTERNAL_DIR}/protoc" "${BIN_DIR}/include"
    staging=$(mktemp -d "${BIN_DIR}/protoc-install.XXXXXXXX")
    trap 'rm -rf -- "$staging"' EXIT
    archive="$staging/$archive_name"
    cached="${EXTERNAL_DIR}/protoc/$archive_name"

    verify_archive() {
        if [[ "$OS" == Linux ]]; then
            printf '%s  %s\n' "$digest" "$archive" | sha512sum -c >/dev/null 2>&1
        else
            printf '%s  %s\n' "$digest" "$archive" | shasum -a 512 -c >/dev/null 2>&1
        fi
    }

    if [[ -f "$cached" ]]; then
        cp "$cached" "$archive"
    fi
    if [[ ! -f "$archive" ]] || ! verify_archive; then
        curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
            --output "$archive" \
            "https://github.com/protocolbuffers/protobuf/releases/download/v${PROTOC_VERSION}/$archive_name"
        if ! verify_archive; then
            printf 'SHA-512 verification failed for %s\n' "$archive_name" >&2
            exit 1
        fi
    fi

    unzip -q "$archive" bin/protoc 'include/*' -d "$staging"
    test -f "$staging/include/google/protobuf/timestamp.proto"
    chmod 0755 "$staging/bin/protoc"
    test "$("$staging/bin/protoc" --version)" = "libprotoc ${PROTOC_VERSION}"

    while IFS= read -r -d '' header; do
        relative=${header#"$staging/include/"}
        mkdir -p "$(dirname "$BIN_DIR/include/$relative")"
        mv -f "$header" "$BIN_DIR/include/$relative"
    done < <(find "$staging/include" -type f -print0)
    mv -f "$staging/bin/protoc" "$BIN_DIR/protoc"
    mv -f "$archive" "$cached"
    printf 'Installed protoc %s from the verified archive\n' "$PROTOC_VERSION"
)

install_protoc

# Go plugins (installed via `go install`)
if [ ! -x "${GO_BIN}" ]; then
    echo "error: ${GO_BIN} not found; run setup-dev.sh first to install Go" >&2
    exit 1
fi

export GOBIN="${BIN_DIR}"
export GOPATH="${REPO_DIR}/.gopath"
export GOCACHE="${REPO_DIR}/.cache/go-build"

install_plugin() {
    local tool="$1" mod="$2" ver="$3"
    if [ -x "${BIN_DIR}/${tool}" ]; then
        # No reliable per-plugin version check; trust the presence.
        echo "${tool} already present (skipping)"
        return
    fi
    echo "Installing ${tool} ${ver}..."
    "${GO_BIN}" install "${mod}@${ver}"
}

install_plugin protoc-gen-go           google.golang.org/protobuf/cmd/protoc-gen-go                           "${PROTOC_GEN_GO_VERSION}"
install_plugin protoc-gen-go-grpc      google.golang.org/grpc/cmd/protoc-gen-go-grpc                         "${PROTOC_GEN_GO_GRPC_VERSION}"
install_plugin protoc-gen-grpc-gateway github.com/grpc-ecosystem/grpc-gateway/v2/protoc-gen-grpc-gateway     "${PROTOC_GEN_GRPC_GATEWAY_VERSION}"
install_plugin protoc-gen-openapiv2    github.com/grpc-ecosystem/grpc-gateway/v2/protoc-gen-openapiv2        "${PROTOC_GEN_OPENAPIV2_VERSION}"
install_plugin protoc-gen-gotag        github.com/srikrsna/protoc-gen-gotag                                  "${PROTOC_GEN_GOTAG_VERSION}"

echo ""
echo "Proto toolchain ready:"
"${BIN_DIR}/protoc" --version
for p in protoc-gen-go protoc-gen-go-grpc protoc-gen-grpc-gateway protoc-gen-openapiv2 protoc-gen-gotag; do
    if [ -x "${BIN_DIR}/${p}" ]; then
        echo "  .bin/${p}"
    fi
done
