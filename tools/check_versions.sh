#!/usr/bin/env bash
# Every SDK version must be the same: rust/Cargo.toml (and its lock), typescript/package.json (and its lock),
# python/pyproject.toml and, when given, the release tag vX.Y.Z (the Go
# module version is the tag itself). No source file repeats the version.
#   tools/check_versions.sh [vX.Y.Z]
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

declare -A found
found[typescript/package.json]="$(node -p "require('./typescript/package.json').version")"
found[typescript/package-lock.json]="$(node -p "require('./typescript/package-lock.json').version")"
found[rust/Cargo.toml]="$(python3 -c 'import tomllib; print(tomllib.load(open("rust/Cargo.toml", "rb"))["package"]["version"])')"
found[rust/Cargo.lock]="$(python3 -c 'import tomllib; print(next(p["version"] for p in tomllib.load(open("rust/Cargo.lock", "rb"))["package"] if p["name"] == "bma-executor-sdk"))')"
found[python/pyproject.toml]="$(python3 -c 'import tomllib; print(tomllib.load(open("python/pyproject.toml", "rb"))["project"]["version"])')"
want="${1:-}"; want="${want#v}"
[ -n "$want" ] || want="${found[typescript/package.json]}"
# No pre-release or build suffix anywhere (beeos-versioning).
if ! [[ "$want" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  printf 'release version "%s" must be plain X.Y.Z (no pre-release suffix)\n' "$want" >&2
  exit 1
fi
status=0
for file in "${!found[@]}"; do
  if [ "${found[$file]}" != "$want" ]; then
    printf '%s has version "%s", want %s\n' "$file" "${found[$file]}" "$want" >&2
    status=1
  fi
done
[ "$status" = 0 ] && echo "versions: all $want"
exit "$status"
