#!/usr/bin/env bash
# Publishes the release's deb and rpm packages to the signed apt and dnf repositories at packages.marmotdata.io, an R2 bucket. The release workflow runs it, and so can a local test against a directory.
#
# Usage: scripts/packages-repo.sh <rclone remote> <directory with the new .deb and .rpm files>
#
# It pulls the whole repository from the remote, adds the new packages, keeps the newest PACKAGES_KEEP versions, rebuilds and signs the metadata and pushes it back: packages first, then the metadata files named by their hash, then the indexes, so a client never reads an index that names a missing file.
#
# Environment:
#   PACKAGES_GPG_KEY_FILE         armoured private signing key (required)
#   PACKAGES_GPG_PASSPHRASE_FILE  file holding its passphrase, if it has one
#   PACKAGES_BASE_URL             where the repository is served (default https://packages.marmotdata.io)
#   PACKAGES_KEEP                 versions to keep (default 10)
#   RCLONE                        rclone binary (default rclone); the remote comes from RCLONE_CONFIG_* variables
#
# Layout:
#   /marmot.asc, /marmot.gpg                       public key, armoured and binary
#   /deb/dists/stable/...                          apt suite "stable", component "main", amd64 and arm64
#   /deb/pool/main/marmot_<version>_linux_<arch>.deb
#   /rpm/marmot.repo, /rpm/repodata/...            dnf repository
#   /rpm/packages/marmot_<version>_linux_<arch>.rpm
#
# A package file already published is never replaced: the edge caches package files for a year, so a rebuilt file under the same name would not match the index.
set -euo pipefail

