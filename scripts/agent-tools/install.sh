#!/usr/bin/env bash
set -euo pipefail

src=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=${SERENA_CLOUD_ROOT:-/workspace/work/serena-cloud}
revision=5e4f5cd173c7ff3eed37ee3f1de6c266b937c5dc
go_hash=aac1b08a0fb0c4e0a7c1555beb7b59180b05dfc5a3d62e40e9de90cd42f88235
root=$(realpath -m -- "$root")
repo=$(git -C "$src" rev-parse --show-toplevel 2>/dev/null || true)
if [[ -n "$repo" && ( "$root" == "$repo" || "$root" == "$repo/"* ) ]]; then
    echo 'SERENA_CLOUD_ROOT must be outside the repository' >&2
    exit 1
fi
mkdir -p "$root"/{bin,npm,gopath,gocache}
export UV_CACHE_DIR="$root/uv-cache" UV_PYTHON_INSTALL_DIR="$root/python"
export UV_PROJECT_ENVIRONMENT="$root/venv"
export GOPATH="$root/gopath" GOCACHE="$root/gocache" GOBIN="$root/bin"
export GOTOOLCHAIN=local GOTELEMETRY=off XDG_CACHE_HOME="$root/cache"
export OPENSPEC_TELEMETRY=0

if [[ ! -x "$root/go/bin/go" ]]; then
    [[ $(uname -sm) == 'Linux x86_64' ]] || { echo 'Go bootstrap requires Linux x86_64' >&2; exit 1; }
    temp=$(mktemp -d "$root/go-download.XXXXXX")
    trap 'rm -rf -- "$temp"' EXIT
    curl -fsSL --retry 2 https://go.dev/dl/go1.26.0.linux-amd64.tar.gz -o "$temp/go.tar.gz"
    printf '%s  %s\n' "$go_hash" "$temp/go.tar.gz" | sha256sum --check
    tar -xzf "$temp/go.tar.gz" -C "$temp"
    mv -T "$temp/go" "$root/go"
fi
[[ $("$root/go/bin/go" version) == 'go version go1.26.0 linux/amd64' ]]
"$root/go/bin/go" install golang.org/x/tools/gopls@v0.21.1

if [[ ! -d "$root/serena-src/.git" ]]; then
    git clone --quiet --depth 1 --branch v2.1.0 https://github.com/oraios/serena.git "$root/serena-src"
fi
[[ $(git -C "$root/serena-src" rev-parse HEAD) == "$revision" ]]
[[ -z $(git -C "$root/serena-src" status --porcelain) ]]
uv sync --project "$root/serena-src" --python 3.12.14 --locked --no-dev
cp "$src/package.json" "$src/package-lock.json" "$root/npm/"
npm --cache "$root/npm-cache" --prefix "$root/npm" ci --no-audit --no-fund

"$root/venv/bin/python" -c 'from importlib.metadata import version; import platform; print("Python", platform.python_version()); print(*(f"{p} {version(p)}" for p in ("serena-agent", "mcp", "mcp-types", "anyio")), sep="\n")'
"$root/bin/gopls" version
"$root/npm/node_modules/.bin/openspec" --version
