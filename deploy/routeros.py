#!/usr/bin/env python3
"""Install an offline Xbox Download Proxy image on a prepared RouterOS v7 VETH over OpenSSH."""
import argparse
import hashlib
import ipaddress
import json
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.request

VERSION = "v0.2.0"
BASE = "https://github.com/qingforge/xbox-download-proxy/releases/download/" + VERSION + "/"
ARCH = {"x86_64": "amd64", "arm64": "arm64"}
PRIVATE = tuple(map(ipaddress.ip_network, ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))
OPTIONS = ["-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
           "-o", "ConnectTimeout=8", "-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no"]


def require(ok, message):
    if not ok:
        raise ValueError(message)


def validate(args):
    require(re.fullmatch(r"(?:[A-Za-z0-9_][A-Za-z0-9_.-]*@)?[A-Za-z0-9][A-Za-z0-9.-]*", args.router),
            "Use user@host or an OpenSSH alias")
    for value in (args.name, args.veth, args.disk):
        require(re.fullmatch(r"[A-Za-z][A-Za-z0-9_-]{0,30}", value), "Unsafe RouterOS name")
    require(1024 <= args.port <= 65535, "Invalid HTTP port")
    sources = [ip.strip() for ip in args.sources.split(",")] if args.sources else []
    ips = [args.listen, args.client] + sources
    require(len(sources) <= 8 and len(set(ips)) == len(ips), "Use distinct addresses with at most eight sources")
    for text in ips:
        ip = ipaddress.IPv4Address(text)
        require(any(ip in subnet for subnet in PRIVATE), "Use RFC 1918 addresses")
    return sources


def archive_info(folder, arch):
    name = f"xbox-download-proxy-{VERSION}-{arch}.tar"
    path = folder / name
    require(0 < path.stat().st_size < 32 << 20, "Invalid image size")
    expected = [line.split()[0] for line in (folder / "SHA256SUMS").read_text().splitlines()
                if len(line.split()) == 2 and line.split()[1] == name]
    require(expected == [hashlib.sha256(path.read_bytes()).hexdigest()], "Archive checksum mismatch")
    with tarfile.open(path, mode="r:") as tf:
        def read(key):
            item = tf.getmember(key)
            require(item.isfile() and item.size <= 1048576, "Invalid image metadata")
            return tf.extractfile(item).read()

        manifest, = json.loads(read("manifest.json"))
        raw = read(manifest["Config"])
        image = json.loads(raw)
        require(image["architecture"] == arch and image["os"] == "linux", "Wrong platform")
        require(image["config"]["User"] == "65534:65534" and image["config"]["Entrypoint"] == ["/xbox-download-proxy"],
                "Unexpected image user or entrypoint")
        require(image["config"]["Labels"]["org.opencontainers.image.version"] == VERSION, "Wrong image version")
    return path, hashlib.sha256(raw).hexdigest()


def fetch(folder, arch):
    for filename in ["SHA256SUMS", f"xbox-download-proxy-{VERSION}-{arch}.tar"]:
        with urllib.request.urlopen(BASE + filename, timeout=45) as response:
            require(response.geturl().startswith("https://"), "Insecure release URL")
            limit = 4096 if filename == "SHA256SUMS" else 32 << 20
            data = response.read(limit + 1)
            require(0 < len(data) <= limit, "Unexpected release size")
            (folder / filename).write_bytes(data)


class SSH:
    def __init__(self, host):
        self.host = host

    def run(self, command):
        result = subprocess.run(["ssh", *OPTIONS, self.host, command], text=True, timeout=30,
                                stdout=subprocess.PIPE, check=True)
        return result.stdout.strip()

    def upload(self, local, remote):
        subprocess.run(["scp", *OPTIONS, str(local.resolve()), self.host + ":" + remote],
                       check=True, timeout=120)


