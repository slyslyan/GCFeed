"""Verify GCFeed's two private TCR images and warm the single K3s node."""

import base64
import hashlib
import json
import re
import secrets
import subprocess
import time
from http.client import HTTPException
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode, urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener


REGISTRY = "ccr.ccs.tencentyun.com"
IMAGE_PREFIX = REGISTRY + "/slyslyan-gcfeed/gcfeed"
PULL_SECRET = "gcfeed-tcr-pull"
SHANGHAI_COS = "ccr-avatar-sh-1258344699.cos-internal.ap-shanghai.tencentcos.cn"
KUBECTL = ("/usr/local/bin/k3s", "kubectl", "--kubeconfig=/etc/rancher/k3s/k3s.yaml", "--namespace=gcfeed")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
BLOB_PATH = re.compile(r"/v2/slyslyan-gcfeed/gcfeed-(?:api|web)/blobs/sha256:[0-9a-f]{64}")
MANIFESTS = ("application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json")
CONFIGS = ("application/vnd.oci.image.config.v1+json", "application/vnd.docker.container.image.v1+json")
LAYERS = ("application/vnd.oci.image.layer.v1.tar", "application/vnd.oci.image.layer.v1.tar+gzip",
          "application/vnd.oci.image.layer.v1.tar+zstd", "application/vnd.docker.image.rootfs.diff.tar",
          "application/vnd.docker.image.rootfs.diff.tar.gzip")
MAX_JSON = 4 * 1024 * 1024
PULL_TIMEOUT = 360
OWNER = "gcfeed-preload-id"


class RegistryError(ValueError):
    pass


class SecureRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        target = urlsplit(newurl)
        if target.scheme != "https":
            source = urlsplit(req.full_url)
            if (not newurl.startswith("http://") or target.netloc != SHANGHAI_COS or target.fragment
                    or source.scheme != "https" or source.netloc != REGISTRY or not BLOB_PATH.fullmatch(source.path)):
                raise RegistryError("TCR 返回了不安全的重定向")
            # Shanghai TCR sometimes signs an HTTP COS URL. Keep the signature and request it over TLS.
            newurl = "https" + newurl[4:]
        return super().redirect_request(req, fp, code, msg, headers, newurl)


# Use the node's Tencent DNS, and never send pull credentials through ambient proxies.
OPENER = build_opener(ProxyHandler({}), SecureRedirect())


def kube(*args, document=None):
    try:
        result = subprocess.run([*KUBECTL, "--request-timeout=15s", *args], text=True,
                                input=json.dumps(document) if document is not None else None,
                                capture_output=True, timeout=20)
        if result.returncode:
            raise RegistryError(f"K3s {args[0]} 请求失败，请检查镜像拉取 Secret、Pod 权限和节点状态")
        return json.loads(result.stdout or "{}")
    except RegistryError:
        raise
    except (OSError, subprocess.SubprocessError, ValueError):
        raise RegistryError(f"K3s {args[0]} 请求未完成") from None


def pull_auth():
    secret = kube("get", "secret", PULL_SECRET, "-o", "json")
    try:
        if secret["type"] != "kubernetes.io/dockerconfigjson":
            raise ValueError()
        config = json.loads(base64.b64decode(secret["data"][".dockerconfigjson"], validate=True))
        raw = base64.b64decode(config["auths"][REGISTRY]["auth"], validate=True)
        user, separator, password = raw.partition(b":")
        if not (user and separator and password):
            raise ValueError()
        return "Basic " + base64.b64encode(raw).decode("ascii")
    except (KeyError, TypeError, ValueError):
        raise RegistryError(f"gcfeed/{PULL_SECRET} 缺少指定 TCR 主机的有效拉取凭据") from None


def read_json(url, authorization, accept, label, deadline, digest=None, size=None):
    request = Request(url, headers={"Accept": accept})
    # TCR can redirect blobs to COS. urllib copies regular headers on redirect.
    request.add_unredirected_header("Authorization", authorization)
    try:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise RegistryError(f"TCR {label} 超时")
        with OPENER.open(request, timeout=min(15, remaining)) as response:
            data = bytearray()
            while len(data) <= MAX_JSON and time.monotonic() < deadline:
                chunk = response.read1(65536)
                if not chunk:
                    break
                data.extend(chunk)
            else:
                raise RegistryError(f"TCR {label} 超时或响应过大")
        if digest and ("sha256:" + hashlib.sha256(data).hexdigest() != digest or
                       (size is not None and len(data) != size)):
            raise RegistryError(f"TCR {label} 的摘要或大小不匹配")
        obj = json.loads(data)
        if not isinstance(obj, dict):
            raise ValueError()
        return obj
    except HTTPError as exc:
        raise RegistryError(f"TCR {label} 返回 HTTP {exc.code}") from None
    except RegistryError:
        raise
    except (HTTPException, URLError, OSError, ValueError, RecursionError):
        raise RegistryError(f"TCR {label} 读取失败") from None


