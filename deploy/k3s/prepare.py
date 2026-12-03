#!/usr/bin/env python3
"""Render the GCFeed repository's apps/deploy.yaml for one K3s node."""

import argparse
import re
import sys
from pathlib import Path

import yaml


RESOURCES = {
    "Namespace": ("gcfeed",),
    "PersistentVolumeClaim": ("mysql-data", "redis-data", "rabbitmq-data", "api-uploads"),
    "Service": ("mysql", "redis", "rabbitmq", "api", "web"),
    "Deployment": ("mysql", "redis", "rabbitmq", "api", "worker", "web"),
}

# Steady-state memory requests total 632 MiB and limits total 1488 MiB.
# The waiting shells run before their corresponding application containers.
BUDGET = {
    # CPU request, CPU limit, memory request (MiB), memory limit (MiB)
    "mysql":  ("200m", "1",    256, 512),
    "redis":  ("25m",  "250m",  40, 112),
    "rabbitmq": ("150m", "750m", 160, 320),
    "api":    ("150m", "1500m", 112, 384),
    "worker": ("75m",  "500m",  48, 112),
    "web":    ("25m",  "250m",  16,  48),
}


def budget(cpu_request, cpu_limit, memory_request, memory_limit):
    return {"requests": {"cpu": cpu_request, "memory": f"{memory_request}Mi"},
            "limits": {"cpu": cpu_limit, "memory": f"{memory_limit}Mi"}}


def secret_env(variable, key):
    return {
        "name": variable,
        "valueFrom": {"secretKeyRef": {"name": "gcfeed-secret", "key": key}},
    }


def read_source(stream):
    resources = {}
    for doc in yaml.safe_load_all(stream):
        if doc is None:
            continue
        kind, meta = doc["kind"], doc["metadata"]
        name = meta["name"]
        if kind == "Secret" and name == "gcfeed-secret" and meta.get("namespace") == "gcfeed":
            continue
        if name not in RESOURCES.get(kind, ()) or (kind, name) in resources:
            raise ValueError(f"Unexpected or duplicate resource: {kind}/{name}")
        if doc["apiVersion"] != ("apps/v1" if kind == "Deployment" else "v1"):
            raise ValueError(f"Unexpected API version for {kind}/{name}")
        if kind != "Namespace" and meta.get("namespace") != "gcfeed":
            raise ValueError(f"Unexpected namespace for {kind}/{name}")
        resources[kind, name] = doc

    for kind, names in RESOURCES.items():
        for name in sorted(names):
            if (kind, name) not in resources:
                raise ValueError(f"Missing resource: {kind}/{name}")
    return resources


def probe(handler, period, failures):
    return {**handler, "periodSeconds": period, "failureThreshold": failures, "timeoutSeconds": 3}


def wait_for_services(mysql_image, endpoints):
    # The repository's MySQL image already includes Bash. ClusterIP services
    # accept these connections only after a Pod passes its readiness probe.
    script = (
        'for endpoint in "$@"; do\n'
        '  echo "Waiting for $endpoint"\n'
        '  until ( : <>"/dev/tcp/$endpoint" ) 2>/dev/null; do sleep 3; done\n'
        'done'
    )
    return [{
        "name": "wait-for-services",
        "image": mysql_image,
        "imagePullPolicy": "IfNotPresent",
        "resources": budget("5m", "100m", 8, 24),
        "command": ["bash", "-c", script, "--", *endpoints],
    }]