def install(args, connection, folder):
    sources = validate(args)
    run = connection.run
    name, veth = args.name, args.veth
    env = name + "-env"
    tar = args.disk + "/" + name + ".tar"
    root = args.disk + "/" + name + "-root"
    arch = ARCH.get(run(":put [/system resource get architecture-name]"))
    require(arch, "Requires x86_64 or arm64")
    require(run('/system package print count-only where name="container" and disabled=no') == "1",
            "Container package unavailable")
    require(run(':put [/system device-mode get container]') in ("true", "yes"),
            "Enable container support separately")
    require(run(f'/interface veth print count-only where name="{veth}" and disabled=no') == "1",
            "Dedicated enabled VETH required")
    addresses = run(f':put [/interface veth get [find where name="{veth}"] address]')
    local = {str(ipaddress.ip_interface(item.strip()).ip) for item in re.split("[,;]", addresses)}
    require(local == {args.listen, *sources}, "VETH IP set mismatch")
    require(run(f'/container print count-only where interface="{veth}"') == "0",
            "VETH belongs to another container")
    require(run(f'/container print count-only where name="{name}"') == "0", "Name already in use")
    require(run(f'/container envs print count-only where list="{env}"') == "0", "Environment already exists")
    require(run(f'/file print count-only where name="{tar}" or name="{root}"') == "0",
            "Archive or container directory already exists")
    require(run(f'/file print count-only where name="{args.disk}"') == "1", "Disk missing")
    if not args.dist:
        fetch(folder, arch)
    path, image_id = archive_info(folder, arch)
    values = {"XBOX_DOWNLOAD_PROXY_LISTEN": f"{args.listen}:{args.port}", "XBOX_DOWNLOAD_PROXY_CLIENT": args.client}
    if sources:
        values["XBOX_DOWNLOAD_PROXY_SOURCES"] = ",".join(sources)
    if args.dashboard:
        values["XBOX_DOWNLOAD_PROXY_DASHBOARD"] = "1"
    print("Verified", arch, image_id, "target", name, veth, "root", root)
    if not args.apply:
        print("Preflight only. Pass --apply to upload and start.")
        return
    connection.upload(path, tar)
    require(run(f':put [/file get [find where name="{tar}"] size]') == str(path.stat().st_size),
            "Upload size mismatch")
    for key, value in values.items():
        cmd = f'/container envs add list="{env}" key="{key}" value="{value}"'
        require(run(cmd + '; :put "OK"') == "OK", "Failed to add " + key)
    cmd = (f'/container add name="{name}" file="{tar}" interface="{veth}" root-dir="{root}" '
           f'envlists="{env}" logging=yes start-on-boot=no memory-high=134217728 memory-max=268435456')
    require(run(cmd + '; :put "OK"') == "OK", "Container import failed")
    selector = f'[find where name="{name}"]'
    for _ in range(60):
        time.sleep(2)
        if run(f'/container print count-only where name="{name}" and stopped=yes') == "1":
            break
    else:
        raise ValueError("Image extraction did not finish")
    require(run(f':put [/container get {selector} image-id]') == image_id, "Imported image mismatch")
    require(run(f':put [/container get {selector} privileged]') == "false", "Privileged mode refused")
    require(run(f'/container print count-only where interface="{veth}"') == "1", "VETH changed")
    require(run(f'/container start {selector}; :put "OK"') == "OK", "Start failed")
    time.sleep(5)
    require(run(f'/container print count-only where name="{name}" and running=yes') == "1",
            "Container did not stay running")
    print("Running. Test the explicit proxy at", values["XBOX_DOWNLOAD_PROXY_LISTEN"], "from your allowed client.")
    if args.dashboard:
        print("Dashboard: http://" + values["XBOX_DOWNLOAD_PROXY_LISTEN"] + "/dashboard/")


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--router", required=True, help="OpenSSH alias or user@host")
    p.add_argument("--disk", default="disk1")
    p.add_argument("--veth", default="veth-xbox-download-proxy")
    p.add_argument("--name", default="xbox-download-proxy")
    p.add_argument("--listen", required=True)
    p.add_argument("--client", required=True)
    p.add_argument("--port", default=18080, type=int)
    p.add_argument("--sources", default="", help="One to eight comma-separated local source addresses. Omit for default route.")
    p.add_argument("--dashboard", action="store_true", help="Enable the read-only dashboard for the allowed client")
    p.add_argument("--dist", type=Path, help="Use local archive and checksums")
    p.add_argument("--apply", action="store_true", help="Upload, import and start after checks")
    args = p.parse_args()
    with tempfile.TemporaryDirectory() as tmp:
        install(args, SSH(args.router), args.dist or Path(tmp))


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, subprocess.SubprocessError, KeyError, tarfile.TarError) as e:
        sys.exit(f"Stopped: {e}. Check the last completed step before retrying.")
