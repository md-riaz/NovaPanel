#!/bin/sh
set -eu

# Pause once at validation, after the executor publishes the candidate files.
if [ "$#" = 1 ] && [ "$1" = -t ] && [ -p /run/novapanel-lab-nginx-gate ]; then
    printf '%s\n' "$$" > /run/novapanel-lab-nginx-paused
    IFS= read -r unused < /run/novapanel-lab-nginx-gate
fi
exec /usr/sbin/nginx-real "$@"