def descriptor(obj, types):
    return (isinstance(obj, dict) and obj.get("mediaType") in types and not obj.get("urls")
            and isinstance(obj.get("digest"), str) and DIGEST.fullmatch(obj["digest"])
            and type(obj.get("size")) is int and obj["size"] >= 0)


def verify_image(repo, revision, digest, basic, deadline):
    query = urlencode({"service": "token-service", "scope": f"repository:{repo}:pull"})
    auth = read_json(f"https://{REGISTRY}/service/token?{query}", basic, "application/json",
                     "拉取授权", deadline)
    token = auth.get("token") or auth.get("access_token")
    if not isinstance(token, str) or not token.isascii() or not re.fullmatch(r"[!-~]+", token):
        raise RegistryError("TCR 返回了无效的拉取授权")
    bearer = "Bearer " + token
    base = f"https://{REGISTRY}/v2/{repo}"
    # Hashing the tag response itself proves :revision resolves to the supplied digest.
    manifest = read_json(f"{base}/manifests/{revision}", bearer, ", ".join(MANIFESTS),
                         "镜像清单", deadline, digest)
    config, layers = manifest.get("config"), manifest.get("layers")
    if (manifest.get("schemaVersion") != 2 or manifest.get("mediaType") not in MANIFESTS
            or not descriptor(config, CONFIGS) or not 0 < config["size"] <= MAX_JSON
            or not isinstance(layers, list) or not 0 < len(layers) <= 128
            or not all(descriptor(layer, LAYERS) for layer in layers)):
        raise RegistryError("TCR 镜像必须包含单平台清单和仓库内的常规镜像层")
    image = read_json(f"{base}/blobs/{config['digest']}", bearer, "application/octet-stream",
                      "镜像配置", deadline, config["digest"], config["size"])
    image_config = image.get("config")
    labels = image_config.get("Labels") if isinstance(image_config, dict) else None
    if (image.get("os") != "linux" or image.get("architecture") != "amd64"
            or not isinstance(labels, dict) or labels.get("org.opencontainers.image.revision") != revision):
        raise RegistryError("TCR 镜像平台或提交标签与发布不匹配")


def preload(refs):
    token = secrets.token_hex(12)
    name = "gcfeed-preload-" + token
    security = {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True,
                "capabilities": {"drop": ["ALL"]}}
    containers = [{"name": app, "image": ref, "imagePullPolicy": "Always", "command": ["/bin/true"],
                   "securityContext": security,
                   "resources": {"requests": {"cpu": "5m", "memory": "4Mi"},
                                 "limits": {"cpu": "100m", "memory": "32Mi"}}} for app, ref in refs.items()]
    pod = {"apiVersion": "v1", "kind": "Pod",
           "metadata": {"namespace": "gcfeed", "name": name, "labels": {OWNER: token}},
           "spec": {"restartPolicy": "Never", "automountServiceAccountToken": False, "enableServiceLinks": False,
                    "imagePullSecrets": [{"name": PULL_SECRET}], "activeDeadlineSeconds": PULL_TIMEOUT,
                    "terminationGracePeriodSeconds": 0, "containers": containers,
                    "securityContext": {"runAsNonRoot": True, "runAsUser": 65534,
                                        "seccompProfile": {"type": "RuntimeDefault"}}}}
    uid = None
    try:
        created = kube("create", "-f", "-", "-o", "json", document=pod)
        uid = created["metadata"]["uid"]
        end = time.monotonic() + PULL_TIMEOUT
        while time.monotonic() < end:
            obj = kube("get", "pod", name, "-o", "json")
            if obj["metadata"]["uid"] != uid:
                raise RegistryError("预拉取 Pod 已被替换")
            phase = obj.get("status", {}).get("phase")
            if phase == "Succeeded":
                return
            if phase == "Failed":
                raise RegistryError("节点未能拉取或启动指定 TCR 镜像")
            time.sleep(3)
        raise RegistryError("等待节点预拉取 TCR 镜像超时")
    finally:
        # Even an unsuccessful create response may mean the server accepted it.
        # Bind discovery to our random owner label, deletion to the server UID.
        current = kube("get", "pod", name, "--ignore-not-found", "-o", "json")
        meta = current.get("metadata", {})
        if meta.get("labels", {}).get(OWNER) == token and meta.get("uid") and uid in (None, meta["uid"]):
            kube("delete", "--raw", "/api/v1/namespaces/gcfeed/pods/" + name, "-f", "-",
                 document={"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": {"uid": meta["uid"]}})


def verify_and_preload(revision, api_digest, web_digest):
    if (not isinstance(revision, str) or not re.fullmatch(r"[0-9a-f]{40}", revision)
            or not all(isinstance(d, str) and DIGEST.fullmatch(d) for d in (api_digest, web_digest))):
        raise RegistryError("提交号或 TCR 镜像摘要格式错误")
    basic = pull_auth()
    deadline = time.monotonic() + 120
    refs = {}
    for app, digest in (("api", api_digest), ("web", web_digest)):
        image = f"{IMAGE_PREFIX}-{app}"
        verify_image(image.split("/", 1)[1], revision, digest, basic, deadline)
        refs[app] = f"{image}@{digest}"
    preload(refs)
