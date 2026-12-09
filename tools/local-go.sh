#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="${AISTUDIO_GO_ROOT:-/root/.cache/aistudio-upgrade/go}/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export CGO_ENABLED=1
native="${AISTUDIO_NATIVE_LIBS:-/root/.cache/aistudio-upgrade}"
spidermonkey="${AISTUDIO_NATIVE_LIBS:+$native/spidermonkey}"
spidermonkey="${spidermonkey:-$native/spidermonkey-v159.0-aistudio2api.3}"
export CGO_CPPFLAGS="-I$spidermonkey/include -I$native/libwebp/include"
export CGO_LDFLAGS="-L$spidermonkey/lib -L$native/libwebp/lib"
if [[ ${1:-} == check-compat ]]; then
  set -- test -run 'Test(Upgrade|EmptyOutput|CompactChat|UpstreamErrors|ManualModel|StatusSnapshot|Recording|LogOutputs|OutputLimit|CallerPermission|PermissionDeniedOther|Other403|Admission)' ./internal/app ./internal/api ./internal/requestdb ./internal/config ./internal/aistudio
fi
exec go "$@"
