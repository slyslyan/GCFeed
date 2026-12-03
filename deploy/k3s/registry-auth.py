#!/usr/bin/env python3
"""Configure GCFeed's private GHCR pull secret on its K3s server."""

import argparse
import base64
import getpass
import json
import os
import re
import subprocess
import sys
import warnings

from update import KUBECTL, UpdateError, secret_credentials, verify_release


SECRET = "ghcr-pull"
MANAGER_LABEL = "app.kubernetes.io/managed-by"
MANAGER = "gcfeed-registry-auth"
SECRET_TYPE = "kubernetes.io/dockerconfigjson"


def prompt_credentials():
    username = input("GitHub 用户名：").strip()
    with warnings.catch_warnings():
        warnings.simplefilter("error", getpass.GetPassWarning)
        token = getpass.getpass("GitHub classic PAT（仅需 read:packages）：")
    if not re.fullmatch(r"[a-zA-Z0-9_-]+", username) or not re.fullmatch(r"[a-zA-Z0-9_]+", token):
        raise UpdateError("用户名或令牌格式错误")
    return username, token


def secret_command(*args, document=None):
    # kubectl errors may quote the submitted object. Keep its streams private.
    result = subprocess.run([*KUBECTL, "--request-timeout=30s", *args], text=True,
                            input=json.dumps(document) if document is not None else None,
                            capture_output=True, timeout=40)
    if result.returncode:
        raise UpdateError("无法访问或更新 gcfeed/ghcr-pull。请核对命名空间、权限和并发修改后重试")
    return result.stdout.strip()


def configure(revision, rotate):
    secret_command("get", "namespace", "gcfeed", "-o", "name")
    raw = secret_command("get", "secret", SECRET, "--ignore-not-found", "-o", "json")
    current = None
    if raw:
        obj = json.loads(raw)
        if obj.get("type") != SECRET_TYPE or obj["metadata"].get("labels", {}).get(MANAGER_LABEL) != MANAGER:
            raise UpdateError("gcfeed/ghcr-pull 已由其他方式创建，已保留原 Secret")
        if not rotate:
            current = secret_credentials(obj)
    else:
        obj = {"apiVersion": "v1", "kind": "Secret", "type": SECRET_TYPE,
               "metadata": {"name": SECRET, "namespace": "gcfeed", "labels": {MANAGER_LABEL: MANAGER}}}

    username, token = current or prompt_credentials()
    revision = verify_release(username, token, revision)
    if current is None:
        auth = base64.b64encode(f"{username}:{token}".encode()).decode()
        config = json.dumps({"auths": {"ghcr.io": {"auth": auth}}}).encode()
        encoded = base64.b64encode(config).decode()
        if obj.get("data", {}).get(".dockerconfigjson") != encoded:
            obj.setdefault("data", {})[".dockerconfigjson"] = encoded
            # The retrieved resourceVersion protects rotations against concurrent writes.
            secret_command("replace" if raw else "create", "-f", "-", "-o", "name", document=obj)
    print(f"已验证 API 与 Web 镜像版本 {revision}，gcfeed/ghcr-pull 的拉取凭据已就绪。")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--revision", help="校验指定的完整提交 SHA；默认解析 Web 的 production 标签")
    parser.add_argument("--rotate", action="store_true", help="交互输入新的 GHCR 凭据")
    args = parser.parse_args()
    if os.geteuid() != 0:
        sys.exit("请在 K3s 服务器上以 root 身份运行。")
    try:
        configure(args.revision, args.rotate)
    except UpdateError as exc:
        sys.exit(str(exc))
    except (KeyboardInterrupt, EOFError, getpass.GetPassWarning):
        sys.exit("输入已中止，请在交互式终端运行。")
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
        sys.exit(f"凭据配置未完成（{type(exc).__name__}）。请检查集群连接并重新运行。")


if __name__ == "__main__":
    main()
