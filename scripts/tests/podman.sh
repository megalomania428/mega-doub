#!/usr/bin/env bash
# cspell:ignore aardvark alvistack containernetworking downloadcontent fsSLm graphroot
# cspell:ignore keyrings netavark noninteractive opensuse passt buildah uidmap xUbuntu
# cspell:ignore mariadb
# Prepares a runner of GitHub Actions for the PostgreSQL, MongoDB, MySQL and MariaDB
# stands of integration.sh, which run in rootless podman, and runs as root: podman from
# the repository of alvistack, as podman.sh of the repository container-images does.
# The client programs of the databases run in the containers of the stands, so none is
# installed.
set -euo pipefail
if [[ "${EUID}" -ne 0 ]]; then
  echo 'podman.sh: run it as root, such as with sudo' >&2
  exit 2
fi
apt-get update -y
export DEBIAN_FRONTEND=noninteractive
apt-get purge -y podman golang-github-containers-common golang-github-containers-image \
  aardvark-dns netavark containernetworking-plugins || true
apt-get install -y curl
# shellcheck disable=1091
source '/etc/os-release'
case "${ID}" in
'ubuntu')
  ID='xUbuntu'
  ;;
'debian')
  ID='Debian'
  ;;
esac
mkdir -vp /etc/apt/sources.list.d /etc/apt/keyrings
curl -fsSLm 11 "https://downloadcontent.opensuse.org/repositories/home:/alvistack\
/${ID}_${VERSION_ID}/Release.key" -o /etc/apt/keyrings/alvistack.asc
echo "deb [arch=amd64 signed-by=/etc/apt/keyrings/alvistack.asc] \
https://downloadcontent.opensuse.org/repositories/home:/alvistack/${ID}_${VERSION_ID} \
/" >/etc/apt/sources.list.d/alvistack.list
apt-get update -y
apt-get install -y --no-install-recommends podman podman-netavark passt uidmap
# In alvistack repo podman 6.0 buildah now pulls containers-storage as a hard
# dependency, which ships /usr/share/containers/storage.conf with an active
# graphroot=/var/lib/containers/storage applied to rootless too. That breaks
# unprivileged builds with "mkdir /var/lib/containers/storage: permission
# denied". Shadow the shipped config with a minimal /etc override so rootless
# falls back to $HOME/.local/share/containers/storage and rootful keeps system
# defaults. Existing custom configs are preserved.
if [[ ! -e /etc/containers/storage.conf ]]; then
  cat <<'EOF' >/etc/containers/storage.conf
[storage]
driver = "overlay"
EOF
fi
