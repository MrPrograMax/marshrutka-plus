# Source this file in Bash after install.sh.
export SERENA_CLOUD_ROOT=${SERENA_CLOUD_ROOT:-/workspace/work/serena-cloud}
export PATH="$SERENA_CLOUD_ROOT/bin:$SERENA_CLOUD_ROOT/go/bin:$SERENA_CLOUD_ROOT/npm/node_modules/.bin:$PATH"
export GOPATH="$SERENA_CLOUD_ROOT/gopath" GOCACHE="$SERENA_CLOUD_ROOT/gocache"
export XDG_CACHE_HOME="$SERENA_CLOUD_ROOT/cache" XDG_CONFIG_HOME="$SERENA_CLOUD_ROOT/config"
export GOTOOLCHAIN=local GOTELEMETRY=off OPENSPEC_TELEMETRY=0
