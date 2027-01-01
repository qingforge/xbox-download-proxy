"""Exercise the deployment client against a fake SSH transcript and a real tar."""
from argparse import Namespace
import contextlib
import io
from pathlib import Path
import unittest
from unittest.mock import patch
from deploy.routeros import archive_info, install

DIST = Path(__file__).resolve().parent.parent / "dist"


class Fake:
    def __init__(self):
        self.uploaded = None
        self.commands = []
        self.count = 3
        self.conflict = False
        self.privileged = False
        self.changed = False
        self.path, self.image_id = archive_info(DIST, "amd64")

    def upload(self, path, remote):
        self.uploaded = (path, remote)

    def run(self, cmd):
        self.commands.append(cmd)
        if "architecture-name" in cmd:
            return "x86_64"
        if "device-mode" in cmd:
            return "true"
        if "veth get" in cmd:
            return ";".join(f"172.24.8.{i}/29" for i in range(2, 3+self.count))
        if cmd.startswith("/container print count-only where interface"):
            return "1" if self.conflict or self.uploaded else "0"
        if "mounts print" in cmd or "package print" in cmd or "veth print" in cmd or 'name="disk1"' in cmd:
            return "1"
        if "stopped=yes" in cmd or "running=yes" in cmd:
            return "1"
        if "count-only" in cmd:
            return "0"
        if "file get" in cmd:
            return str(self.path.stat().st_size)
        if "image-id" in cmd:
            return "different" if self.changed else self.image_id
        if "privileged" in cmd:
            return str(self.privileged).lower()
        if cmd.startswith(("/container envs add ", "/container add ", "/container start ")):
            return "OK"
        raise AssertionError(cmd)


class RouterOS(unittest.TestCase):
    def setUp(self):
        self.conn = Fake()
        self.args = Namespace(router="test-router", veth="veth-xbox-download-proxy", name="xbox-download-proxy", disk="disk1",
                              listen="172.24.8.2", client="192.168.50.17", port=18080,
                              sources="172.24.8.3,172.24.8.4,172.24.8.5", dist=DIST, apply=True, dashboard=False)

    def deploy(self):
        with patch("deploy.routeros.time.sleep"), contextlib.redirect_stdout(io.StringIO()):
            install(self.args, self.conn, DIST)

    def test_preview(self):
        self.args.apply = False
        self.deploy()
        self.assertIsNone(self.conn.uploaded)
        self.assertFalse(any(" add " in s or " start " in s for s in self.conn.commands))

    def test_install(self):
        self.deploy()
        self.assertEqual(self.conn.uploaded[1], "disk1/xbox-download-proxy.tar")
        writes = [c for c in self.conn.commands if " add " in c or " start " in c]
        self.assertEqual(len(writes), 5)
        self.assertTrue(all(c.startswith("/container ") for c in writes))
        self.assertIn("start-on-boot=no", writes[3])
        self.assertIn("memory-max=268435456", writes[3])
        self.assertIn("start", writes[4])

    def test_conflict(self):
        self.conn.conflict = True
        with self.assertRaises(ValueError):
            self.deploy()
        self.assertIsNone(self.conn.uploaded)

    def test_unsafe_name(self):
        self.args.name = 'x";:put 1'
        with self.assertRaises(ValueError):
            self.deploy()
        self.assertFalse(self.conn.commands)

    def test_variable_sources(self):
        for count in (0, 1, 2, 3, 4, 8):
            with self.subTest(count=count):
                self.conn = Fake()
                self.conn.count = count
                self.args.sources = ",".join(f"172.24.8.{i}" for i in range(3, 3+count))
                self.args.dashboard = True
                self.deploy()
                commands = "\n".join(self.conn.commands)
                self.assertIn('XBOX_DOWNLOAD_PROXY_DASHBOARD" value="1"', commands)
                self.assertEqual("XBOX_DOWNLOAD_PROXY_SOURCES" in commands, bool(count))
                if count:
                    self.assertIn('value="'+self.args.sources+'"', commands)

    def test_invalid_sources(self):
        for sources in ["172.24.8.3,", "172.24.8.2", "172.24.8.3,172.24.8.3",
                        ",".join(f"172.24.8.{i}" for i in range(3,12))]:
            self.args.sources = sources
            with self.assertRaises(ValueError):
                self.deploy()
            self.assertFalse(self.conn.commands)

    def test_wrong_veth(self):
        self.args.listen = "172.24.8.6"
        with self.assertRaises(ValueError):
            self.deploy()
        self.assertIsNone(self.conn.uploaded)

    def test_wrong_image(self):
        self.conn.changed = True
        with self.assertRaises(ValueError):
            self.deploy()
        self.assertFalse(any(" start " in s for s in self.conn.commands))

    def test_privileged(self):
        self.conn.privileged = True
        with self.assertRaises(ValueError):
            self.deploy()
        self.assertFalse(any(" start " in s for s in self.conn.commands))

    def test_arm64(self):
        self.assertEqual(len(archive_info(DIST, "arm64")[1]), 64)

    def test_dns_modes(self):
        for mode in ("conditional", "standalone", "benchmark"):
            self.conn = Fake()
            self.args.dns_mode = mode
            self.args.dns_networks = "192.168.50.0/24"
            self.args.state_mount = "xbox-state"
            self.args.control = True
            self.args.admin_token = "isolated-token-1234"
            self.deploy()
            joined = "\n".join(self.conn.commands)
            self.assertIn('DNS_MODE" value="' + mode + '"', joined)
            self.assertIn('DNS_NETWORKS" value="192.168.50.0/24"', joined)
            self.assertIn('MGMT_ONLY_TLS" value="1"', joined)
            self.assertIn('mountlists="xbox-state"', joined)
            self.assertNotIn("/ip/", joined)
            self.assertNotIn("/system/scheduler", joined)
