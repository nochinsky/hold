#!/bin/sh
# hold uninstaller. Removes hold's systemd user service (if you made one), its sandbox
# containers and image (Podman) and the hold command, then asks before deleting ~/.hold
# (settings, bot token, paired accounts, conversations). Podman stays installed. What's left
# of lobsta, hold's name before 0.9, goes the same way.
#
#   curl -fsSL https://raw.githubusercontent.com/nochinsky/hold/main/uninstall.sh | sh
set -u

say() { printf '%s\n' "$*"; }
has() { command -v "$1" >/dev/null 2>&1; }
bin="${XDG_BIN_HOME:-$HOME/.local/bin}"   # where the installer put hold
home="${HOLD_HOME:-${LOBSTA_HOME:-$HOME/.hold}}"
old="$HOME/.lobsta"   # lobsta's, until hold first starts and moves it
case "$home" in
    "" | / | "$HOME" | "$HOME/") say "HOLD_HOME is $home: that's not a hold folder; not touching it." >&2; exit 1 ;;
esac

units="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"   # the README's optional service
for name in hold lobsta; do   # stopped first: one running as the service holds the lock
    if [ -f "$units/$name.service" ] && has systemctl; then
        systemctl --user stop "$name" >/dev/null 2>&1 || true
    fi
done

for lock in "$home/hold.lock" "$home/lobsta.lock" "$old/lobsta.lock"; do
    if [ -f "$lock" ] && has flock && ! flock -n "$lock" true; then
        name=${lock##*/}
        say "${name%.lock} is running. Stop it first (Ctrl+C in its terminal), then run this again." >&2
        exit 1
    fi
done

for name in hold lobsta; do
    if [ -f "$units/$name.service" ]; then
        if has systemctl; then systemctl --user disable "$name" >/dev/null 2>&1 || true; fi
        rm -f "$units/$name.service" && say "Stopped and removed the $name service."
        if has systemctl; then systemctl --user daemon-reload >/dev/null 2>&1 || true; fi
    fi
done

if has podman; then
    containers=$(podman ps -aq --filter label=hold.sandbox 2>/dev/null
        podman ps -aq --filter label=lobsta.sandbox 2>/dev/null)
    if [ -n "$containers" ]; then
        # shellcheck disable=SC2086
        podman rm -f $containers >/dev/null 2>&1 && say "Removed hold's containers."
    fi
    images=$(podman images --format '{{.Repository}}:{{.Tag}}' 2>/dev/null | grep -E '(^|/)(hold|lobsta)-sandbox:')
    if [ -n "$images" ]; then
        # shellcheck disable=SC2086
        podman rmi -f $images >/dev/null 2>&1 && say "Removed the sandbox image:" $images
    fi
fi

for name in hold lobsta; do
    if [ -f "$bin/$name" ]; then
        rm -f "$bin/$name" && say "Removed the $name command."
    fi
    other=$(command -v "$name" 2>/dev/null || true)
    if [ -n "$other" ]; then
        say "Another $name is at $other (not from the installer, maybe go install): remove it yourself."
    fi
done

delete() {   # delete FOLDER if the user says so
    answer=""
    if (: </dev/tty) 2>/dev/null; then
        printf 'Also delete %s: settings, bot token, paired accounts and conversations? [y/N] ' "$1"
        read -r answer </dev/tty || answer=""
    fi
    case "$answer" in
        y | Y | yes | YES) rm -rf -- "$1" && say "Deleted $1." ;;
        *) say "Kept $1 (delete it yourself to remove your data)." ;;
    esac
}
if [ -d "$home" ]; then delete "$home"; fi
if [ "$old" != "$home" ] && [ -d "$old" ]; then delete "$old"; fi
say "Done. The Telegram bot itself still exists: to delete it, send /deletebot to @BotFather."
