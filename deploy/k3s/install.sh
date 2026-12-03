#!/usr/bin/env bash
set -euo pipefail
umask 077
cd -- "$(dirname -- "$0")"

if [[ "$(id -u)" != 0 ]]; then
  echo '请在 K3s 服务器用 sudo bash deploy/k3s/install.sh 运行。' >&2
  exit 1
fi
if [[ "$(uname -m)" != x86_64 ]]; then
  echo '当前发布工作流生成 linux/amd64 镜像，目标主机需要 x86_64。' >&2
  exit 1
fi
k=(/usr/local/bin/k3s kubectl --kubeconfig /etc/rancher/k3s/k3s.yaml)
"${k[@]}" get storageclass local-path >/dev/null
"${k[@]}" wait --for=condition=Ready node --all --timeout=60s
if ! python3 -c 'import yaml' >/dev/null 2>&1; then
  echo '需先安装 PyYAML。在 Ubuntu 上运行 apt-get update && apt-get install -y python3-yaml。' >&2
  exit 1
fi
exec 9>/run/lock/gcfeed-update.lock
flock -n 9 || { echo '已有部署正在运行，请稍后再试。' >&2; exit 1; }
if [[ -e /var/lib/gcfeed-update/pending.json ]]; then
  echo '上一次发布尚未完成。请先运行已安装的 gcfeed-update 恢复。' >&2
  exit 1
fi

sh ./init-config.sh
python3 ./registry-auth.py
sha=$(python3 ./update.py --print-sha)
manifest=$(mktemp)
trap 'rm -f "$manifest"' EXIT
python3 ./prepare.py --sha "$sha" --pull-secret ghcr-pull > "$manifest"
"${k[@]}" apply --dry-run=server -f "$manifest" >/dev/null
"${k[@]}" apply -f "$manifest"
for app in mysql redis rabbitmq api worker web; do
  "${k[@]}" -n gcfeed rollout status "deployment/$app" --timeout=8m
done
python3 -c 'from update import verify_feed; verify_feed()'

install -m 0755 update.py /usr/local/sbin/gcfeed-update
install -m 0644 gcfeed-update.service gcfeed-update.timer /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now gcfeed-update.timer
echo "已上线 $sha，Feed 检查通过，自动更新已启用。"
