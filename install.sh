#!/bin/sh
# Installs LYNK for the current user, or updates it, and starts the setup.
#   curl -fsSL https://github.com/getlynk/lynk/releases/latest/download/install | sh
#   … | sh -s -- join HUB      for the second machine and every one after it
# LYNK_VERSION=v1.2.3 takes that version. Nothing here needs root.
set -eu
umask 022

say() { printf '%s\n' "$*"; }
stop() { printf 'lynk: %s\n' "$*" >&2; exit 1; }

case $(uname -s) in Linux) system=linux ;; Darwin) system=darwin ;; *) stop "LYNK runs on Linux and macOS, not on $(uname -s)" ;; esac
case $(uname -m) in x86_64 | amd64) arch=amd64 ;; arm64 | aarch64) arch=arm64 ;; *) stop "there is no LYNK for $(uname -m)" ;; esac
[ "$(id -u)" != 0 ] || stop "run this as your own user, not as root. LYNK works in your home folder"
command -v curl >/dev/null || stop "curl is missing. Install it first"

from=${LYNK_FROM:-https://github.com/getlynk/lynk/releases}
case ${LYNK_VERSION:-latest} in latest) from=$from/latest/download ;; *) from=$from/download/$LYNK_VERSION ;; esac
name=lynk-$system-$arch
bin=$HOME/.local/bin

# Another program may be called lynk too.
if [ -e "$bin/lynk" ] && ! "$bin/lynk" --version 2>/dev/null | grep -q '^lynk '; then
  stop "$bin/lynk is another program. Move it away first"
fi

# Not in /tmp: servers often forbid programs to run there.
mkdir -p "$bin"
tmp=$(mktemp -d "$bin/.lynk-XXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' INT TERM
say "Getting LYNK for $system on $arch"
curl -fsSL --retry 3 -o "$tmp/checksums.txt" "$from/checksums.txt" || stop "could not reach $from"
curl -fL --retry 3 --progress-bar -o "$tmp/$name.gz" "$from/$name.gz" || stop "the download failed. Try again"
want=$(awk -v n="$name.gz" '$2 == n { print $1 }' "$tmp/checksums.txt")
if command -v sha256sum >/dev/null; then have=$(sha256sum "$tmp/$name.gz"); else have=$(shasum -a 256 "$tmp/$name.gz"); fi
[ -n "$want" ] && [ "$want" = "${have%% *}" ] || stop "the download is damaged. Try again"
gzip -d "$tmp/$name.gz"
chmod 755 "$tmp/$name"
"$tmp/$name" --version >/dev/null || stop "it does not start on this machine"
if [ -f "$bin/lynk" ] && ! cmp -s "$bin/lynk" "$tmp/$name"; then
  cp -p "$bin/lynk" "$tmp/previous" && mv "$tmp/previous" "$bin/lynk.previous"
fi
mv "$tmp/$name" "$bin/lynk"
rm -rf "$tmp" # exec below ends this script without its trap
say "$("$bin/lynk" --version) is at $bin/lynk"
case :$PATH: in *:"$bin":*) ;; *) say "Add $bin to your PATH to use it in new terminals." ;; esac

[ "${LYNK_SETUP:-yes}" = yes ] || exit 0
[ $# -gt 0 ] || set -- setup
# The questions need the terminal: this script itself comes in through standard input.
if [ -t 1 ] && [ -r /dev/tty ]; then exec "$bin/lynk" machine "$@" </dev/tty; fi
exec "$bin/lynk" machine "$@"
