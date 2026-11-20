#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$HOME/.config/claude-cage"
exec 9>"$HOME/.config/claude-cage/desktop-install.lock"
flock -n 9 || { echo 'Claude Desktop installation is already running.' >&2; exit 1; }
if systemctl is-active --quiet cage-claude-desktop.service; then
  echo '请先保存工作并关闭 Claude Desktop，再更新或修复安装。' >&2
  exit 1
fi
case "$(dpkg --print-architecture)" in arm64|amd64) ;; *) echo 'Unsupported desktop architecture.' >&2; exit 1;; esac
apt_get() {
  local status
  if sudo env DEBIAN_FRONTEND=noninteractive APT_CONFIG="${CAGE_APT_CONFIG:-/dev/null}" apt-get -o Acquire::Retries=3 -o DPkg::Lock::Timeout=60 "$@" </dev/null; then
    return 0
  else
    status=$?
  fi
  printf 'APT_FAILED exit=%s command=apt-get %s\n' "$status" "$*" >&2
  return "$status"
}
fetch_signing_key() {
  local destination="$1" attempts=4 attempt status http
  for ((attempt=1; attempt<=attempts; attempt++)); do
    rm -f "$destination"
    if http="$(cage_curl_download "$destination" --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL --connect-timeout 15 --write-out '%{http_code}' https://downloads.claude.ai/claude-desktop/key.asc -o "$destination" </dev/null)"; then
      return 0
    else
      status=$?
    fi
    case "$status" in
      5|6|7|18|28|35|52|55|56|92) ;; # Connection, partial body, TLS EOF or timeout.
      22) case "$http" in 408|429|500|502|503|504) ;; *) return "$status" ;; esac ;;
      *) return "$status" ;;
    esac
    if [ "$attempt" != "$attempts" ]; then
      printf '下载签名密钥中断（退出码 %s），正在重试（%s/%s）…\n' "$status" "$((attempt + 1))" "$attempts" >&2
      sleep "$attempt"
    fi
  done
  return "$status"
}
repair_dpkg() {
  local attempts=0 status=0 err=""
  while [ "$attempts" -lt 12 ]; do
    if err=$(sudo env DEBIAN_FRONTEND=noninteractive dpkg --force-confdef --force-confold --configure -a </dev/null 2>&1); then
      [ -z "$err" ] || printf '%s\n' "$err"
      return 0
    else
      status=$?
    fi
    case "$err" in
      *'lock was locked'*|*'unable to lock'*|*'could not get lock'*|*'is locked by another process'*)
        attempts=$((attempts + 1))
        if [ "$attempts" -lt 12 ]; then
          sleep 5
          continue
        fi
        ;;
    esac
    [ -z "$err" ] || printf '%s\n' "$err" >&2
    return "$status"
  done
}
printf '正在准备安装依赖…\n'
repair_dpkg
apt_get update
# Satisfy the vendor's kde-cli-tools | ... | libglib2.0-bin dependency before
# resolving Claude, so apt does not pull in a KDE/Qt desktop toolchain.
apt_get install -y --no-install-recommends ca-certificates curl gnupg dbus-x11 xauth x11-utils x11-xserver-utils tigervnc-standalone-server tigervnc-tools openbox gnome-keyring gcr bubblewrap socat openssh-client libglib2.0-bin ibus ibus-gtk3 gir1.2-ibus-1.0 gir1.2-gtk-3.0 python3-gi python3-pil python3-xlib xsettingsd
temporary=$(mktemp -d)
trap 'rm -rf "$temporary"; [ -z "${_curl_compat_home:-}" ] || rm -rf "$_curl_compat_home"' EXIT
printf '正在验证 Anthropic 安装源…\n'
fetch_signing_key "$temporary/key.asc"
fingerprint=$(gpg --batch --show-keys --with-colons "$temporary/key.asc" | awk -F: '$1 == "fpr" {print $10; exit}')
test "$fingerprint" = 31DDDE24DDFAB679F42D7BD2BAA929FF1A7ECACE || { echo 'Anthropic signing key did not match; installation stopped.' >&2; exit 1; }
sudo install -m 0644 "$temporary/key.asc" /usr/share/keyrings/claude-desktop-archive-keyring.asc
printf '%s\n' 'deb [arch=amd64,arm64 signed-by=/usr/share/keyrings/claude-desktop-archive-keyring.asc] https://downloads.claude.ai/claude-desktop/apt/stable stable main' | sudo tee /etc/apt/sources.list.d/claude-desktop.list >/dev/null
apt_get update
printf '正在下载并安装 Claude Desktop…\n'
# Cowork's nested VM packages are intentionally optional; Chat and Code share
# the official, unmodified desktop binary. Apt verifies repository signatures.
apt_get install -y --no-install-recommends claude-desktop
test "$(dpkg-query -W -f='${Status}' claude-desktop)" = 'install ok installed'
printf 'Claude Desktop 已安装。\n'
