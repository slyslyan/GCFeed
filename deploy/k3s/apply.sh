#!/usr/bin/env bash
set -euo pipefail
umask 077
cd -- "$(dirname -- "$0")"
if [[ ( $# != 1 && $# != 3 ) || ! "$1" =~ ^[0-9a-f]{40}$ ]]; then
  echo '必须指定完整 Git SHA。' >&2
  exit 2
fi
sha=$1
state_dir=/var/lib/gcfeed-update
if [[ $# == 3 ]]; then
  if [[ ! -f "$state_dir/initialized" ]]; then
    echo '请完成 K3s 基础环境和 GCFeed 首次部署后启用 TCR。' >&2
    exit 1
  fi
  exec python3 ./update.py "$sha" --tcr "$2" "$3"
fi
if [[ -f "$state_dir/initialized" ]]; then
  exec python3 ./update.py "$sha"
fi
python3 -c 'from update import verify_local_images; import sys; verify_local_images(sys.argv[1])' "$sha"
k=(/usr/local/bin/k3s kubectl --kubeconfig /etc/rancher/k3s/k3s.yaml)
manifest=$(mktemp)
trap 'rm -f "$manifest"' EXIT
python3 ./prepare.py ./deploy.yaml --sha "$sha" > "$manifest"
"${k[@]}" apply --dry-run=server -f "$manifest" >/dev/null
"${k[@]}" apply -f "$manifest"
for app in mysql redis rabbitmq api worker web; do
  "${k[@]}" -n gcfeed rollout status "deployment/$app" --timeout=8m
done
python3 -c 'from update import verify_feed; verify_feed()'
touch "$state_dir/initialized"
echo "GCFeed 首次上线 $sha，Web 到 Feed 的访问已通过。"
