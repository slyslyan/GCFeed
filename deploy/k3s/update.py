#!/usr/bin/env python3
"""Roll the gcfeed namespace to the published production revision or a given Git SHA."""

import argparse
import base64
import fcntl
import hashlib
import json
import os
import platform
import re
import subprocess
import sys
import time
from http.client import HTTPException
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import Request, urlopen


IMAGE_PREFIX = "slyslyan/gcfeed-k3s"
WEB_REPO = IMAGE_PREFIX + "-web"
WORKLOADS = ("api", "worker", "web")
KUBECTL = ("/usr/local/bin/k3s", "kubectl", "--kubeconfig=/etc/rancher/k3s/k3s.yaml", "--namespace=gcfeed")
LOCK = Path("/run/lock/gcfeed-update.lock")
PENDING = Path("/var/lib/gcfeed-update/pending.json")
SHA = re.compile(r"[0-9a-f]{40}")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
ACCEPT = ", ".join((
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
    "application/vnd.docker.distribution.manifest.v2+json",
))


class UpdateError(Exception):
    pass


def basic_auth(username, token):
    return "Basic " + base64.b64encode(f"{username}:{token}".encode()).decode()


def registry_json(url, label, auth, digest=None, accept="application/json"):
    req = Request(url, headers={"Accept": accept, "User-Agent": "gcfeed-update/1"})
    # GHCR may redirect blobs to a signed CDN URL. Keep credentials on ghcr.io.
    req.add_unredirected_header("Authorization", auth)
    limit = 8 * 1024 * 1024
    try:
        with urlopen(req, timeout=25) as response:
            data = response.read(limit + 1)
    except HTTPError as exc:
        raise UpdateError(f"GHCR {label} 返回 HTTP {exc.code}") from None
    except (URLError, OSError, HTTPException) as exc:
        raise UpdateError(f"无法读取 GHCR {label}（{type(exc).__name__}）") from None
    if len(data) > limit:
        raise UpdateError(f"GHCR {label} 超出大小限制")
    if digest and "sha256:" + hashlib.sha256(data).hexdigest() != digest:
        raise UpdateError(f"GHCR {label} 内容摘要不匹配")
    obj = json.loads(data)
    if not isinstance(obj, dict):
        raise UpdateError(f"GHCR {label} JSON 格式错误")
    return obj


def secret_credentials(secret_obj):
    try:
        if secret_obj["type"] != "kubernetes.io/dockerconfigjson":
            raise ValueError
        config = json.loads(base64.b64decode(secret_obj["data"][".dockerconfigjson"], validate=True))
        encoded = config["auths"]["ghcr.io"]["auth"]
        username, token = base64.b64decode(encoded, validate=True).decode().split(":", 1)
        if not username or not token or not username.isprintable() or not token.isprintable():
            raise ValueError
        return username, token
    except (KeyError, TypeError, ValueError):
        raise UpdateError("gcfeed/ghcr-pull 缺少有效的 ghcr.io 登录凭据") from None


def registry_auth():
    try:
        secret = json.loads(kubectl("get", "secret", "ghcr-pull", "-o", "json", output=True, quiet_errors=True))
    except (OSError, ValueError, subprocess.SubprocessError):
        raise UpdateError("无法读取 gcfeed/ghcr-pull，请先配置镜像拉取凭据") from None
    return basic_auth(*secret_credentials(secret))


def descriptor_digest(descriptor):
    digest = descriptor.get("digest") if isinstance(descriptor, dict) else None
    if not isinstance(digest, str) or not DIGEST.fullmatch(digest):
        raise UpdateError("GHCR 描述符缺少有效 sha256 摘要")
    return digest


