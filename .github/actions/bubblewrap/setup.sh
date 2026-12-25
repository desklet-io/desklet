#!/usr/bin/env bash
set -euo pipefail

sudo apt-get update
sudo apt-get install -y --no-install-recommends bubblewrap
bwrap --version

# the profiles are the ones docs/host.md and docs/server.md give, so CI checks the steps people follow
if [ "$(cat /proc/sys/kernel/apparmor_restrict_unprivileged_userns 2>/dev/null)" = 1 ]; then
  printf 'abi <abi/4.0>,\ninclude <tunables/global>\nprofile bwrap /usr/bin/bwrap flags=(unconfined) {\n  userns,\n  include if exists <local/bwrap>\n}\n' \
    | sudo tee /etc/apparmor.d/bwrap-userns
  sudo apparmor_parser -r /etc/apparmor.d/bwrap-userns
fi

if [ "${DESKLET_CONTAINER_PROFILE:-false}" = true ] && [ "$(cat /sys/module/apparmor/parameters/enabled 2>/dev/null)" = Y ]; then
  printf 'abi <abi/4.0>,\ninclude <tunables/global>\nprofile desklet-host flags=(unconfined) {\n  userns,\n}\n' \
    | sudo tee /etc/apparmor.d/desklet-host
  sudo apparmor_parser -r /etc/apparmor.d/desklet-host
fi

bwrap --unshare-user --unshare-net --ro-bind / / -- true