remote=${1:?usage: packages-repo.sh <rclone remote> <package directory>}
dist=${2:?usage: packages-repo.sh <rclone remote> <package directory>}
: "${PACKAGES_GPG_KEY_FILE:?PACKAGES_GPG_KEY_FILE must name the armoured private signing key}"
base_url=${PACKAGES_BASE_URL:-https://packages.marmotdata.io}
keep=${PACKAGES_KEEP:-10}
rclone=${RCLONE:-rclone}
dist=$(cd "$dist" && pwd)

for tool in "$rclone" gpg apt-ftparchive createrepo_c rpmsign gzip; do
  command -v "$tool" >/dev/null || { echo "packages-repo: $tool is not installed" >&2; exit 1; }
done

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
repo=$work/repo
mkdir -p "$repo"

# A keyring of its own, so the runner's or a person's keyring is never touched.
export GNUPGHOME=$work/gnupg
mkdir -m 700 "$GNUPGHOME"
gpg_args=(--batch --yes --pinentry-mode loopback)
if [ -n "${PACKAGES_GPG_PASSPHRASE_FILE:-}" ]; then
  gpg_args+=(--passphrase-file "$PACKAGES_GPG_PASSPHRASE_FILE")
fi
gpg --batch --import "$PACKAGES_GPG_KEY_FILE" 2>/dev/null
fpr=$(gpg --batch --with-colons --list-secret-keys | awk -F: '/^fpr:/ {print $10; exit}')
[ -n "$fpr" ] || { echo "packages-repo: PACKAGES_GPG_KEY_FILE holds no secret key" >&2; exit 1; }
gpg_sign=(gpg "${gpg_args[@]}" --local-user "$fpr")
echo "packages-repo: signing with $fpr"

echo "packages-repo: pulling $remote"
"$rclone" copy "$remote" "$repo"

mkdir -p "$repo/deb/pool/main" "$repo/deb/dists/stable/main" "$repo/rpm/packages" "$repo/rpm/repodata"

# The metadata files the published indexes name, kept for clients and edges still holding the old index.
old_repodata=()
if [ -f "$repo/rpm/repodata/repomd.xml" ]; then
  mapfile -t old_repodata < <(grep -o 'href="repodata/[^"]*"' "$repo/rpm/repodata/repomd.xml" | sed 's|href="repodata/||; s|"$||')
fi
mkdir -p "$work/old-repodata"
cp -a "$repo/rpm/repodata/." "$work/old-repodata/"

added=0
shopt -s nullglob
for f in "$dist"/*.deb; do
  dest=$repo/deb/pool/main/$(basename "$f")
  if [ -e "$dest" ]; then
    echo "packages-repo: $(basename "$f") is already published, keeping it"
  else
    cp "$f" "$dest"
    added=$((added + 1))
  fi
done
for f in "$dist"/*.rpm; do
  dest=$repo/rpm/packages/$(basename "$f")
  if [ -e "$dest" ]; then
    echo "packages-repo: $(basename "$f") is already published, keeping it"
  else
    cp "$f" "$dest"
    rpmsign --addsign \
      --define "_gpg_name $fpr" \
      --define "_gpg_path $GNUPGHOME" \
      --define "__gpg $(command -v gpg)" \
      --define "_gpg_sign_cmd_extra_args ${gpg_args[*]}" \
      "$dest" >/dev/null
    added=$((added + 1))
  fi
done
echo "packages-repo: added $added package files"

# Keep the newest $keep versions, by version order of marmot_<version>_linux_<arch>.<ext>.
mapfile -t versions < <(
  for f in "$repo"/deb/pool/main/marmot_*.deb "$repo"/rpm/packages/marmot_*.rpm; do
    basename "$f" | sed -E 's/^marmot_(.+)_linux_[^_]+\.(deb|rpm)$/\1/'
  done | sort -uV
)
if [ "${#versions[@]}" -gt "$keep" ]; then
  for v in "${versions[@]:0:${#versions[@]}-keep}"; do
    echo "packages-repo: dropping $v"
    rm -f "$repo"/deb/pool/main/marmot_"$v"_linux_*.deb "$repo"/rpm/packages/marmot_"$v"_linux_*.rpm
  done
fi

# apt: one suite for every distribution. By-hash copies of the indexes let a client that met a stale InRelease at the edge still fetch the indexes it names; apt-ftparchive keeps the newest six per architecture, three generations of Packages and Packages.gz.
echo "packages-repo: building the apt repository"
(
  cd "$repo/deb"
  for arch in amd64 arm64; do
    dir=dists/stable/main/binary-$arch
    mkdir -p "$dir"
    apt-ftparchive --arch "$arch" packages pool/main >"$dir/Packages"
    gzip -9nkf "$dir/Packages"
  done
  apt-ftparchive \
    -o APT::FTPArchive::DoByHash=true \
    -o APT::FTPArchive::By-Hash-Keep=6 \
    -o APT::FTPArchive::Release::Origin=Marmot \
    -o APT::FTPArchive::Release::Label=Marmot \
    -o APT::FTPArchive::Release::Suite=stable \
    -o APT::FTPArchive::Release::Codename=stable \
    -o APT::FTPArchive::Release::Components=main \
    -o "APT::FTPArchive::Release::Architectures=amd64 arm64" \
    -o "APT::FTPArchive::Release::Description=Marmot packages" \
    release dists/stable >"$work/Release"
  mv "$work/Release" dists/stable/Release
  "${gpg_sign[@]}" --clearsign --output dists/stable/InRelease dists/stable/Release
  "${gpg_sign[@]}" --armor --detach-sign --output dists/stable/Release.gpg dists/stable/Release
)

# dnf: one repository for both architectures, with signed packages and signed metadata.
echo "packages-repo: building the dnf repository"
createrepo_c --quiet --general-compress-type=gz --no-database "$repo/rpm" >/dev/null
for f in "${old_repodata[@]}"; do
  if [ ! -e "$repo/rpm/repodata/$f" ] && [ -e "$work/old-repodata/$f" ]; then
    cp -a "$work/old-repodata/$f" "$repo/rpm/repodata/$f"
  fi
done
"${gpg_sign[@]}" --armor --detach-sign --output "$repo/rpm/repodata/repomd.xml.asc" "$repo/rpm/repodata/repomd.xml"
cat >"$repo/rpm/marmot.repo" <<EOF
[marmot]
name=Marmot
baseurl=$base_url/rpm
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey=$base_url/marmot.asc
EOF

gpg --batch --armor --export "$fpr" >"$repo/marmot.asc"
gpg --batch --export "$fpr" >"$repo/marmot.gpg"

# Push in the order that keeps every published index whole. Files named by version or hash never change, so the edge keeps them; the rest it keeps for five minutes.
immutable="Cache-Control: public, max-age=31536000, immutable"
mutable="Cache-Control: public, max-age=300"
# push <Cache-Control header> <rclone filter rule>...: copies only the files the rules include.
push() {
  local header=$1 rules=()
  shift
  for r in "$@"; do rules+=(--filter "$r"); done
  "$rclone" copy "$repo" "$remote" --header-upload "$header" "${rules[@]}" --filter "- **"
}
echo "packages-repo: pushing to $remote"
push "$immutable" "+ /deb/pool/**" "+ /rpm/packages/**"
push "$immutable" "+ /deb/dists/stable/main/binary-*/by-hash/**" "- /rpm/repodata/repomd.xml*" "+ /rpm/repodata/**"
push "$mutable" "+ /deb/dists/stable/main/binary-*/Packages*" "+ /marmot.asc" "+ /marmot.gpg" "+ /rpm/marmot.repo"
push "$mutable" "+ /rpm/repodata/repomd.xml"
push "$mutable" "+ /rpm/repodata/repomd.xml.asc"
push "$mutable" "+ /deb/dists/stable/Release" "+ /deb/dists/stable/Release.gpg"
push "$mutable" "+ /deb/dists/stable/InRelease"
# Last, delete what the new indexes no longer name: dropped versions and old metadata. Everything else is already there, so this only deletes.
"$rclone" sync "$repo" "$remote" --header-upload "$mutable"
echo "packages-repo: done"