def image_revision(repo, reference, credentials):
    machine = platform.machine().lower()
    arch = {"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(machine)
    if arch is None:
        raise UpdateError(f"不支持主机架构 {machine}")
    query = urlencode({"service": "ghcr.io", "scope": f"repository:{repo}:pull"})
    response = registry_json("https://ghcr.io/token?" + query, "访问令牌", auth=credentials)
    token = response.get("token") or response.get("access_token")
    if not isinstance(token, str) or not token or not token.isascii() or not token.isprintable() or " " in token:
        raise UpdateError("GHCR 未返回访问令牌")
    auth = "Bearer " + token
    base = f"https://ghcr.io/v2/{repo}"
    manifest = registry_json(base + "/manifests/" + reference, f"{repo}:{reference} 清单", auth, accept=ACCEPT)
    if "manifests" in manifest:
        entries = manifest["manifests"]
        if not isinstance(entries, list):
            raise UpdateError("GHCR 平台索引格式错误")
        for item in entries:
            target = item.get("platform") if isinstance(item, dict) else None
            if isinstance(target, dict) and (target.get("os"), target.get("architecture")) == ("linux", arch):
                digest = descriptor_digest(item)
                manifest = registry_json(base + "/manifests/" + digest, "平台清单", auth, digest, ACCEPT)
                break
        else:
            raise UpdateError(f"{repo}:{reference} 缺少 linux/{arch} 镜像")
    digest = descriptor_digest(manifest.get("config"))
    config = registry_json(base + "/blobs/" + digest, "镜像配置", auth, digest, "*/*")
    if (config.get("os"), config.get("architecture")) != ("linux", arch):
        raise UpdateError(f"{repo}:{reference} 镜像配置与主机 linux/{arch} 不匹配")
    settings = config.get("config")
    labels = settings.get("Labels") if isinstance(settings, dict) else None
    revision = labels.get("org.opencontainers.image.revision") if isinstance(labels, dict) else None
    if not isinstance(revision, str) or not SHA.fullmatch(revision):
        raise UpdateError(f"{repo}:{reference} 缺少有效的 40 位提交号标签")
    return revision


def production_revision():
    return image_revision(WEB_REPO, "production", registry_auth())


def verify_release(username, token, revision=None):
    credentials = basic_auth(username, token)
    if revision is None:
        revision = image_revision(WEB_REPO, "production", credentials)
    if not isinstance(revision, str) or not SHA.fullmatch(revision):
        raise UpdateError("提交号必须是 40 位小写十六进制值")
    for repo in (IMAGE_PREFIX + "-api", WEB_REPO):
        if image_revision(repo, revision, credentials) != revision:
            raise UpdateError(f"{repo}:{revision} 的镜像提交号标签不匹配")
    return revision


def kubectl(*args, output=False, quiet_errors=False, timeout=40):
    result = subprocess.run([*KUBECTL, *args], check=True, timeout=timeout, text=True,
                            stderr=subprocess.DEVNULL if quiet_errors else None,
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


def restore():
    previous = json.loads(PENDING.read_text())
    validate_images(previous)
    current = current_images()
    failures = set()
    for name in reversed(WORKLOADS):
        if current[name] == previous[name]:
            continue
        try:
            kubectl("set", "image", "deployment/" + name, f"{name}={previous[name]}")
        except (subprocess.SubprocessError, OSError) as exc:
            failures.add(name)
            print(f"恢复 {name} 失败：{exc}", file=sys.stderr, flush=True)
    for name in WORKLOADS:
        try:
            wait_for_rollout(name)
        except (subprocess.SubprocessError, OSError) as exc:
            failures.add(name)
            print(f"等待 {name} 恢复失败：{exc}", file=sys.stderr, flush=True)
    if failures:
        raise UpdateError(f"恢复失败：{', '.join(sorted(failures))}。已保留 {PENDING} 供下次恢复")
    verify_feed()
    PENDING.unlink()
    print("已恢复变更前的三个镜像。", flush=True)


def update(revision):
    if PENDING.exists():
        print("检测到未完成的更新，先恢复原镜像。", flush=True)
        restore()
    revision = revision or production_revision()
    desired = {name: f"ghcr.io/{IMAGE_PREFIX}-{'web' if name == 'web' else 'api'}:{revision}"
               for name in WORKLOADS}
    current = current_images()
    if current == desired:
        print(f"三个服务已使用 {revision}。", flush=True)
        return
    PENDING.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    temp = PENDING.with_suffix(".tmp")
    with temp.open("w") as fp:
        json.dump(current, fp)
        fp.flush()
        os.fsync(fp.fileno())
    temp.replace(PENDING)
    try:
        for name in WORKLOADS:
            if current[name] != desired[name]:
                kubectl("set", "image", "deployment/" + name, f"{name}={desired[name]}")
            wait_for_rollout(name)
        verify_feed()
    except (subprocess.SubprocessError, OSError, UpdateError):
        print("更新失败，正在恢复变更前的镜像。", file=sys.stderr, flush=True)
        restore()
        raise
    PENDING.unlink()
    print(f"已上线 {revision}。", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("sha", nargs="?", help="完整的 40 位 Git SHA，默认从 web:production 读取")
    mode.add_argument("--print-sha", "--print-revision", action="store_true",
                      help="只输出 web:production 标记的提交号")
    args = parser.parse_args()
    if args.print_sha:
        print(production_revision())
        return
    if args.sha is not None and not SHA.fullmatch(args.sha):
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
