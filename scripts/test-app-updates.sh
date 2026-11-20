#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/macos-build-env.sh
macos_prepare_caches
temporary="$(macos_make_stage_dir cage-app-updates-tests)"
trap 'rm -rf "$temporary"' EXIT
xcrun swiftc ${swift_flags[@]+"${swift_flags[@]}"} -O -parse-as-library -framework Cocoa -framework Security desktop/Updates.swift desktop/UpdatesTests.swift -o "$temporary/updates-tests"
"$temporary/updates-tests" "$@"
go test ./internal/appupdate
