#!/usr/bin/python3 -I
"""OpenSSH forced command for GCFeed's two-image Docker save stream."""

import fcntl
import gzip
import hashlib
import io
import json
import os
import re
import select
import shutil
import signal
import subprocess
import sys
import tarfile
import tempfile
import zlib
from pathlib import Path


MIB = 1024 ** 2
MAX_COMPRESSED = 512 * MIB
MAX_EXPANDED = 1536 * MIB
MAX_JSON = MIB
INPUT_IDLE_TIMEOUT = 3 * 60
UPLOAD_TIMEOUT = 3 * 60 * 60
IMPORT_TIMEOUT = 15 * 60
BLOB = r"blobs/sha256/[0-9a-f]{64}"
CONFIG = re.compile(rf"{BLOB}|[0-9a-f]{{64}}\.json")
LAYER = re.compile(rf"{BLOB}|[0-9a-f]{{64}}/layer\.tar")
LOCK = "/run/lock/gcfeed-update.lock"
CTR = ["/usr/local/bin/k3s", "ctr", "--namespace", "k8s.io", "images", "import", "-"]
APPLY = "/opt/gcfeed-deploy/apply.sh"
ENV = {"PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME": "/root", "LANG": "C"}


class InvalidRelease(ValueError):
    pass


class UploadInput(io.RawIOBase):
    def __init__(self, raw):
        self.raw = raw

    def readable(self):
        return True

    def readinto(self, buffer):
        # A buffered read may wait for many packets. Time each raw SSH read
        # separately so even a short packet counts as forward progress.
        if not select.select([self.raw], [], [], INPUT_IDLE_TIMEOUT)[0]:
            raise InvalidRelease("镜像传输连续三分钟未收到数据")
        return self.raw.readinto(buffer)


class LimitedReader:
    def __init__(self, stream, limit):
        self.stream = stream
        self.remaining = limit

    def read(self, size):
        data = self.stream.read(min(size, self.remaining + 1))
        self.remaining -= len(data)
        if self.remaining < 0:
            raise InvalidRelease("镜像输入超过大小限制")
        return data


def receive_files(stream, directory):
    files = {}
    # Only the fixed ASCII paths used by Docker save matter. Parse ordinary tar
    # headers directly so PAX overrides, links and sparse files cannot control
    # host paths or allocation sizes. Never extract an input member by name.
    for index in range(4096):
        header = stream.read(tarfile.BLOCKSIZE)
        if header == bytes(tarfile.BLOCKSIZE):
            # Verify the gzip trailer and account for any remaining tar padding.
            while True:
                padding = stream.read(MIB)
                if not padding:
                    return files
                if padding.strip(b"\0"):
                    raise InvalidRelease("tar 结束标记后有额外内容")
        info = tarfile.TarInfo.frombuf(header, "utf-8", "strict")
        name = info.name.removeprefix("./")
        if info.size < 0 or info.size > stream.remaining:
            raise InvalidRelease("归档成员大小错误或超限")
        if info.type not in (tarfile.REGTYPE, tarfile.AREGTYPE, tarfile.DIRTYPE,
                             tarfile.XHDTYPE, tarfile.XGLTYPE):
            raise InvalidRelease("外层归档包含不支持的成员类型")
        selected = (info.type in (tarfile.REGTYPE, tarfile.AREGTYPE) and
                    (name == "manifest.json" or CONFIG.fullmatch(name) or LAYER.fullmatch(name)))
        if selected:
            if name in files:
                raise InvalidRelease("归档包含重复成员")
            if shutil.disk_usage(directory).free < info.size + 256 * MIB:
                raise InvalidRelease("接收镜像的临时磁盘空间不足")
            local = directory / str(index)
            files[name] = local
        handle = local.open("xb") if selected else None
        try:
            remaining = info.size
            while remaining:
                chunk = stream.read(min(MIB, remaining))
                if not chunk:
                    raise InvalidRelease("归档成员不完整")
                if handle is not None:
                    handle.write(chunk)
                remaining -= len(chunk)
        finally:
            if handle is not None:
                handle.close()
        pad = -info.size % tarfile.BLOCKSIZE
        if len(stream.read(pad)) != pad:
            raise InvalidRelease("归档已截断")
    raise InvalidRelease("归档成员数量超限")


def json_bytes(path):
    if path.stat().st_size > MAX_JSON:
        raise InvalidRelease("镜像 JSON 文件过大")
    return path.read_bytes()


