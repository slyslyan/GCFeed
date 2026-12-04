#!/usr/bin/env python3
"""Roll the single-node GCFeed deployment to local images or verified TCR digests."""

import argparse
import fcntl
import json
import os
import re
import subprocess
import sys
import time
from pathlib import Path

from registry import IMAGE_PREFIX, PULL_SECRET, verify_and_preload


K3S = "/usr/local/bin/k3s"
WORKLOADS = ("api", "worker", "web")
KUBECTL = (K3S, "kubectl", "--kubeconfig=/etc/rancher/k3s/k3s.yaml", "--namespace=gcfeed")
LOCK = Path("/run/lock/gcfeed-rollout.lock")
PENDING = Path("/var/lib/gcfeed-update/pending.json")
SHA = re.compile(r"[0-9a-f]{40}")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}")


class UpdateError(Exception):
    pass


def release_images(revision, tcr=None):
    if not SHA.fullmatch(revision):
        raise UpdateError("提交号必须是 40 位小写十六进制值")
    if tcr is not None:
        if len(tcr) != 2 or not all(isinstance(d, str) and DIGEST.fullmatch(d) for d in tcr):
            raise UpdateError("TCR 镜像摘要必须是 sha256: 后跟 64 位小写十六进制值")
        api, web = tcr
        return {"api": f"{IMAGE_PREFIX}-api@{api}", "worker": f"{IMAGE_PREFIX}-api@{api}",
                "web": f"{IMAGE_PREFIX}-web@{web}"}
    return {name: f"gcfeed.local/gcfeed-{'web' if name == 'web' else 'api'}:{revision}"
            for name in WORKLOADS}


def require_cached_images(images):
    local = {image for image in images if image.startswith("gcfeed.local/")}
    if not local:
        return
    result = subprocess.run([K3S, "crictl", "images", "-o", "json"], check=True,
                            stdout=subprocess.PIPE, text=True, timeout=40)
    tags = {tag for image in json.loads(result.stdout)["images"] for tag in (image.get("repoTags") or [])}
    missing = sorted(local - tags)
    if missing:
        raise UpdateError("节点缺少预载镜像：" + ", ".join(missing))


def verify_local_images(revision):
    require_cached_images(release_images(revision).values())


def kubectl(*args, output=False, timeout=40):
    result = subprocess.run([*KUBECTL, *args], check=True, timeout=timeout, text=True,
                            stdout=subprocess.PIPE if output else None)
    return result.stdout


def release_state(images):
    state = {}
    for name, image in images.items():
        tcr = image.startswith(f"{IMAGE_PREFIX}-")
        state[name] = {"image": image, "imagePullPolicy": "IfNotPresent" if tcr else "Never",
                       "tcrPullSecret": tcr}
    return state


def current_state():
    deployments = json.loads(kubectl("get", "deployment", *WORKLOADS, "-o", "json", output=True))
    state = {}
    for item in deployments["items"]:
        name = item["metadata"]["name"]
        pod = item["spec"]["template"]["spec"]
        for container in pod["containers"]:
            if name in WORKLOADS and container["name"] == name:
                state[name] = {"image": container["image"], "imagePullPolicy": container["imagePullPolicy"],
                               "tcrPullSecret": any(secret["name"] == PULL_SECRET
                                                    for secret in pod.get("imagePullSecrets", []))}
    validate_state(state)
    return state


def validate_state(state):
    if not isinstance(state, dict) or set(state) != set(WORKLOADS) or not all(
        isinstance(value, dict) and isinstance(value.get("image"), str) and value["image"]
        and value.get("imagePullPolicy") in ("IfNotPresent", "Never", "Always")
        and isinstance(value.get("tcrPullSecret"), bool) for value in state.values()
    ):
        raise UpdateError("api、worker 和 web 的部署镜像或拉取配置不完整")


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
        pod = {"containers": [{"name": name, "image": target["image"], "imagePullPolicy": target["imagePullPolicy"]}]}
        if running["tcrPullSecret"] != target["tcrPullSecret"]:
            secret = {"name": PULL_SECRET}
            if not target["tcrPullSecret"]:
                secret["$patch"] = "delete"
            pod["imagePullSecrets"] = [secret]
        kubectl("patch", "deployment/" + name, "--type=strategic", "-p",
                json.dumps({"spec": {"template": {"spec": pod}}}))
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
    current = current_state()
    # Older local-only releases journaled just the image reference of each workload.
    if isinstance(previous, dict) and set(previous) == set(WORKLOADS) and all(
        isinstance(image, str) and image for image in previous.values()
    ):
        legacy = release_state(previous)
        for name, image in previous.items():
            if not image.startswith(("gcfeed.local/", f"{IMAGE_PREFIX}-")):
                legacy[name] = {**current[name], "image": image}
        previous = legacy
    validate_state(previous)
    require_cached_images(value["image"] for value in previous.values())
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


def update(revision, tcr=None):
    images = release_images(revision, tcr)
    desired = release_state(images)
    if PENDING.exists():
        print("检测到未完成的更新，先恢复原镜像。", flush=True)
        restore()
    current = current_state()
    require_cached_images([*images.values(), *(value["image"] for value in current.values())])
    if tcr is not None:
        print("正在校验并预载 TCR 镜像。", flush=True)
        verify_and_preload(revision, *tcr)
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
    parser.add_argument("sha", help="完整的 40 位 Git 提交号，默认使用已导入本机的镜像")
    parser.add_argument("--tcr", nargs=2, metavar=("API_DIGEST", "WEB_DIGEST"), help="使用两个 TCR 镜像摘要")
    args = parser.parse_args()
    if not SHA.fullmatch(args.sha):
        parser.error("提交号必须是 40 位小写十六进制值")
    os.umask(0o077)
    with LOCK.open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise UpdateError("已有另一个更新进程在运行") from None
        update(args.sha, args.tcr)


if __name__ == "__main__":
    try:
        main()
    except (UpdateError, OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError) as error:
        print(f"GCFeed 更新失败：{error}", file=sys.stderr)
        sys.exit(1)
