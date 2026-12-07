#!/usr/bin/env bash
# cspell:ignore aardvark alvistack containernetworking downloadcontent fpr fsSLm gnupg
# cspell:ignore graphroot homedir keyrings netavark noninteractive opensuse passt pgdg
# cspell:ignore buildah uidmap xUbuntu
# Prepares a runner of GitHub Actions for the PostgreSQL stand of integration.sh and
# runs as root: podman from the repository of alvistack, as podman.sh of the repository
# container-images does, and the client programs of PostgreSQL 18 from PGDG.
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
# The image of the runner has removed PGDG after the installation of PostgreSQL 16, so
# the repository comes back by hand, without apt.postgresql.org.sh of postgresql-common.
apt-get install -y gpg
pgdg_key='/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc'
pgdg_fpr='B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8'
install -d /usr/share/postgresql-common/pgdg
curl -fsSLm 11 --retry 3 --retry-delay 2 --retry-all-errors \
  'https://www.postgresql.org/media/keys/ACCC4CF8.asc' -o "${pgdg_key}"
# APT trusts every key of the file, so it must hold the one key that the download page
# of PostgreSQL names; gpg gets an empty home, not the one of root or of the runner.
gnupg="$(mktemp -d)"
trap 'rm -rf "${gnupg}"' EXIT
gpg_rc=0
keys="$(gpg --homedir "${gnupg}" --show-keys --with-colons "${pgdg_key}")" || gpg_rc=$?
pubs="$(grep -c '^pub:' <<<"${keys}" || true)"
primary="$(grep -m 1 '^fpr:' <<<"${keys}" | cut -d: -f10 || true)"
if [[ "${gpg_rc}" != 0 || "${pubs}" != 1 || "${primary}" != "${pgdg_fpr}" ]]; then
  echo "podman.sh: ${pgdg_key} is not the only key ${pgdg_fpr} of PGDG" >&2
  rm -f "${pgdg_key}"
  exit 1
fi
cat <<EOF >/etc/apt/sources.list.d/pgdg.sources
Types: deb
URIs: https://apt.postgresql.org/pub/repos/apt
Suites: ${VERSION_CODENAME}-pgdg
Architectures: amd64
Components: main
Signed-By: ${pgdg_key}
EOF
apt-get update -y
apt-get install -y --no-install-recommends postgresql-client-18
