#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C

if [[ "$GITHUB_EVENT_NAME" == workflow_dispatch ]]; then
    version=${REQUESTED_VERSION:-dev}
else
    version=$GITHUB_REF_NAME
fi

if [[ ! "$version" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]]; then
    printf '%s\n' 'Release version must be a valid image tag.' >&2
    exit 1
fi

built_at=$(date -u +'%Y-%m-%dT%H:%M:%SZ')
{
    printf 'tag=%s\n' "$version"
    printf 'date=%s\n' "$built_at"
} >> "$GITHUB_OUTPUT"
