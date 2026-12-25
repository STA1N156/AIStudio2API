#!/usr/bin/env bash
set -euo pipefail
deps=/root/.cache/aistudio-upgrade
sm_version=v159.0-aistudio2api.7
spidermonkey="$deps/spidermonkey-$sm_version"
mkdir -p "$spidermonkey" "$deps/libwebp"
if [[ ! -x "$deps/go/bin/go" ]]; then
  curl -fsSL --retry 2 https://go.dev/dl/go1.27.3.linux-amd64.tar.gz | tar --no-same-owner -xz -C "$deps"
fi
if [[ ! -f "$spidermonkey/lib/libjs_static.a" ]]; then
  curl -fsSL --retry 2 "https://github.com/Mag1cFall/firefox/releases/download/$sm_version/spidermonkey-$sm_version-linux-amd64-gnu.tar.gz" | tar --no-same-owner -xz -C "$spidermonkey"
fi
if [[ ! -f "$deps/libwebp/lib/libwebp.a" ]]; then
  curl -fsSL --retry 2 https://github.com/Mag1cFall/libwebp/releases/download/v1.6.0-aistudio2api.1/libwebp-v1.6.0-aistudio2api.1-linux-amd64-gnu.tar.gz | tar --no-same-owner -xz -C "$deps/libwebp"
fi
"$deps/go/bin/go" version
