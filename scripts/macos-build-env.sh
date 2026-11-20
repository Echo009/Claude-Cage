# Sourced by the macOS build scripts. Checks the host toolchain before the long
# build, keeps staging directories outside synced checkouts when system temp is
# writable, and falls back to workspace caches/temp when default locations are
# not writable (for example in an agent sandbox that only allows the checkout).
# Sets swift_flags for every xcrun swiftc / xcrun swift call; expand it as
# ${swift_flags[@]+"${swift_flags[@]}"} so an empty array works under set -u
# in the bash 3.2 that ships with macOS.

macos_build_cache="$PWD/_output/cache"
swift_flags=()

macos_writable_directory() {
  local directory="$1"
  [[ -n "$directory" ]] || return 1
  mkdir -p "$directory" 2>/dev/null || return 1
  local probe
  probe="$(mktemp "$directory/.cage-write-check.XXXXXX" 2>/dev/null)" || return 1
  rm -f "$probe"
}

macos_temp_root() {
  local candidate="${CAGE_BUILD_TMPDIR:-${TMPDIR:-/tmp}}"
  if [[ "$candidate" != / ]]; then
    candidate="${candidate%/}"
  fi
  if macos_writable_directory "$candidate"; then
    printf '%s\n' "$candidate"
    return 0
  fi
  local fallback="$PWD/_output/tmp"
  mkdir -p "$fallback"
  printf '%s\n' "$fallback"
}

macos_make_stage_dir() {
  local prefix="${1:-cage-stage}"
  local root
  root="$(macos_temp_root)"
  mktemp -d "$root/${prefix}.XXXXXX"
}

macos_prepare_caches() {
  local temp_candidate="${CAGE_BUILD_TMPDIR:-${TMPDIR:-/tmp}}"
  if [[ "$temp_candidate" != / ]]; then
    temp_candidate="${temp_candidate%/}"
  fi
  local temp_redirected=false
  if ! macos_writable_directory "$temp_candidate"; then
    export TMPDIR="$PWD/_output/tmp"
    mkdir -p "$TMPDIR"
    if [[ -n "${CAGE_BUILD_TMPDIR:-}" ]]; then
      export CAGE_BUILD_TMPDIR="$TMPDIR"
    fi
    temp_redirected=true
    printf 'Temp directory is not writable; using %s\n' "$TMPDIR" >&2
  elif [[ -n "${CAGE_BUILD_TMPDIR:-}" ]]; then
    export TMPDIR="$temp_candidate"
  fi

  if [[ -n "${GOTMPDIR:-}" ]]; then
    if ! macos_writable_directory "$GOTMPDIR"; then
      export GOTMPDIR="${TMPDIR:-$PWD/_output/tmp}"
      mkdir -p "$GOTMPDIR"
      printf 'Go temp directory is not writable; using %s\n' "$GOTMPDIR" >&2
    fi
  elif [[ "$temp_redirected" == true ]]; then
    export GOTMPDIR="$TMPDIR"
  fi

  local go_cache="${GOCACHE:-}"
  if [[ -z "$go_cache" ]] && command -v go >/dev/null 2>&1; then
    go_cache="$(go env GOCACHE 2>/dev/null || true)"
  fi
  if [[ -z "$go_cache" ]]; then
    go_cache="$HOME/Library/Caches/go-build"
  fi
  if [[ "$go_cache" != off ]] && ! macos_writable_directory "$go_cache"; then
    export GOCACHE="$macos_build_cache/go-build"
    mkdir -p "$GOCACHE"
    printf 'Go build cache is not writable; using %s\n' "$GOCACHE" >&2
  fi

  if ! macos_writable_directory "${npm_config_cache:-$HOME/.npm}"; then
    export npm_config_cache="$macos_build_cache/npm"
    mkdir -p "$npm_config_cache"
    printf 'npm cache is not writable; using %s\n' "$npm_config_cache" >&2
  fi
  if ! macos_writable_directory "${UV_CACHE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/uv}"; then
    export UV_CACHE_DIR="$macos_build_cache/uv"
    mkdir -p "$UV_CACHE_DIR"
    printf 'uv cache is not writable; using %s\n' "$UV_CACHE_DIR" >&2
  fi
  local user_cache
  user_cache="$(getconf DARWIN_USER_CACHE_DIR 2>/dev/null || true)"
  if ! macos_writable_directory "${user_cache:+${user_cache%/}/clang/ModuleCache}"; then
    local modules="$macos_build_cache/swift-modules"
    mkdir -p "$modules"
    # swiftc needs both: its own module cache and the one ClangImporter uses.
    swift_flags=(-module-cache-path "$modules" -Xcc "-fmodules-cache-path=$modules")
    printf 'Swift module cache is not writable; using %s\n' "$modules" >&2
  fi
}

macos_candidate_sdks() {
  local developer="${1:-}"
  {
    # Prefer the active Xcode's own unversioned MacOSX.sdk directory first when
    # xcode-select points to Xcode.app (whose versioned SDK entries are symlinks).
    if [[ -n "$developer" && -d "$developer/Platforms/MacOSX.platform/Developer/SDKs/MacOSX.sdk" ]]; then
      printf '%s\n' "$developer/Platforms/MacOSX.platform/Developer/SDKs/MacOSX.sdk"
    fi
    local root path name
    local roots=()
    if [[ -n "$developer" ]]; then
      roots+=("$developer/SDKs" "$developer/Platforms/MacOSX.platform/Developer/SDKs")
    fi
    roots+=(/Library/Developer/CommandLineTools/SDKs)
    for root in "${roots[@]}"; do
      [[ -d "$root" ]] || continue
      find "$root" -maxdepth 1 -name 'MacOSX[0-9]*.sdk' \( -type d -o -type l \) 2>/dev/null | while IFS= read -r path; do
        [[ -d "$path" ]] || continue
        name="${path##*/MacOSX}"
        printf '%s\t%s\n' "${name%.sdk}" "$path"
      done
    done | sort -V -r | cut -f 2
  } | awk '!seen[$0]++'
}

