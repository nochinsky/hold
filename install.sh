#!/bin/sh
# hold installer. Installs Podman if it's missing (with sudo), then the hold binary from
# the latest GitHub release (checked against its SHA256SUMS), then starts `hold setup`.
# Running it again updates hold; settings and conversations stay.
#
#   curl -fsSL https://raw.githubusercontent.com/nochinsky/hold/main/install.sh | sh
#
# Read it first: the same URL without "| sh". Remove everything with uninstall.sh.
set -eu

repo=nochinsky/hold
bin="${XDG_BIN_HOME:-$HOME/.local/bin}"
say() { printf '%s\n' "$*"; }
fail() { printf 'hold install: %s\n' "$*" >&2; exit 1; }
has() { command -v "$1" >/dev/null 2>&1; }

[ "$(uname -s)" = Linux ] ||
    fail "hold runs on Linux. On Windows, run this in WSL2: https://github.com/$repo/blob/main/docs/windows.md"
case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) fail "no hold build for $(uname -m) (there are amd64 and arm64); build it from source with Go" ;;
esac

# ---- system packages: only the missing ones ----
missing=""
has podman || missing="$missing podman"   # the sandbox: rootless containers, no daemon
has curl || has wget || missing="$missing curl"
if [ -n "$missing" ]; then
    if has apt-get; then pm="apt-get install -y"
    elif has dnf; then pm="dnf install -y"
    elif has pacman; then pm="pacman -S --needed --noconfirm"
    elif has zypper; then pm="zypper --non-interactive install"
    else fail "install these with your package manager, then run this again:$missing"
    fi
    sudo=""
    if [ "$(id -u)" -ne 0 ]; then
        has sudo || fail "sudo is needed to install:$missing"
        sudo="sudo"
    fi
    say "Installing$missing (your password may be asked for)…"
    if has apt-get; then $sudo apt-get update -qq; fi
    # shellcheck disable=SC2086
    $sudo $pm $missing || fail "could not install:$missing"
fi
has podman || say "Note: without Podman, hold uses a calculator instead of Python."

# ---- hold: one file ----
get() {   # get URL FILE
    if has curl; then curl -fsSL -o "$2" "$1"; else wget -qO "$2" "$1"; fi
}
mkdir -p "$bin"
tmp=$(mktemp -d "$bin/.hold-install.XXXXXX")   # next to it: the move below is a rename
trap 'rm -rf "$tmp"' EXIT
url="https://github.com/$repo/releases/latest/download"
say "Downloading hold ($arch)…"
get "$url/hold-linux-$arch" "$tmp/hold-linux-$arch" || fail "could not download $url/hold-linux-$arch"
get "$url/SHA256SUMS" "$tmp/SHA256SUMS" || fail "could not download $url/SHA256SUMS"
(cd "$tmp" && grep " hold-linux-$arch\$" SHA256SUMS | sha256sum -c --status) ||
    fail "the download doesn't match its checksum; try again"

chmod 755 "$tmp/hold-linux-$arch"
old=$("$bin/hold" --version 2>/dev/null || "$bin/lobsta" --version 2>/dev/null || true)
mv -f "$tmp/hold-linux-$arch" "$bin/hold"   # replaces a running hold safely: it keeps the old file
new=$("$bin/hold" --version) || fail "the downloaded hold doesn't run"

# ---- lobsta: hold's name before 0.9 ----
if [ -f "$bin/lobsta" ]; then
    rm -f "$bin/lobsta" && say "Removed the lobsta command: it's hold now."
fi
units="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"   # the README's optional service
if [ -f "$units/lobsta.service" ] && [ ! -f "$units/hold.service" ]; then
    sed -e 's#^Description=lobsta#Description=hold#' -e 's#^\(ExecStart=[^ ]*/\)lobsta$#\1hold#' \
        -e 's#^\(ExecStart=[^ ]*/\)lobsta #\1hold #' "$units/lobsta.service" > "$units/hold.service"
    if has systemctl; then
        systemctl --user daemon-reload >/dev/null 2>&1 || true
        if systemctl --user is-enabled lobsta >/dev/null 2>&1; then
            systemctl --user disable lobsta >/dev/null 2>&1 || true
            systemctl --user enable hold >/dev/null 2>&1 || true
        fi
    fi
    rm -f "$units/lobsta.service"
    if has systemctl; then systemctl --user daemon-reload >/dev/null 2>&1 || true; fi
    say "Replaced the lobsta service with a hold service."
fi

# ---- setup ----
home="${HOLD_HOME:-${LOBSTA_HOME:-$HOME/.hold}}"
configured=""
if [ -f "$home/config.toml" ] || { [ "$home" = "$HOME/.hold" ] && [ -f "$HOME/.lobsta/config.toml" ]; }; then
    configured=yes   # hold moves ~/.lobsta to ~/.hold when it first starts
fi
if [ "$old" = "$new" ]; then
    say "$new is already the latest."
elif [ -n "$old" ]; then
    say "Updated $old to ${new#hold }."
else
    say "Installed $new."
fi
if [ -n "$configured" ]; then
    if [ "${old%% *}" = lobsta ]; then
        say "If lobsta is running, stop it (Ctrl+C), then start  hold  (as a service:" \
            "systemctl --user stop lobsta && systemctl --user start hold). Your settings and" \
            "conversations move from ~/.lobsta to ~/.hold when it starts."
    elif [ -n "$old" ] && [ "$old" != "$new" ]; then
        say "If hold is running, restart it: Ctrl+C, then  hold  (as a service: systemctl --user restart hold)"
    else
        say "Already set up. Start hold with:  hold"
    fi
elif (: </dev/tty) 2>/dev/null; then
    say ""
    "$bin/hold" setup </dev/tty
else
    say "Now run:  hold setup"
fi
found=$(command -v hold 2>/dev/null || true)
case ":$PATH:" in
    *":$bin:"*)
        if [ -n "$found" ] && [ "$found" != "$bin/hold" ]; then
            say "Note: the hold command runs $found, which comes first on your PATH. Remove it to use this one."
        fi ;;
    *) say "(Add $bin to your PATH for the hold command, or run: $bin/hold)" ;;
esac
stale=$(command -v lobsta 2>/dev/null || true)
if [ -n "$stale" ]; then
    say "Note: an old lobsta (hold's name before 0.9) is still at $stale: remove it."
fi
