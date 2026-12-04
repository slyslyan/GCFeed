#!/usr/bin/env bash
set -euo pipefail
umask 077
cd -- "$(dirname -- "$0")"

if [[ "$(id -u)" != 0 || "$(uname -m)" != x86_64 ]]; then
  echo '请在 x86_64 K3s 服务器上以 root 身份运行。' >&2
  exit 1
fi
if [[ $# != 1 || ! "$1" =~ ^ssh-ed25519\ [A-Za-z0-9+/]+={0,2}(\ [A-Za-z0-9_-]+)?$ ]]; then
  echo "用法：sudo bash deploy/k3s/install.sh 'ssh-ed25519 公钥内容 gcfeed-actions-deploy'" >&2
  exit 2
fi
ssh-keygen -lf /dev/stdin <<< "$1" >/dev/null
if ! python3 -c 'import yaml' >/dev/null 2>&1; then
  echo 'Ubuntu 请先执行 apt-get update && apt-get install -y python3-yaml。' >&2
  exit 1
fi
k=(/usr/local/bin/k3s kubectl --kubeconfig /etc/rancher/k3s/k3s.yaml)
"${k[@]}" get storageclass local-path >/dev/null
"${k[@]}" wait --for=condition=Ready node --all --timeout=60s
exec 9>/run/lock/gcfeed-update.lock
flock -n 9 || { echo '已有部署正在运行，请稍后重试。' >&2; exit 1; }

sh ./init-config.sh
target=/opt/gcfeed-deploy
install -d -m 0700 "$target" /var/lib/gcfeed-update /root/.ssh
install -m 0700 receive.py apply.sh "$target/"
install -m 0600 registry.py update.py prepare.py ../../apps/deploy.yaml "$target/"
touch /root/.ssh/authorized_keys
chmod 0600 /root/.ssh/authorized_keys
entry="restrict,command=\"$target/receive.py\" $1"
if ! grep -Fxq -- "$entry" /root/.ssh/authorized_keys; then
  printf '\n%s\n' "$entry" >> /root/.ssh/authorized_keys
fi
echo 'GCFeed 接收端已就绪。可从 GitHub Actions 运行 main 分支的部署工作流。'
