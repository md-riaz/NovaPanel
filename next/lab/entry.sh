#!/usr/bin/env bash
set -euo pipefail
bash /lab/deploy/provision.sh
install -d -m 0755 /run/php

config=/etc/novapanel/novapanel.env
if [[ ! -f $config ]]; then
    (
        umask 077
        key=$(novapanel key:generate --show)
        [[ $key =~ ^base64:[a-zA-Z0-9+/]+=*$ ]]
        printf 'APP_KEY=%s\n' "$key"
        cat /lab/deploy/novapanel.env.example
        printf '\nPANEL_PUBLIC_ADDRESS=127.0.0.1:80\nPANEL_PUBLIC_IP=127.0.0.1\n'
        printf 'PANEL_DNS_RESOLVER=127.0.0.1:8053\nPANEL_ACME_URL=https://localhost:14000/dir\nPANEL_ACME_EMAIL=lab@example.test\n'
    ) > "$config.tmp"
    mv -T "$config.tmp" "$config"
fi
set -a
. "$config"
set +a
export REQUESTS_CA_BUNDLE=/lab/pebble-certs/pebble.minica.pem
export SSL_CERT_FILE="$REQUESTS_CA_BUNDLE"
export PEBBLE_VA_NOSLEEP=1 PEBBLE_WFE_NONCEREJECT=0 PEBBLE_AUTHZREUSE=0
cd /var/lib/novapanel/app
(umask 0007; setpriv --reuid novapanel-web --regid novapanel-app --clear-groups --no-new-privs sh -ec '
    : >> "${PANEL_DB_PATH:?}"
    chmod 0660 -- "$PANEL_DB_PATH"
    exec novapanel migrate --force
')
if [[ ${1:-} == bootstrap-smoke ]]; then
    exec python3 /lab/scenario.py bootstrap-smoke
fi
novapanel recover-configuration
cd /lab
exec /usr/bin/supervisord -n -c /lab/supervisor.conf
