#!/usr/bin/env bash
# Run only against a disposable checkout, loopback and a cached Docker image.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
: "${MISTY_CHECKOUT:=../misty}"
unset MISTY_TEST_PAIRED_RENDERER
if [ "${1:-}" = --renderer ]; then
  export MISTY_TEST_PAIRED_RENDERER="$(cd "$MISTY_CHECKOUT" && pwd -P)"
  test -f "$MISTY_TEST_PAIRED_RENDERER/node_modules/vitest/vitest.mjs"
elif [ "$#" -gt 0 ]; then
  echo "Usage: scripts/test-paired-herdr.sh [--renderer]" >&2
  exit 1
fi
unset DOCKER_CONTEXT DOCKER_TLS_VERIFY DOCKER_CERT_PATH HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
unset MISTY_QA_WEB MISTY_QA_SIMULATOR CARGO_BUILD_TARGET
export DOCKER_HOST=unix:///var/run/docker.sock NO_PROXY='*'
export CARGO_NET_OFFLINE=true RUSTUP_AUTO_INSTALL=0 GOPROXY=off GOWORK=off GOTOOLCHAIN=local
export CARGO_PROFILE_DEV_DEBUG=0 CARGO_INCREMENTAL=0 CARGO_BUILD_JOBS="${CARGO_BUILD_JOBS:-6}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
docker image inspect pgvector/pgvector:pg16 > /dev/null
tmp="$(mktemp -d /tmp/misty-paired.XXXXXXXX)"
trap 'rm -rf "$tmp"' EXIT
node "$MISTY_CHECKOUT/tasks/worker_sources.ts" --worktree --export "$tmp/checkout"
export MISTY_CHECKOUT="$tmp/checkout" MISTY_QA_PAIRED=1
export CARGO_TARGET_DIR="$MISTY_CHECKOUT/src-tauri/target"
node "$MISTY_CHECKOUT/tasks/agents_program.ts" dev --offline
export MISTY_TEST_TUI_BIN="$CARGO_TARGET_DIR/debug/misty-tui"
test -x "$MISTY_TEST_TUI_BIN"
bash scripts/test-background-host.sh
