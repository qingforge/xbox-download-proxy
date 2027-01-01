#!/usr/bin/env python3
"""Generate an opt-in, disabled RouterOS DNS handoff and its rollback, offline.
No transport, RouterOS credentials or access to the running network.
"""
import argparse
import ipaddress
import re
from pathlib import Path

try:
    from .routeros import PRIVATE, require
except ImportError:
    from routeros import PRIVATE, require

DEFAULT = ["assets1.xboxlive.cn", "assets2.xboxlive.cn", "d1.xboxlive.cn", "d2.xboxlive.cn"]
HOSTS = set(DEFAULT + ["dlassets.xboxlive.cn", "dlassets2.xboxlive.cn",
                       "gst.prod.dl.playstation.net", "gs2.ww.prod.dl.playstation.net", "zeus.dl.playstation.net"])
HOSTS.update(p + ".xboxlive.com" for p in ("assets1", "assets2", "d1", "d2", "dlassets", "dlassets2", "xvcf1", "xvcf2"))


def private(raw):
    a = ipaddress.IPv4Address(raw)
    require(any(a in n for n in PRIVATE), "Expected a private IPv4 address")
    return str(a)


def render(mode, listen, port=1053, domains=None, gateway=None, network=None, interface=None):
    require(mode in ("conditional", "standalone"), "No handoff for benchmark mode")
    server = private(listen)
    require(isinstance(port, int) and 1024 <= port <= 65535, "Invalid service port")
    hosts = DEFAULT if domains is None else domains
    require(hosts and len(set(hosts)) == len(hosts) and set(hosts) <= HOSTS, "Select distinct supported hostnames")
    tag = "xbox-download-proxy-dns"
    nat, static, schedule = "/ip/firewall/nat", "/ip/dns/static", "/system/scheduler"
    table = static if mode == "conditional" else nat
    lines = ["{"]
    for directory in [nat, static, schedule]:
        lines.append(f':if ([:len [{directory}/find where comment="{tag}"]] > 0) do={{ :error "existing DNS handoff" }}')
    lines.append(f':if ([:len [{schedule}/find where name="{tag}"]] > 0) do={{ :error "existing schedule" }}')
    if mode == "conditional":
        for host in hosts:
            lines.append(f':if ([:len [{static}/find where name="{host}"]] > 0) do={{ :error "existing DNS record" }}')
        # Only router-originated packets for the dedicated server, never LAN DNS.
        for proto in ("udp", "tcp"):
            lines.append(f'{nat}/add chain=output protocol={proto} dst-address={server} dst-port=53 '
                         f'action=dst-nat to-addresses={server} to-ports={port} disabled=yes comment="{tag}"')
        for host in hosts:
            lines.append(f'{static}/add type=FWD name="{host}" match-subdomain=no forward-to={server} disabled=yes comment="{tag}"')
    else:
        lan = ipaddress.IPv4Network(network or "", strict=True)
        gateway = private(gateway)
        require(any(lan.subnet_of(n) for n in PRIVATE) and ipaddress.ip_address(gateway) in lan
                and ipaddress.ip_address(server) not in lan, "Use a routed container network separate from LAN")
        require(re.fullmatch(r"[A-Za-z][A-Za-z0-9_.-]{0,30}", interface or ""), "Invalid LAN interface")
        for proto in ("udp", "tcp"):
            lines.append(f'{nat}/add chain=dstnat in-interface="{interface}" src-address={lan} dst-address={gateway} '
                         f'protocol={proto} dst-port=53 action=dst-nat to-addresses={server} to-ports={port} disabled=yes comment="{tag}"')
    # Probe the actual service, independently of the rules controlled below.
    # A motionless router, broken scheduler or existing cached sessions are
    # outside the reach of this best-effort guard.
    lines += [
        f'{schedule}/add name="{tag}" comment="{tag}" disabled=yes start-time=startup interval=30s policy=read,write,test on-event={{',
        '  :local healthy false',
        '  :do {',
        f'    :local answer [:resolve domain-name="{hosts[0]}" server={server} server-port={port} type=ipv4]',
        '    :if ([:typeof $answer] = "ip") do={ :set healthy true }',
        '  } on-error={ :set healthy false }',
        f'  :foreach rule in=[{table}/find where comment="{tag}"] do={{',
        f'    :if ($healthy && [{table}/get $rule disabled]) do={{ {table}/enable $rule }}',
        f'    :if ((!$healthy) && ([{table}/get $rule disabled] = false)) do={{ {table}/disable $rule }}',
        '  }', '}', '}']
    rollback = [f'{directory}/remove [{directory}/find where comment="{tag}"]' for directory in (schedule, static, nat)]
    return "\n".join(lines)+"\n", "\n".join(rollback)+"\n"


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mode", required=True, choices=["standalone", "conditional"])
    parser.add_argument("--listen", required=True)
    parser.add_argument("--port", type=int, default=1053)
    parser.add_argument("--domains", help="Comma-separated exact domains, matching the saved DNS policy")
    for key in ("gateway", "network", "interface"):
        parser.add_argument("--"+key)
    parser.add_argument("--output", required=True, type=Path)
    args = vars(parser.parse_args())
    folder = args.pop("output")
    if args["domains"] is not None:
        args["domains"] = args["domains"].split(",")
    try:
        scripts = render(**args)
        folder.mkdir(mode=0o700)
        for name, script in zip(("disabled.rsc", "rollback.rsc"), scripts):
            (folder / name).write_text(script, encoding="utf-8")
        print("Generated disabled rules and rollback for review only. Nothing installed.")
    except (ValueError, OSError) as err:
        parser.error(str(err))
