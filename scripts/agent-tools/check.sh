#!/usr/bin/env bash
set -euo pipefail

src=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
cd "$src/../.."
source "$src/cloud-env.sh"
bridge() {
    "$SERENA_CLOUD_ROOT/venv/bin/python" "$src/serena-bridge.py" --project "$PWD" "$@"
}

bridge instructions | jq -e '(.instructions | length > 0) and (.activation.content | length > 0)' >/dev/null
bridge list | jq -e 'any(.[]; .name == "find_symbol" and (.description | length > 0))' >/dev/null
bridge schema find_symbol | jq -e '.inputSchema.properties.name_path_pattern' >/dev/null
bridge batch - <<'JSON' | jq -e '
    (.[0].result.content[0].text | contains("guideMatches") and contains("internal/web/guide.go")) and
    (.[1].result.content[0].text | contains("guide_test.go") and contains("guideMatches(topic, d.Query)"))
' >/dev/null
[
  {"name":"find_symbol","arguments":{"name_path_pattern":"guideMatches","relative_path":"internal/web/guide.go"}},
  {"name":"find_referencing_symbols","arguments":{"name_path":"guideMatches","relative_path":"internal/web/guide.go"}}
]
JSON
bridge --interface repl batch - <<'JSON' | jq -e '.[1].result.content[0].text | contains("42")' >/dev/null
[
  {"name":"serena_repl","arguments":{"code":"bridge_check_value = 41"}},
  {"name":"serena_repl","arguments":{"code":"bridge_check_value + 1"}}
]
JSON
printf '%s\n' 'Serena: instructions, list/schema, Go symbol/references and REPL session passed.'

expect_failure() {
    local expected=$1 message
    shift
    if message=$(bridge "$@" 2>&1); then
        printf 'Expected bridge failure (%s)\n' "$expected" >&2
        return 1
    fi
    if [[ "$message" != *"$expected"* ]]; then
        printf 'Unexpected bridge failure (%s expected)\n' "$expected" >&2
        return 1
    fi
}
expect_failure "is unavailable" call __unknown_bridge_check_tool
expect_failure "MCP isError" call find_symbol '{}'
expect_failure "exceeded" --timeout 0.001 list
printf '%s\n' 'Serena: unknown tool, isError and timeout passed.'

[[ $(openspec --version) == 1.17.0 ]]
openspec doctor
openspec list
