#!/usr/bin/env bash
set -euo pipefail

[[ $EUID == 0 ]] || { echo 'Run as root.' >&2; exit 1; }
. /etc/os-release
[[ $ID == ubuntu && $VERSION_ID == 24.04 ]] || { echo 'Ubuntu 24.04 required.' >&2; exit 1; }

getent group novapanel-app >/dev/null || groupadd --system novapanel-app
check_group() {
    local name=$1 allowed_primary=${2:-} group gid members
    group=$(getent group "$name")
    IFS=: read -r _ _ gid members <<< "$group"
    [[ -z $members ]] && getent passwd | awk -F: -v gid="$gid" -v allowed="$allowed_primary" '$4 == gid && $1 != allowed { unsafe=1 } END { exit unsafe }'
}
check_group novapanel-app || { echo 'Refusing to share the app group with an existing account.' >&2; exit 1; }
for account in novapanel-web novapanel-worker; do
    id "$account" >/dev/null 2>&1 || useradd --system --user-group --no-create-home --home-dir /nonexistent \
        --shell /usr/sbin/nologin --comment 'NovaPanel Next service account' "$account"
    passwd=$(getent passwd "$account")
    IFS=: read -r _ _ uid _ marker home shell <<< "$passwd"
    [[ $uid -gt 0 && $marker == 'NovaPanel Next service account' && $home == /nonexistent && $shell == /usr/sbin/nologin && \
        $(id -gn "$account") == "$account" && $(id -Gn "$account") == "$account" ]] && check_group "$account" "$account" || {
        echo "Refusing an unexpected $account account configuration." >&2
        exit 1
    }
done
install -d -o root -g root -m 0755 /opt/novapanel /opt/novapanel/releases /var/lib/novapanel
install -d -o root -g root -m 0750 /run/novapanel-runtime
install -d -o root -g root -m 0700 /etc/novapanel
install -d -o root -g root -m 0711 /var/lib/novapanel/runtime
install -d -o root -g novapanel-app -m 2770 /var/lib/novapanel/app
