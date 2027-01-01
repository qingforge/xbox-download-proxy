#!/usr/bin/env python3
"""Install an offline Xbox Download Proxy image on a prepared RouterOS v7 VETH over OpenSSH."""
import argparse
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.request


def _load_default_version() -> str:
    env_ver = os.environ.get("VERSION", "").strip()
    if env_ver:
        return env_ver
    ver_file = Path(__file__).resolve().parents[1] / "VERSION"
    if ver_file.is_file():
        txt = ver_file.read_text(encoding="utf-8").strip()
        if txt:
            return txt
    return "v0.2.0"


VERSION = _load_default_version()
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


def dns_env(args):
    mode = getattr(args, "dns_mode", "")
    raw = getattr(args, "dns_networks", "")
    upstream = getattr(args, "dns_upstream", "")
    if not mode:
        require(not raw and not upstream, "Select a DNS mode first")
        return {}
    require(mode in ("standalone", "conditional", "benchmark"), "Invalid DNS mode")
    require(getattr(args, "state_mount", "").strip(), "DNS mode requires a writable /state mount list")
    values = {"XBOX_DOWNLOAD_PROXY_DNS_MODE": mode,
              "XBOX_DOWNLOAD_PROXY_STATE": "/state/settings.json"}
    port = getattr(args, "dns_port", 1053)
    require(1024 <= port <= 65535 and port not in (args.port, getattr(args, "management_port", 18443)),
            "DNS requires a separate unprivileged port")
    if raw:
        nets = [ipaddress.IPv4Network(x.strip(), strict=True) for x in raw.split(",")]
        require(len(nets) <= 32 and len(set(nets)) == len(nets) and
                all(any(n.subnet_of(r) for r in PRIVATE) for n in nets), "Use distinct private DNS subnets")
        values["XBOX_DOWNLOAD_PROXY_DNS_NETWORKS"] = ",".join(map(str, nets))
        values["XBOX_DOWNLOAD_PROXY_DNS_LISTEN"] = f"{args.listen}:{port}"
    else:
        require(mode == "benchmark", "Specify --dns-networks for the LAN or forwarder")
    if upstream:
        servers = [ipaddress.IPv4Address(x.strip()) for x in upstream.split(",")]
        require(len(servers) <= 2 and len(set(servers)) == len(servers) and
                all(str(a) not in [args.listen, *args.sources.split(",")] and
                    ((a.is_global and not a.is_multicast) or any(a in r for r in PRIVATE)) for a in servers),
                "Expected one or two independent upstream resolvers")
        values["XBOX_DOWNLOAD_PROXY_DNS_UPSTREAM"] = ",".join(map(str, servers))
    return values


