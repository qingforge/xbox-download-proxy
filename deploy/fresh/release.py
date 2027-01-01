"""Produce the public RouterOS assets from both verified native archives."""
import hashlib
import json
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
ORIGIN = "https://api.github.com/repos/qingforge/xbox-download-proxy/releases"


def chain(data):
    acc = ""
    for pos in range(0, len(data), 32768):
        acc = hashlib.sha512(acc.encode("ascii") + data[pos:pos+32768]).hexdigest()
    return acc


def command(version, name, script):
    digest = hashlib.sha512(script).hexdigest()
    file = f"xbox-{name}.rsc"
    return (
        '{ :if ([:len [/file/find where name="'+file+'"]]>0) do={:error "inspect existing script"}; '
        f':local root "{ORIGIN}"; '
        f':local listing [/tool/fetch url=($root . "/tags/{version}") http-header-field="User-Agent: RouterOS" check-certificate=yes http-max-redirect-count=0 output=user as-value]; '
        ':local releaseData [:deserialize from=json value=($listing->"data") options=json.no-string-conversion]; '
        ':local assetId ""; '
        f':foreach item in=($releaseData->"assets") do={{:if (($item->"name")="{name}.rsc") do={{:set assetId [:tostr ($item->"id")]}}}}; '
        f':if (($releaseData->"tag_name")!="{version}" || !($assetId~"^[0-9]+\\$")) do={{:error "missing script"}}; '
        ':local got [/tool/fetch url=($root . "/assets/" . $assetId) http-header-field="Accept: application/octet-stream,User-Agent: RouterOS" check-certificate=yes http-max-redirect-count=4 output=user as-value]; '
        ':local code ($got->"data"); '
        ':if ([:convert $code from=raw transform=sha512 to=hex]!="'+digest+'") do={:error "script integrity"}; '
        '/file/add name='+file+' contents=$code; '
        ':onerror err in={/import file-name='+file+'} do={/file/remove [find where name="'+file+'"]; :error $err}; '
        '/file/remove [find where name="'+file+'"] }\n'
    )


def generate(dest, version, sources):
    if not re.fullmatch(r"v(?:0|[1-9][0-9]{0,3})(?:[.](?:0|[1-9][0-9]{0,3})){2}", version):
        raise ValueError("invalid stable version")
    dest.mkdir(parents=True, exist_ok=False)
    manifest = {"format": "xbox-1", "version": version}
    script = (HERE/"online.rsc.in").read_text().replace("@VERIFY@", (HERE/"check.inc").read_text()).replace("@VERSION@", version)
    with tempfile.TemporaryDirectory() as tmp:
        kit = Path(tmp)/"kit"
        subprocess.run([sys.executable, "-B", HERE/"package.py", *sources, kit], check=True)
        shutil.copyfile(kit/"Xbox-Download-Proxy-offline.zip", dest/"Xbox-Download-Proxy-offline.zip")
        for arch, key in [("x86_64", "X86"), ("arm64", "ARM")]:
            d = kit/arch
            data = (d/"xbox.tar").read_bytes()
            with tarfile.open(d/"xbox.tar") as t:
                m = json.load(t.extractfile("manifest.json"))[0]
                config = t.extractfile(m["Config"]).read()
                if json.loads(config)["config"]["Labels"]["org.opencontainers.image.version"] != version:
                    raise ValueError("mismatched version")
            image = hashlib.sha256(config).hexdigest()
            if not 1048576 <= len(data) <= 33554432:
                raise ValueError("unsupported size")
            digest = chain(data)
            manifest[arch] = {"image": image, "size": len(data), "chain": digest}
            script = script.replace("@"+key+"SIZE@", str(len(data))).replace("@"+key+"HASH@", digest)
            (dest/f"xbox-{arch}.tar").write_bytes(data)
        uninstall = (kit/"x86_64/uninstall.rsc").read_bytes()
        if uninstall != (kit/"arm64/uninstall.rsc").read_bytes():
            raise ValueError("uninstaller must support both architectures")
    (dest/"routeros.json").write_text(json.dumps(manifest, sort_keys=True)+"\n")
    for name, content in [("install", script.encode()), ("uninstall", uninstall)]:
        if b"@" in content or len(content) > 32768 or b"check-certificate=no" in content:
            raise ValueError("invalid script")
        (dest/(name+".rsc")).write_bytes(content)
        (dest/(name+".txt")).write_text(command(version, name, content))
    (dest/"ROUTEROS-SHA256SUMS").write_text("".join(
        hashlib.sha256(f.read_bytes()).hexdigest()+"  "+f.name+"\n" for f in sorted(dest.iterdir())
    ))


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        dirs = [Path(tmp)/a for a in ("amd64", "arm64")]
        for d in dirs:
            subprocess.run([sys.executable, "-B", HERE/"build.py", d.name, d, sys.argv[1]], check=True)
        generate(Path(sys.argv[2]), (ROOT/"VERSION").read_text().strip(), dirs)
