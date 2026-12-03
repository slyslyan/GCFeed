#!/bin/sh
set +x
set -eu
exec python3 - "$(dirname -- "$0")/../../apps/api/configs/config.docker.yaml" <<'PY'
import json
import secrets
import subprocess
import sys
from pathlib import Path

try:
    import yaml
except ImportError:
    sys.exit("缺少 PyYAML。请先安装 python3-yaml。")

namespace = "gcfeed"
name = "gcfeed-secret"
managed_by = "gcfeed-init"
expected_keys = {"mysql-root-password", "mysql-password", "redis-password",
                 "rabbitmq-password", "api-config.yaml"}

k3s = "/usr/local/bin/k3s"
if not Path(k3s).is_file():
    sys.exit("未找到 k3s，请在目标 K3s 服务器上运行。")
cli = [k3s, "kubectl", "--kubeconfig", "/etc/rancher/k3s/k3s.yaml", "--request-timeout=30s"]


def run(*args, input_text=None, allow_failure=False, secret_output=False):
    result = subprocess.run(cli + list(args), input=input_text, text=True,
                            stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if result.returncode and not allow_failure:
        # 写入 Secret 的错误有可能包含输入，不向终端输出其响应。
        if secret_output or input_text is not None:
            sys.exit("无法访问 gcfeed-secret，请检查集群连接和 Secret 权限。")
        sys.exit(result.stderr.strip() or "kubectl 执行失败。")
    return result


def existing_secret():
    # 输出仅包含管理标记和键名。凭据值不会写入终端或磁盘。
    template = ('go-template={{.type}}{{"\\n"}}'
                '{{with .metadata.labels}}{{index . "app.kubernetes.io/managed-by"}}{{end}}{{"\\n"}}'
                '{{range $key, $value := .data}}{{$key}}{{"\\n"}}{{end}}')
    result = run("-n", namespace, "get", "secret", name, "--ignore-not-found", "-o", template, secret_output=True)
    fields = result.stdout.splitlines()
    if not fields:
        return False
    if len(fields) >= 2 and fields[:2] == ["Opaque", managed_by] and expected_keys <= set(fields[2:]):
        return True
    sys.exit("已存在其他来源或内容不完整的 gcfeed-secret。已保留现状，请核对原有部署和备份。")


def namespace_exists():
    return bool(run("get", "namespace", namespace, "--ignore-not-found", "-o", "name").stdout.strip())


# 先验证本地模板；客户端或输入异常时不创建集群资源。
try:
    config = yaml.safe_load(Path(sys.argv[1]).read_text(encoding="utf-8"))
    for key in ("jwt", "internal", "cookie", "database", "redis", "rabbitmq", "milvus"):
        if not isinstance(config[key], dict):
            raise TypeError(key)
except (OSError, KeyError, TypeError, AttributeError, yaml.YAMLError):
    sys.exit("无法读取仓库中的 apps/api/configs/config.docker.yaml，请从完整仓库运行。")

if not namespace_exists():
    result = run("create", "namespace", namespace, allow_failure=True)
    if result.returncode and not namespace_exists():
        sys.exit("无法创建 gcfeed 命名空间，请检查当前集群及创建权限。")

if existing_secret():
    print("现有 gcfeed/gcfeed-secret 已保留。")
    sys.exit(0)

resources = "deployment,statefulset,daemonset,replicaset,job,cronjob,pod,pvc,service,ingress"
occupied = run("-n", namespace, "get", resources, "-o", "name").stdout.strip()
if occupied:
    sys.exit("gcfeed 命名空间已有工作负载、服务、入口或存储。请恢复原有 Secret 并核对数据，已停止初始化。")

root_pw, mysql_pw, redis_pw, rabbit_pw, jwt_key, internal_token = [
    secrets.token_hex(32) for _ in range(6)
]
config["jwt"]["secret"] = jwt_key
config["internal"]["token"] = internal_token
config["cookie"]["secure"] = True
config["database"].update(host="mysql", port=3306, name="GCFeed", user="gcfeed", password=mysql_pw)
config["redis"].update(addr="redis:6379", db=0, password=redis_pw)
config["rabbitmq"]["url"] = f"amqp://gcfeed:{rabbit_pw}@rabbitmq:5672/"
config["milvus"]["address"] = ""

document = {
    "apiVersion": "v1",
    "kind": "Secret",
    "type": "Opaque",
    "metadata": {"name": name, "namespace": namespace,
                 "labels": {"app.kubernetes.io/managed-by": managed_by}},
    "stringData": {"mysql-root-password": root_pw, "mysql-password": mysql_pw,
                   "redis-password": redis_pw, "rabbitmq-password": rabbit_pw,
                   "api-config.yaml": yaml.safe_dump(config, sort_keys=False, allow_unicode=True)},
}
# 只允许创建；并行初始化时，API Server 将其中一次 create 判为 AlreadyExists。
result = run("-n", namespace, "create", "-f", "-", "-o", "name",
             input_text=json.dumps(document), allow_failure=True)
if result.returncode:
    if existing_secret():
        print("并行初始化已完成，现有 gcfeed/gcfeed-secret 已保留。")
        sys.exit(0)
    sys.exit("未能创建 gcfeed/gcfeed-secret。请检查集群权限及准入策略后重试。")

print("已创建 gcfeed/gcfeed-secret。请将该 Secret 纳入受保护的集群备份。")
PY