def archive_info(folder, arch, version=None):
    ver = version or VERSION
    name = f"xbox-download-proxy-{ver}-{arch}.tar"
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
        require(image["config"]["Labels"]["org.opencontainers.image.version"] == ver, "Wrong image version")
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
    dns = dns_env(args)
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
    values.update(dns)
    if sources:
        values["XBOX_DOWNLOAD_PROXY_SOURCES"] = ",".join(sources)
    if getattr(args, "control", False):
        admin_token = getattr(args, "admin_token", "") or os.environ.get("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN", "")
        require(re.fullmatch(r"[a-zA-Z0-9_.~+=/-]{16,256}", admin_token), "Control mode requires >= 16-char XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN")
        require(getattr(args, "state_mount", "").strip(), "Control mode requires a persistent /state mount")
        management = getattr(args, "management_port", 18443)
        require(1024 <= management <= 65535 and management != args.port, "Invalid HTTPS management port")
        values["XBOX_DOWNLOAD_PROXY_MGMT_TLS_LISTEN"] = f"{args.listen}:{management}"
        values["XBOX_DOWNLOAD_PROXY_MGMT_ONLY_TLS"] = "1"
        values["XBOX_DOWNLOAD_PROXY_DASHBOARD"] = "control"
        values["XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN"] = admin_token
        values["XBOX_DOWNLOAD_PROXY_PERSIST"] = "1"
        values["XBOX_DOWNLOAD_PROXY_STATE"] = "/state/settings.json"
    elif args.dashboard:
        values["XBOX_DOWNLOAD_PROXY_DASHBOARD"] = "1"
    state_mount = getattr(args, "state_mount", "").strip()
    if state_mount:
        require(re.fullmatch(r"[A-Za-z][A-Za-z0-9_-]{0,30}", state_mount), "Unsafe RouterOS mount name")
        require(run(f'/container mounts print count-only where list="{state_mount}" and dst="/state"') == "1"
                and run(f'/container mounts print count-only where list="{state_mount}"') == "1",
                "Expected a dedicated mount list mapped only to /state")
    print("Verified", arch, image_id, "target", name, veth, "root", root)
    if dns:
        print("DNS initial mode", args.dns_mode, "endpoint", dns.get("XBOX_DOWNLOAD_PROXY_DNS_LISTEN", "loopback"),
              "scope", dns.get("XBOX_DOWNLOAD_PROXY_DNS_NETWORKS", "loopback"))
        print("Existing saved policy takes precedence. No DNS redirection, DHCP or firewall changes.")
    if not args.apply:
        print("Preflight only. Pass --apply to upload and start.")
        return
    connection.upload(path, tar)
    require(run(f':put [/file get [find where name="{tar}"] size]') == str(path.stat().st_size),
            "Upload size mismatch")
    for key, value in values.items():
        cmd = f'/container envs add list="{env}" key="{key}" value="{value}"'
        try:
            require(run(cmd + '; :put "OK"') == "OK", "Failed to add " + key)
        except subprocess.SubprocessError:
            raise ValueError("SSH environment write failed: " + key) from None
    mount_opt = f' mountlists="{state_mount}"' if state_mount else ""
    cmd = (f'/container add name="{name}" file="{tar}" interface="{veth}" root-dir="{root}" '
           f'envlists="{env}"{mount_opt} logging=yes start-on-boot=no memory-high=134217728 memory-max=268435456')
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
    print("Container running. Verify the effective mode and listeners before any client changes.")
    if getattr(args, "control", False):
        print("Verify the certificate fingerprint before login. Dashboard: https://" +
              values["XBOX_DOWNLOAD_PROXY_MGMT_TLS_LISTEN"] + "/dashboard/")
    elif args.dashboard:
        print("Dashboard: http://" + values["XBOX_DOWNLOAD_PROXY_LISTEN"] + "/dashboard/")


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--router", required=True, help="OpenSSH alias or user@host")
    p.add_argument("--disk", default="disk1")
    p.add_argument("--veth", default="veth-xbox-download-proxy")
    p.add_argument("--name", default="xbox-download-proxy")
    p.add_argument("--listen", required=True)
    p.add_argument("--client", required=True)
    p.add_argument("--management-port", default=18443, type=int, help="Dedicated HTTPS management port for --control")
    p.add_argument("--port", default=18080, type=int)
    p.add_argument("--sources", default="", help="One to eight comma-separated local source addresses. Omit for default route.")
    p.add_argument("--dns-mode", choices=("standalone", "conditional", "benchmark"), default="")
    p.add_argument("--dns-networks", default="", help="Trusted private IPv4 prefixes, or the forwarding server /32")
    p.add_argument("--dns-upstream", default="", help="One or two independent IPv4 resolvers, comma-separated")
    p.add_argument("--dns-port", default=1053, type=int)
    p.add_argument("--dashboard", action="store_true", help="Enable the read-only dashboard for the allowed client")
    p.add_argument("--control", action="store_true", help="Enable authenticated management control mode (requires XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN)")
    p.add_argument("--state-mount", default="", help="Optional pre-created RouterOS mount name mapped to /state")
    p.add_argument("--ext-url", default="", help="Optional deployment-approved Extension Service URL")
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
