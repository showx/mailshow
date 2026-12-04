#!/usr/bin/env bash
set -euo pipefail

if [[ ${1:-} == --help || ${1:-} == -h ]]; then
    echo '用法：MAILSHOW_TARGET=user@host bash deploy/publish.sh [install.sh 的参数]'
    exit 0
fi

target=${MAILSHOW_TARGET:?请设置部署目标，例如 MAILSHOW_TARGET=root@192.0.2.10}
# SSH passes the remote command through a shell. Only domain names, addresses
# and installer switches are needed, all of which fit this character set.
for arg in "$@"; do
    [[ $arg =~ ^[a-zA-Z0-9.-]+$ ]] || { echo '安装参数仅支持域名、IPv4 地址和选项。' >&2; exit 1; }
done

cd "$(dirname "$0")/.."
go test ./...
python_cmd=${PYTHON:-python}
if [[ -z ${PYTHON:-} ]] && ! command -v python >/dev/null; then python_cmd=python3; fi
if [[ ${1:-} == --cli-only ]]; then
    "$python_cmd" deploy/package.py --cli-only amd64
    file=mailshow-cli-linux-amd64.tar.gz
else
    "$python_cmd" deploy/package.py --test-web amd64
    file=mailshow-linux-amd64.tar.gz
fi
digest=$(sha256sum "release/$file")
digest=${digest%% *}
ssh_opts=(-o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=10)
stage=$(ssh -T "${ssh_opts[@]}" -- "$target" 'mktemp -d /tmp/mailshow-publish.XXXXXXXXXX')
[[ $stage =~ ^/tmp/mailshow-publish\.[a-zA-Z0-9]{10}$ ]] || { echo '服务器临时目录无效。' >&2; exit 1; }
cleanup() { ssh -T "${ssh_opts[@]}" -- "$target" "rm -rf -- '$stage'"; }
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
scp "${ssh_opts[@]}" -- "release/$file" "$target:$stage/$file"
ssh -T "${ssh_opts[@]}" -- "$target" sh -s -- "$stage" "$file" "$digest" "$@" <<'REMOTE'
set -eu
cd "$1"
printf '%s  %s\n' "$3" "$2" | sha256sum -c -
tar -xzf "$2"
shift 3
if [ "$(id -u)" = 0 ]; then
    exec sh mailshow/deploy/install.sh "$@"
fi
exec sudo -n sh mailshow/deploy/install.sh "$@"
REMOTE
