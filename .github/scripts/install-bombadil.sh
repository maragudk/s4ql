#!/bin/sh
# install-bombadil.sh installs Bombadil, https://github.com/antithesishq/bombadil, for the jobs bombadil
# of CI and of the nightly, which run make site-bombadil: the release binary for x86-64 Linux of
# VERSION, checked against its SHA-256, which GitHub gives as the digest of the release's asset. It
# puts it in the directory $1 and that directory on the job's PATH. Raise VERSION and SHA256 together.
#
# Usage:
#
#	sh install-bombadil.sh DIR

set -eu

VERSION=0.8.0
SHA256=d9d1d2832cb23c874744a4f20526d2064ce8571c31f8ecd01ddf8e1c44da4814

dir=$1
mkdir -p "$dir"
curl -sSfL --retry 3 -o "$dir/bombadil" "https://github.com/antithesishq/bombadil/releases/download/v$VERSION/bombadil-x86_64-linux"
echo "$SHA256  $dir/bombadil" | sha256sum -c -
chmod +x "$dir/bombadil"
echo "$dir" >>"$GITHUB_PATH"
"$dir/bombadil" --version
