#!/bin/sh
# hold uninstaller. Removes hold's systemd user service (if you made one), its sandbox
# containers and image (Podman) and the hold command, then asks before deleting ~/.hold
# (settings, bot token, paired accounts, conversations). Podman stays installed.
#
#   curl -fsSL https://raw.githubusercontent.com/nochinsky/hold/main/uninstall.sh | sh
set -u

say() { printf '%s\n' "$*"; }
has() { command -v "$1" >/dev/null 2>&1; }
bin="${XDG_BIN_HOME:-$HOME/.local/bin}"   # where the installer put hold
home="${HOLD_HOME:-$HOME/.hold}"
case "$home" in
    "" | / | "$HOME" | "$HOME/") say "HOLD_HOME is $home: that's not a hold folder; not touching it." >&2; exit 1 ;;
esac

units="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"   # the README's optional service
service="$units/hold.service"
if [ -f "$service" ] && has systemctl; then   # stopped first: running as the service, it holds the lock
    systemctl --user stop hold >/dev/null 2>&1 || true
fi

if [ -f "$home/hold.lock" ] && has flock && ! flock -n "$home/hold.lock" true; then
    say "hold is running. Stop it first (Ctrl+C in its terminal), then run this again." >&2
    exit 1
fi

if [ -f "$service" ]; then
    if has systemctl; then systemctl --user disable hold >/dev/null 2>&1 || true; fi
    rm -f "$service" && say "Stopped and removed the hold service."
    if has systemctl; then systemctl --user daemon-reload >/dev/null 2>&1 || true; fi
fi

if has podman; then
    containers=$(podman ps -aq --filter label=hold.sandbox 2>/dev/null)
    if [ -n "$containers" ]; then
        # shellcheck disable=SC2086
        podman rm -f $containers >/dev/null 2>&1 && say "Removed hold's containers."
    fi
    images=$(podman images --format '{{.Repository}}:{{.Tag}}' 2>/dev/null | grep -E '(^|/)hold-sandbox:')
    if [ -n "$images" ]; then
        # shellcheck disable=SC2086
        podman rmi -f $images >/dev/null 2>&1 && say "Removed the sandbox image:" $images
    fi
fi

if [ -f "$bin/hold" ]; then
    rm -f "$bin/hold" && say "Removed the hold command."
fi
other=$(command -v hold 2>/dev/null || true)
if [ -n "$other" ]; then
    say "Another hold is at $other (not from the installer, maybe go install): remove it yourself."
fi

if [ -d "$home" ]; then
    answer=""
    if (: </dev/tty) 2>/dev/null; then
        printf 'Also delete %s: settings, bot token, paired accounts and conversations? [y/N] ' "$home"
        read -r answer </dev/tty || answer=""
    fi
    case "$answer" in
        y | Y | yes | YES) rm -rf -- "$home" && say "Deleted $home." ;;
        *) say "Kept $home (delete it yourself to remove your data)." ;;
    esac
fi
say "Done. The Telegram bot itself still exists: to delete it, send /deletebot to @BotFather."