def configure(resources, sha, prefix, pull_secret):
    for name in RESOURCES["PersistentVolumeClaim"]:
        resources["PersistentVolumeClaim", name]["spec"]["storageClassName"] = "local-path"

    for name in RESOURCES["Service"]:
        service = resources["Service", name]["spec"]
        service["type"] = "ClusterIP"
        for port in service["ports"]:
            port.pop("nodePort", None)
        if name == "rabbitmq":
            service["ports"] = [p for p in service["ports"] if p["name"] == "amqp"]

    mysql_image = resources["Deployment", "mysql"]["spec"]["template"]["spec"]["containers"][0]["image"]
    for name in RESOURCES["Deployment"]:
        spec = resources["Deployment", name]["spec"]
        spec["strategy"] = {"type": "Recreate"}
        spec["replicas"] = 1
        pod = spec["template"]["spec"]
        pod["automountServiceAccountToken"] = False
        container, = pod["containers"]
        if container["name"] != name:
            raise ValueError(f"Unexpected container in Deployment/{name}")
        container["resources"] = budget(*BUDGET[name])
        if name in {"api", "worker", "web"}:
            component = "web" if name == "web" else "api"
            container["image"] = f"{prefix}-{component}:{sha}"
            if pull_secret:
                pod["imagePullSecrets"] = [{"name": pull_secret}]
        if name == "mysql":
            # The API and worker each have an upper bound of 50 database connections.
            container["args"] = [
                "--innodb-buffer-pool-size=96M", "--performance-schema=OFF",
                "--table-open-cache=256", "--temptable-max-ram=32M", "--max-connections=110",
            ]
            container["env"] = [
                {"name": "MYSQL_DATABASE", "value": "GCFeed"},
                {"name": "MYSQL_ROOT_HOST", "value": "localhost"},
                {"name": "MYSQL_USER", "value": "gcfeed"},
                secret_env("MYSQL_ROOT_PASSWORD", "mysql-root-password"),
                secret_env("MYSQL_PASSWORD", "mysql-password"),
            ]
            check = ('MYSQL_PWD="$MYSQL_PASSWORD" mysql --protocol=TCP -h 127.0.0.1 '
                     '-u gcfeed -D GCFeed --connect-timeout=2 -Nse "SELECT 1" >/dev/null')
            ready = {"exec": {"command": ["sh", "-c", check]}}
            container["startupProbe"] = probe({"tcpSocket": {"port": 3306}}, 5, 120)
            container["readinessProbe"] = probe(ready, 10, 3)
            # Let MySQL manage crash recovery. A slow query should not trigger a restart.
            container.pop("livenessProbe", None)
        elif name == "redis":
            container["env"] = [secret_env("REDISCLI_AUTH", "redis-password")]
            # Preserve the repository's RDB persistence and noeviction policy.
            # Leave room for the copy-on-write snapshot and allocator overhead.
            container["args"] = ["redis-server", "--maxmemory", "40mb", "--requirepass", "$(REDISCLI_AUTH)"]
            ready = {"exec": {"command": ["sh", "-c", 'test "$(redis-cli --raw ping)" = PONG']}}
            container["readinessProbe"] = probe(ready, 10, 3)
            container.pop("livenessProbe", None)
        elif name == "rabbitmq":
            # RabbitMQ's node name also identifies its persisted data directory.
            pod["hostname"] = "rabbitmq"
            container["env"] = [
                {"name": "RABBITMQ_DEFAULT_USER", "value": "gcfeed"},
                secret_env("RABBITMQ_DEFAULT_PASS", "rabbitmq-password"),
            ]
            pod["volumes"].append({"name": "rabbitmq-settings", "configMap": {"name": "rabbitmq-settings"}})
            container["volumeMounts"].append({
                "name": "rabbitmq-settings", "mountPath": "/etc/rabbitmq/conf.d/90-gcfeed.conf",
                "subPath": "90-gcfeed.conf", "readOnly": True,
            })
            container["readinessProbe"] = probe({"tcpSocket": {"port": 5672}}, 10, 3)
            container.pop("livenessProbe", None)
        else:
            if name == "api":
                # Allow room for ffmpeg and request buffers outside the Go heap.
                container["env"] = [{"name": "GOMEMLIMIT", "value": "160MiB"}]
                pod["initContainers"] = wait_for_services(mysql_image, ["mysql/3306", "redis/6379", "rabbitmq/5672"])
                ready = {"httpGet": {"path": "/health", "port": 8080}}
            elif name == "worker":
                # Both processes run AutoMigrate. On an empty database the
                # worker must wait until the API has completed its migrations.
                pod["initContainers"] = wait_for_services(mysql_image, ["api/8080"])
                container["env"] = [{"name": "GOMEMLIMIT", "value": "64MiB"}]
                ready = {"tcpSocket": {"port": 9091}}
            else:
                ready = {"httpGet": {"path": "/", "port": 80}}
            container["startupProbe"] = probe(ready, 5, 60)
            container["readinessProbe"] = probe(ready, 10, 3)
            if name != "worker":
                container["livenessProbe"] = probe(ready, 30, 5)
    rabbit_settings = {
        "apiVersion": "v1", "kind": "ConfigMap",
        "metadata": {"name": "rabbitmq-settings", "namespace": "gcfeed"},
        "data": {"90-gcfeed.conf": "vm_memory_high_watermark.absolute = 180MiB\n"},
    }
    # Put the Namespace first, and Services before workloads, for first install.
    ordered = [resources[kind, name] for kind, names in RESOURCES.items() for name in names]
    ordered.insert(1, rabbit_settings)
    return ordered


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("manifest", nargs="?", type=Path,
                        default=Path(__file__).resolve().parents[2] / "apps/deploy.yaml",
                        help="source manifest (default: repository apps/deploy.yaml)")
    parser.add_argument("--sha", required=True, help="40-character lowercase Git commit SHA")
    parser.add_argument("--image-prefix", default="ghcr.io/slyslyan/gcfeed-k3s")
    parser.add_argument("--pull-secret", help="existing imagePullSecret in namespace gcfeed")
    args = parser.parse_args()
    if not re.fullmatch("[0-9a-f]{40}", args.sha):
        parser.error("--sha must be a full lowercase Git commit SHA")
    if not re.fullmatch(r"ghcr\.io/[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)+", args.image_prefix):
        parser.error("--image-prefix must be a lowercase GHCR repository path, e.g. ghcr.io/slyslyan/gcfeed-k3s")
    if args.pull_secret and (len(args.pull_secret) > 253 or not all(
        re.fullmatch(r"[a-z0-9](?:[-a-z0-9]*[a-z0-9])?", label) for label in args.pull_secret.split(".")
    )):
        parser.error("--pull-secret must be a valid Kubernetes Secret name")
    try:
        with args.manifest.open(encoding="utf-8") as stream:
            resources = read_source(stream)
        rendered = configure(resources, args.sha, args.image_prefix, args.pull_secret)
    except (OSError, ValueError, KeyError, TypeError, yaml.YAMLError) as exc:
        parser.exit(2, f"Cannot render GCFeed manifest: {exc}\n")
    yaml.safe_dump_all(rendered, sys.stdout, sort_keys=False, explicit_start=True)


if __name__ == "__main__":
    main()
