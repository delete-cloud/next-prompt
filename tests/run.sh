#!/bin/sh
# Exercise go vet, go test -race, the Go CLI black-box suite, a standalone (repo-detached) install, and the T3 Code patch
# against a loopback fake model and isolated host/data directories.
set -eu
PYTHON="${PYTHON:-$(command -v python3 || :)}"
if [ -z "$PYTHON" ]; then
    echo 'FAIL [run.sh] python3 was not found on PATH; set PYTHON' >&2
    exit 1
fi
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/.." && pwd)
tmp=$(mktemp -d /tmp/next-prompt-tests.XXXXXX)
server=""
cleanup() {
    if [ -n "$server" ]; then
        kill "$server" 2>/dev/null || :
        wait "$server" 2>/dev/null || :
    fi
    "$PYTHON" -I -c 'import shutil, sys; shutil.rmtree(sys.argv[1])' "$tmp"
}
trap cleanup EXIT

export GOCACHE="$(go env GOCACHE)"
export GOPATH="$(go env GOPATH)"
export GOMODCACHE="$(go env GOMODCACHE)"
export TMPDIR="$tmp/tmp"
mkdir -p "$TMPDIR"
(cd "$repo" && go build -o "$tmp/next-prompt.new" ./cmd/next-prompt)
mv "$tmp/next-prompt.new" "$tmp/next-prompt"
export HOME="$tmp/home" LODY_DATA_DIR="$tmp/lody" NEXT_PROMPT_HOME="$tmp/data"
unset PASEO_HOME NEXT_PROMPT_T3_STATE NEXT_PROMPT_LODY_RUNTIMES NEXT_PROMPT_LODY_ACP_BIN NP_SHADOW_LODY_RUNTIMES NP_SHADOW_LODY_ACP_BIN NP_LIVE_MAGPIE NP_GOLDEN_FILE
mkdir "$HOME" "$LODY_DATA_DIR" "$NEXT_PROMPT_HOME" "$tmp/fake"
printf '继续' > "$tmp/fake/reply.txt"
printf '0' > "$tmp/fake/delay.txt"
"$PYTHON" -I "$here/fake_model.py" "$tmp/fake" &
server=$!
attempt=0
while [ ! -s "$tmp/fake/port" ]; do
    kill -0 "$server" 2>/dev/null || exit 1
    attempt=$((attempt + 1))
    if [ "$attempt" -gt 50 ]; then
        echo 'FAIL [fake-model] timed out waiting for the server port' >&2
        exit 1
    fi
    sleep 0.2
done
export NP_TEST_GO_BINARY="$tmp/next-prompt"
mkdir "$tmp/shim" "$tmp/registry" "$tmp/custom" "$tmp/managed" "$tmp/t3" "$tmp/claude"
status=0
printf '%s\n' '== go vet =='
(cd "$repo" && go vet ./...) || status=1
printf '%s\n' '== go test -race =='
(cd "$repo" && go test -race ./...) || status=1
printf '%s\n' '== test_cli.py =='
"$PYTHON" -I "$here/test_cli.py" "$repo" "$NEXT_PROMPT_HOME" "$tmp/fake" || status=1
printf '%s\n' '== test_shim.py =='
"$PYTHON" -I "$here/test_shim.py" "$repo" "$tmp/shim" "$tmp/fake" || status=1
printf '继续' > "$tmp/fake/reply.txt"
printf '0' > "$tmp/fake/delay.txt"
printf '%s\n' '== test_lody_registry.py =='
"$PYTHON" -I "$here/test_lody_registry.py" "$repo" "$tmp/registry" "$tmp/fake" || status=1
printf '%s\n' '== test_custom_acp.py =='
"$PYTHON" -I "$here/test_custom_acp.py" "$repo" "$tmp/custom" "$tmp/fake" || status=1
printf '%s\n' '== test_lody.py =='
"$PYTHON" -I "$here/test_lody.py" "$repo" "$tmp/managed" "$tmp/fake" || status=1
printf '%s\n' '== test_t3_alert.py =='
"$PYTHON" -I "$here/test_t3_alert.py" "$repo" "$tmp/t3" || status=1
printf '%s\n' '== test_standalone.py =='
"$PYTHON" -I "$here/test_standalone.py" "$tmp/next-prompt" "$tmp/standalone" || status=1
printf '%s\n' '== test_t3_patch.mjs =='
if command -v node >/dev/null; then
    node "$here/test_t3_patch.mjs" "$repo" || status=1
else
    echo 'FAIL [t3-patch] node is required to run test_t3_patch.mjs' >&2
    status=1
fi
printf '%s\n' '== test_paseo_turn.mjs =='
if command -v node >/dev/null; then
    node --disable-warning=MODULE_TYPELESS_PACKAGE_JSON "$here/test_paseo_turn.mjs" "$repo" || status=1
else
    echo 'FAIL [paseo] node is required to run test_paseo_turn.mjs' >&2
    status=1
fi
printf '%s\n' '== test_claude_shim.py =='
"$PYTHON" -I "$here/go-claude/test_claude_shim.py" "$tmp/claude" "$tmp/fake" || status=1
exit "$status"
