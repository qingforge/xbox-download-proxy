#!/usr/bin/env python3
"""One scheduled check. Only the pinned private admin endpoint receives credentials."""
import argparse
import hashlib
import http.client
import ipaddress
import json
from pathlib import Path
import ssl
import sys
import time

GROUPS = ("XboxCn1", "XboxCn2", "Akamai", "AkamaiV2", "XboxApp", "Ps")


def management(cfg, action, payload=None):
    address = ipaddress.IPv4Address(cfg["host"])
    if not address.is_private:
        raise ValueError("private endpoint required")
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE  # Enforce the exact DER pin before sending any headers.
    c = http.client.HTTPSConnection(str(address), cfg["port"], context=ctx,
                                    timeout=12, source_address=(cfg["source"], 0))
    try:
        c.connect()
        if hashlib.sha256(c.sock.getpeercert(True)).hexdigest() != cfg["certificate"]:
            raise ValueError("unexpected management certificate")
        token = Path(cfg["tokenFile"]).read_text().strip()
        headers = {"Authorization": "Bearer " + token, "Content-Type": "application/json",
                   "Origin": "https://%s:%d" % (address, cfg["port"]), "Connection": "close"}
        c.request("GET" if payload is None else "POST", "/api/v1/selection/" + action,
                  None if payload is None else json.dumps(payload, ensure_ascii=False).encode(), headers)
        res = c.getresponse()
        if res.status != 200:
            raise RuntimeError("management status %d" % res.status)
        return json.loads(res.read(1 << 20))
    finally:
        c.close()


def fetch():
    files = {}
    ctx = ssl.create_default_context()
    for key in GROUPS:
        c = http.client.HTTPSConnection("raw.githubusercontent.com", timeout=18, context=ctx)
        try:
            c.request("GET", "/skydevil88/XboxDownload/master/IP/IP.%s.txt" % key,
                      headers={"User-Agent": "Xbox-Download-Proxy-Catalog"})
            r = c.getresponse()
            data = r.read(262145)
            if r.status != 200 or len(data) > 262144:
                raise ValueError("source response invalid")
            text = data.decode("utf-8-sig")
            if not text.splitlines() or text.splitlines()[0] != key:
                raise ValueError("unexpected group")
            files[key] = text
        finally:
            c.close()
    return files


def due(info, now):
    if info["Error"] and now - info["Checked"] < 3600000 and not info["Requested"]:
        return False
    stamp = info["Updated"] if info["Error"] else info["Checked"]
    return info["Requested"] or (info["Hours"] > 0 and now - stamp >= info["Hours"] * 3600000)


def run(cfg):
    response = management(cfg, "status")
    if not due(response["lists"], response["now"]):
        return "not due"
    trial = response["trial"]
    if trial["Running"] or trial["Applied"] or trial["Verifying"]:
        return "deferred"
    try:
        response = management(cfg, "sync", {"files": fetch()})
    except Exception:
        management(cfg, "sync", {"error": "retrieval failed"})
        raise
    return "checked %d" % response["lists"]["Checked"]


if __name__ == "__main__":
    p = argparse.ArgumentParser()
    p.add_argument("config", type=Path)
    args = p.parse_args()
    try:
        print(run(json.loads(args.config.read_text())))
    except Exception as exc:
        print("catalog sync failed", type(exc).__name__, file=sys.stderr)
        sys.exit(1)