macos_link_probe() {
  local directory="$1"
  printf 'int main(void) { return 0; }\n' > "$directory/probe.c"
  xcrun clang -mmacosx-version-min=14.0 -framework CoreFoundation -framework Security \
    "$directory/probe.c" -o "$directory/probe" 2> "$directory/probe.log"
}

macos_check_toolchain() {
  local probe
  probe="$(macos_make_stage_dir cage-toolchain-check)"
  # cgo links against the default SDK. Command Line Tools can install an SDK
  # newer than their clang understands (tapi: unknown architecture arm64e.x1).
  if ! macos_link_probe "$probe"; then
    if [[ -z "${SDKROOT:-}" ]] && grep -q 'unknown architecture' "$probe/probe.log"; then
      local sdk developer
      developer="$(xcode-select -p 2>/dev/null || true)"
      while IFS= read -r sdk; do
        [[ -n "$sdk" ]] || continue
        if SDKROOT="$sdk" macos_link_probe "$probe"; then
          export SDKROOT="$sdk"
          printf 'The default macOS SDK is newer than this clang; using %s\n' "$SDKROOT" >&2
          break
        fi
      done < <(macos_candidate_sdks "$developer")
    fi
    if [[ -z "${SDKROOT:-}" ]] || ! macos_link_probe "$probe"; then
      cat "$probe/probe.log" >&2
      echo 'The macOS C toolchain cannot link a minimal program. If the error mentions an unknown architecture, the default SDK is newer than clang: update Xcode or the Command Line Tools, or set SDKROOT to an older SDK from xcrun --show-sdk-path.' >&2
      rm -rf "$probe"
      exit 1
    fi
  fi
  printf 'import Cocoa\n' > "$probe/probe.swift"
  if ! xcrun swiftc ${swift_flags[@]+"${swift_flags[@]}"} -typecheck "$probe/probe.swift" 2> "$probe/swift.log"; then
    cat "$probe/swift.log" >&2
    if grep -q "redefinition of module 'SwiftBridging'" "$probe/swift.log"; then
      echo 'The Command Line Tools contain leftover module maps from an older version (both usr/include/swift/module.modulemap and bridging.modulemap define SwiftBridging). Reinstall the Command Line Tools, or select Xcode with xcode-select, then retry.' >&2
    else
      echo 'xcrun swiftc cannot import Cocoa. Check xcode-select -p and the installed Xcode or Command Line Tools.' >&2
    fi
    rm -rf "$probe"
    exit 1
  fi
  rm -rf "$probe"
}

macos_build_app_icon() {
  local iconset="$1"
  local destination="$2"
  if [[ -n "${CAGE_BUILD_ICNS:-}" ]]; then
    if [[ ! -f "$CAGE_BUILD_ICNS" || ! -r "$CAGE_BUILD_ICNS" ]]; then
      printf 'CAGE_BUILD_ICNS does not point to a readable .icns file: %s\n' "$CAGE_BUILD_ICNS" >&2
      return 1
    fi
    if [[ "$(LC_ALL=C head -c 4 "$CAGE_BUILD_ICNS" 2>/dev/null || true)" != icns ]]; then
      printf 'CAGE_BUILD_ICNS is not a valid Apple .icns file: %s\n' "$CAGE_BUILD_ICNS" >&2
      return 1
    fi
    cp "$CAGE_BUILD_ICNS" "$destination"
    chmod u+w "$destination" 2>/dev/null || true
    printf 'Using prebuilt icon from CAGE_BUILD_ICNS: %s\n' "$CAGE_BUILD_ICNS" >&2
    return 0
  fi
  xcrun swift ${swift_flags[@]+"${swift_flags[@]}"} desktop/Icon.swift logo.png "$iconset"
  if ! iconutil -c icns "$iconset" -o "$destination"; then
    cat >&2 <<'EOF'
iconutil failed to generate Cage.icns. In a restricted macOS sandbox, iconutil's internal sandbox_apply can be denied.
Run iconutil outside the sandbox (for example: iconutil -c icns <Cage.iconset> -o Cage.icns) and retry with CAGE_BUILD_ICNS=/path/to/Cage.icns.
EOF
    return 1
  fi
}

macos_has_detritus_attributes() {
  local target="$1"
  local line attr
  while IFS= read -r line; do
    [[ -n "$line" ]] || continue
    attr="${line##*: }"
    case "$attr" in
      com.apple.FinderInfo|com.apple.ResourceFork|com.apple.fileprovider.*|com.apple.metadata:*)
        return 0
        ;;
    esac
  done < <(xattr -r "$target" 2>/dev/null || true)
  return 1
}

# File Provider (iCloud Drive, other sync clients) adds Finder information and
# provider attributes that codesign rejects as detritus. Signing covers only
# the bundle's contents, so make staged files user-writable and clear extended
# attributes first; only warn when codesign-blocking detritus remains.
macos_clear_bundle_attributes() {
  local target="$1"
  chmod -R u+w "$target" 2>/dev/null || true
  xattr -cr "$target" 2>/dev/null || true
  if macos_has_detritus_attributes "$target"; then
    echo "Could not clear extended attributes in $target. If codesign reports detritus, build from a directory that is not managed by a file sync client." >&2
  fi
}
