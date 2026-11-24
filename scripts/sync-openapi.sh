#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PLATFORM_REPO="${1:-${REPO_ROOT}/../platform}"
SRC_SPEC="${PLATFORM_REPO}/packages/dashboard/openapi.yaml"

if [[ ! -f "${SRC_SPEC}" ]]; then
  echo "error: OpenAPI spec not found at ${SRC_SPEC}" >&2
  echo "usage: $0 [path-to-platform-repo]" >&2
  exit 1
fi

COMMIT="$(git -C "${PLATFORM_REPO}" rev-parse HEAD)"
SYNC_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

mkdir -p "${REPO_ROOT}/api"
cp "${SRC_SPEC}" "${REPO_ROOT}/api/openapi.yaml"

cat > "${REPO_ROOT}/api/OPENAPI_SOURCE" <<EOF
repository: optimiware/platform
path: packages/dashboard/openapi.yaml
commit: ${COMMIT}
synced_at: ${SYNC_DATE}
EOF

make -C "${REPO_ROOT}" generate