def verified_manifest(files, revision):
    expected = {f"gcfeed.local/gcfeed-{app}:{revision}" for app in ("api", "web")}
    entries = json.loads(json_bytes(files["manifest.json"]))
    if not isinstance(entries, list) or len(entries) != len(expected):
        raise InvalidRelease("manifest.json 需要包含 API 和 Web 两个镜像")
    manifest = []
    checked_layers = {}
    budget = MAX_EXPANDED
    for entry in entries:
        tags, config_name, layers = entry["RepoTags"], entry["Config"], entry["Layers"]
        if not isinstance(tags, list) or len(tags) != 1 or tags[0] not in expected:
            raise InvalidRelease("镜像标签与本次发布不符")
        expected.remove(tags[0])
        if not CONFIG.fullmatch(config_name):
            raise InvalidRelease("镜像配置路径无效")
        config_data = json_bytes(files[config_name])
        if hashlib.sha256(config_data).hexdigest() != Path(config_name).stem:
            raise InvalidRelease("镜像配置摘要不匹配")
        config = json.loads(config_data)
        if (config["os"] != "linux" or config["architecture"] != "amd64" or
                config["config"]["Labels"]["org.opencontainers.image.revision"] != revision):
            raise InvalidRelease("镜像平台或提交标签不匹配")
        rootfs = config["rootfs"]
        diffs = rootfs["diff_ids"]
        if (rootfs["type"] != "layers" or not isinstance(layers, list) or not isinstance(diffs, list)
                or not 0 < len(layers) <= 128 or len(layers) != len(diffs)):
            raise InvalidRelease("镜像层清单不匹配")
        for name, diff in zip(layers, diffs):
            if not LAYER.fullmatch(name):
                raise InvalidRelease("镜像层路径无效")
            if name not in checked_layers:
                digest = hashlib.sha256()
                with files[name].open("rb") as blob:
                    compressed = blob.peek(2)[:2] == b"\x1f\x8b"
                    source = gzip.GzipFile(fileobj=blob) if compressed else blob
                    with source:
                        reader = LimitedReader(source, budget)
                        for chunk in iter(lambda: reader.read(MIB), b""):
                            digest.update(chunk)
                        budget = reader.remaining
                checked_layers[name] = "sha256:" + digest.hexdigest()
            if checked_layers[name] != diff:
                raise InvalidRelease("镜像层内容与配置中的 DiffID 不匹配")
        manifest.append({"Config": config_name, "RepoTags": tags, "Layers": layers})
    return manifest


def write_archive(stream, files, manifest):
    # containerd prefers an OCI index over manifest.json when both exist.
    # Rebuild a Docker archive containing only the verified objects and names.
    with tarfile.open(fileobj=stream, mode="w|", format=tarfile.USTAR_FORMAT) as out:
        data = json.dumps(manifest).encode()
        info = tarfile.TarInfo("manifest.json")
        info.size = len(data)
        out.addfile(info, io.BytesIO(data))
        names = {name for entry in manifest for name in [entry["Config"], *entry["Layers"]]}
        for name in sorted(names):
            info = tarfile.TarInfo(name)
            info.size = files[name].stat().st_size
            with files[name].open("rb") as handle:
                out.addfile(info, handle)


def deploy(stream, revision):
    with tempfile.TemporaryDirectory(dir="/var/tmp", prefix="gcfeed-receive-") as directory:
        with gzip.GzipFile(fileobj=LimitedReader(stream, MAX_COMPRESSED)) as raw:
            files = receive_files(LimitedReader(raw, MAX_EXPANDED), Path(directory))
        signal.alarm(IMPORT_TIMEOUT)
        print("镜像已接收，正在校验。", flush=True)
        manifest = verified_manifest(files, revision)
        print("镜像校验通过，正在导入 K3s。", flush=True)
        with subprocess.Popen(CTR, stdin=subprocess.PIPE, env=ENV) as proc:
            try:
                with proc.stdin:
                    write_archive(proc.stdin, files, manifest)
                if proc.wait(timeout=300):
                    raise InvalidRelease("containerd 镜像导入失败")
            except BaseException:
                proc.kill()
                raise
    signal.alarm(0)
    print("镜像已导入，正在检查 GCFeed 部署。", flush=True)
    subprocess.run([APPLY, revision], stdin=subprocess.DEVNULL, env=ENV, check=True)


def deadline(signum, frame):
    raise InvalidRelease("镜像接收被中断或超时")


def main():
    command = os.environ.get("SSH_ORIGINAL_COMMAND", "")
    archive = re.fullmatch(r"deploy ([0-9a-f]{40})", command)
    registry = re.fullmatch(r"deploy-tcr ([0-9a-f]{40}) (sha256:[0-9a-f]{64}) (sha256:[0-9a-f]{64})", command)
    if not (archive or registry) or len(sys.argv) != 1:
        sys.exit("仅接受 deploy <40 位小写提交 SHA> 或 deploy-tcr <提交 SHA> <API 摘要> <Web 摘要>")
    if os.geteuid() != 0:
        sys.exit("接收器需由专用的 root SSH forced command 启动")
    os.umask(0o077)
    try:
        with open(LOCK, "a") as lock:
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                sys.exit("已有发布正在进行，请稍后重试")
            if registry:
                subprocess.run([APPLY, *registry.groups()], stdin=subprocess.DEVNULL, env=ENV, check=True)
                return
            for sig in (signal.SIGALRM, signal.SIGHUP, signal.SIGTERM):
                signal.signal(sig, deadline)
            signal.alarm(UPLOAD_TIMEOUT)
            with io.BufferedReader(UploadInput(sys.stdin.buffer.raw)) as stream:
                deploy(stream, archive.group(1))
    except InvalidRelease as exc:
        sys.exit(str(exc))
    except (OSError, EOFError, ValueError, TypeError, KeyError, RecursionError, zlib.error,
            tarfile.TarError, subprocess.SubprocessError) as exc:
        sys.exit(f"镜像未成功发布（{type(exc).__name__}）")


if __name__ == "__main__":
    main()
