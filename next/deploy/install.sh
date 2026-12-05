#!/usr/bin/env bash
set -euo pipefail
umask 077

usage() {
    echo 'Usage: install.sh install <release-id> <binary> | upgrade <release-id> <binary> | rollback <compatible-release-id>' >&2
    exit 2
}

[[ $EUID == 0 ]] || { echo 'Run as root.' >&2; exit 1; }
. /etc/os-release
[[ $ID == ubuntu && $VERSION_ID == 24.04 ]] || { echo 'Ubuntu 24.04 required.' >&2; exit 1; }
mode=${1:-}
release=${2:-}
[[ $release =~ ^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$ ]] || usage
case $mode in
    install|upgrade) [[ $# == 3 && -f $3 ]] || usage ;;
    rollback) [[ $# == 2 ]] || usage ;;
    *) usage ;;
esac

deploy=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
base=/opt/novapanel
target=$base/releases/$release
config=/etc/novapanel/novapanel.env
exec 9>/run/lock/novapanel-install.lock
flock -n 9 || { echo 'Another NovaPanel installation is in progress.' >&2; exit 1; }

previous=$(readlink "$base/current" || true)
case $mode in
    install) [[ -z $previous || $previous == "$target" ]] || { echo 'Use upgrade to switch releases.' >&2; exit 1; } ;;
    upgrade|rollback) [[ -n $previous && -x $previous/novapanel && -f $config ]] || { echo 'No installed release or configuration.' >&2; exit 1; } ;;
esac

if [[ $mode == install ]]; then
    default_site=/etc/nginx/sites-enabled/default
    if [[ -e $default_site || -L $default_site ]]; then
        echo 'Review and disable the Nginx default site before installing; it was not changed.' >&2
        exit 1
    fi
    apt-get update
    DEBIAN_FRONTEND=noninteractive apt-get install -y nginx php8.3-fpm acl certbot ca-certificates curl
    if [[ $(readlink "$default_site" || true) == /etc/nginx/sites-available/default ]]; then
        unlink "$default_site"
        nginx -t
        systemctl try-reload-or-restart nginx.service
    fi
    bash "$deploy/provision.sh"
fi

if [[ $mode != rollback ]]; then
    install -d -m 0755 "$target"
    if [[ -e $target/novapanel ]]; then
        cmp -s -- "$3" "$target/novapanel" || { echo 'Release IDs are immutable.' >&2; exit 1; }
    else
        install -m 0755 -- "$3" "$target/novapanel.new"
        mv -T -- "$target/novapanel.new" "$target/novapanel"
    fi
else
    [[ -x $target/novapanel ]] || { echo 'Unknown rollback release.' >&2; exit 1; }
fi
roles=(web worker runtime recovery)
for role in "${roles[@]}"; do
    unit=novapanel-$role.service
    if [[ $mode != rollback ]]; then
        if [[ -e $target/$unit ]]; then
            cmp -s -- "$deploy/$unit" "$target/$unit" || { echo 'Release units are immutable.' >&2; exit 1; }
        else
            install -m 0644 "$deploy/$unit" "$target/$unit"
        fi
    fi
    [[ -f $target/$unit ]] || { echo "Missing $release/$unit." >&2; exit 1; }
done

if [[ ! -e $config ]]; then
    key=$(cd "$target" && "$target/novapanel" key:generate --show)
    [[ $key =~ ^base64:[a-zA-Z0-9+/]+=*$ ]] || { echo 'Unexpected key:generate output.' >&2; exit 1; }
    {
        printf 'APP_KEY=%s\n' "$key"
        cat "$deploy/novapanel.env.example"
    } > "$config.new"
    mv -T -- "$config.new" "$config"
fi

stop_panel() {
    systemctl stop novapanel-web.service novapanel-worker.service novapanel-runtime.service
}

activate() {
    for role in "${roles[@]}"; do
        install -m 0644 "$1/novapanel-$role.service" "/etc/systemd/system/novapanel-$role.service" || return
    done
    systemctl daemon-reload || return
    ln -sfnT -- "$1" "$base/current.new" || return
    mv -Tf -- "$base/current.new" "$base/current" || return
    systemctl enable novapanel-recovery.service || return
    systemctl enable --now nginx.service php8.3-fpm.service novapanel-runtime.service novapanel-worker.service novapanel-web.service
}

recover() {
    local result=$?
    trap - EXIT
    if (( result != 0 )) && [[ -n $previous ]]; then
        echo 'Activation failed; restarting the previous release without reverting persistent state.' >&2
        stop_panel && activate "$previous" || echo 'Previous release did not restart; see INSTALL.md recovery.' >&2
    fi
    exit "$result"
}

trap recover EXIT
if [[ -n $previous ]]; then stop_panel; fi
if [[ $mode != rollback ]]; then
    systemd-run --quiet --wait --pipe --collect --expand-environment=no \
        -p User=novapanel-web -p Group=novapanel-app -p UMask=0007 \
        -p WorkingDirectory=/var/lib/novapanel/app -p "EnvironmentFile=$config" \
        -p ProtectSystem=strict -p ReadWritePaths=/var/lib/novapanel/app -p ProtectHome=yes \
        /bin/sh -ec '
            : >> "${PANEL_DB_PATH:?}"
            chmod 0660 -- "$PANEL_DB_PATH"
            exec "$1" migrate --force
        ' migrate "$target/novapanel"
fi
activate "$target"
for attempt in {1..30}; do
    if systemctl is-active --quiet novapanel-worker.service && \
        systemd-run --quiet --wait --pipe --collect -p User=novapanel-worker \
            -p Group=novapanel-worker -p "EnvironmentFile=$config" \
            /bin/sh -c 'test -S "$PANEL_RUNTIME_SOCKET" && test -w "$PANEL_RUNTIME_SOCKET" && exec curl --noproxy "*" -fsS --max-time 1 -o /dev/null "http://$PANEL_LISTEN/up"'; then
        exit 0
    fi
    sleep 1
done
echo 'NovaPanel failed its startup checks.' >&2
exit 1
