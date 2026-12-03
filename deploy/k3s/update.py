#!/usr/bin/env python3
"""Roll the single-node GCFeed deployment to a preloaded Git SHA."""

import argparse
import fcntl
import json
import os
import re
import subprocess
import sys
import time
from pathlib import Path


K3S = "/usr/local/bin/k3s"
WORKLOADS = ("api", "worker", "web")
KUBECTL = (K3S, "kubectl", "--kubeconfig=/etc/rancher/k3s/k3s.yaml", "--namespace=gcfeed")
LOCK = Path("/run/lock/gcfeed-rollout.lock")
PENDING = Path("/var/lib/gcfeed-update/pending.json")
SHA = re.compile(r"[0-9a-f]{40}")


class UpdateError(Exception):
    pass


def release_images(revision):
    if not SHA.fullmatch(revision):
        raise UpdateError("提交号必须是 40 位小写十六进制值")
    return {name: f"gcfeed.local/gcfeed-{'web' if name == 'web' else 'api'}:{revision}"
            for name in WORKLOADS}


def require_cached_images(images):
    result = subprocess.run([K3S, "crictl", "images", "-o", "json"], check=True,
                            stdout=subprocess.PIPE, text=True, timeout=40)
    tags = {tag for image in json.loads(result.stdout)["images"] for tag in (image.get("repoTags") or [])}
    missing = sorted(set(images) - tags)
    if missing:
        raise UpdateError("节点缺少预载镜像：" + ", ".join(missing))


def verify_local_images(revision):
    require_cached_images(release_images(revision).values())


def kubectl(*args, output=False, timeout=40):
    result = subprocess.run([*KUBECTL, *args], check=True, timeout=timeout, text=True,
                            stdout=subprocess.PIPE if output else None)
    return result.stdout


def current_images():
    deployments = json.loads(kubectl("get", "deployment", *WORKLOADS, "-o", "json", output=True))
    images = {}
    for item in deployments["items"]:
        name = item["metadata"]["name"]
        for container in item["spec"]["template"]["spec"]["containers"]:
            if name in WORKLOADS and container["name"] == name:
                images[name] = container["image"]
    validate_images(images)
    return images


def validate_images(images):
    if not isinstance(images, dict) or set(images) != set(WORKLOADS) or not all(
        isinstance(value, str) and value for value in images.values()
    ):
        raise UpdateError("需要 api、worker 和 web 三个 Deployment 及各自的同名容器")


def wait_for_rollout(name):
    kubectl("rollout", "status", "deployment/" + name, "--timeout=240s", timeout=260)


def verify_feed():
    # HTTP is the API server proxy default. The web Service's port is named "http".
    path = "/api/v1/namespaces/gcfeed/services/web:http/proxy/api/feed-items?scene=timeline&limit=1"
    for attempt in range(5):
        try:
            result = json.loads(kubectl("get", "--raw", path, output=True, timeout=12))
            if isinstance(result, dict) and result.get("scene") == "timeline" and isinstance(result.get("items"), list):
                return
        except (subprocess.SubprocessError, OSError, ValueError):
            pass
        if attempt < 4:
            time.sleep(2)
    raise UpdateError("经 web Service 和 Nginx 请求 Feed API 失败，预期 timeline 及 items 数组")


def set_and_wait(name, running, target):
    if running != target:
        kubectl("set", "image", "deployment/" + name, f"{name}={target}")
    wait_for_rollout(name)


def sync_state_directory():
    directory = os.open(PENDING.parent, os.O_RDONLY)
    try:
        os.fsync(directory)
    finally:
        os.close(directory)


def clear_pending():
    PENDING.unlink()
    sync_state_directory()


def restore():
    previous = json.loads(PENDING.read_text())
    validate_images(previous)
    require_cached_images(previous.values())
    current = current_images()
    failures = []
    for name in WORKLOADS:
        try:
            set_and_wait(name, current[name], previous[name])
        except (subprocess.SubprocessError, OSError) as exc:
            failures.append(name)
            print(f"恢复 {name} 失败：{exc}", file=sys.stderr, flush=True)
    if failures:
        raise UpdateError(f"恢复失败：{', '.join(failures)}。已保留 {PENDING} 供下次恢复")
    verify_feed()
    clear_pending()
    print("已恢复变更前的三个镜像。", flush=True)


def update(revision):
    desired = release_images(revision)
    if PENDING.exists():
        print("检测到未完成的更新，先恢复原镜像。", flush=True)
        restore()
    current = current_images()
    # Check both the target and the rollback tags in the node's own CRI store.
    require_cached_images([*desired.values(), *current.values()])
    if current == desired:
        for name in WORKLOADS:
            wait_for_rollout(name)
        verify_feed()
        print(f"三个服务已使用 {revision}，Feed 验收通过。", flush=True)
        return
    PENDING.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    temp = PENDING.with_suffix(".tmp")
    with temp.open("w") as fp:
        json.dump(current, fp)
        fp.flush()
        os.fsync(fp.fileno())
    temp.replace(PENDING)
    sync_state_directory()
    try:
        for name in WORKLOADS:
            set_and_wait(name, current[name], desired[name])
        verify_feed()
    except (subprocess.SubprocessError, OSError, UpdateError):
        print("更新失败，正在恢复变更前的镜像。", file=sys.stderr, flush=True)
        restore()
        raise
    clear_pending()
    print(f"已上线 {revision}。", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("sha", help="已导入本机的镜像所对应的完整 40 位 Git 提交号")
    args = parser.parse_args()
    if not SHA.fullmatch(args.sha):
        parser.error("提交号必须是 40 位小写十六进制值")
    os.umask(0o077)
    with LOCK.open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise UpdateError("已有另一个更新进程在运行") from None
        update(args.sha)


if __name__ == "__main__":
    try:
        main()
    except (UpdateError, OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError) as error:
        print(f"GCFeed 更新失败：{error}", file=sys.stderr)
        sys.exit(1)
