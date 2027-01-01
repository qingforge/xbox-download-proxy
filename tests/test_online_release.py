import hashlib
from pathlib import Path
import unittest

from deploy.fresh.release import chain, command, generate, HERE, ORIGIN


class OnlineRelease(unittest.TestCase):
    def test_chunk_boundary_and_mutation(self):
        a = b"\0" * 32768
        b = b"\x80z\xff"
        first = hashlib.sha512(a).hexdigest()
        self.assertEqual(chain(a), first)
        self.assertEqual(chain(a+b), hashlib.sha512(first.encode()+b).hexdigest())
        self.assertNotEqual(chain(b+a), chain(a+b))
        self.assertNotEqual(chain(a+b), chain(a+b[:-1]))

    def test_bootstrap_pin_and_fresh_file(self):
        for op in ("install", "uninstall"):
            body = b"test"
            cmd = command("v1.2.0", op, body)
            self.assertIn(f"{ORIGIN}/v1.2.0/{op}.rsc", cmd)
            self.assertIn("check-certificate=yes", cmd)
            self.assertLess(cmd.index("/file/find"), cmd.index("/file/add"))
            self.assertLess(cmd.index(hashlib.sha512(body).hexdigest()), cmd.index("/import"))
            self.assertNotIn(":parse", cmd)
            self.assertLess(len(cmd), 1024)

    def test_release_scope(self):
        for invalid in ("main", "v1.2.3-rc.1", "v1.2.03", "v1.2.10000", "../"):
            with self.assertRaises(ValueError):
                generate(None, invalid, [])
        script = (HERE/"upgrade.inc").read_text()
        self.assertIn("($job->\"Stamp\")!=$stamp", script)
        self.assertIn("$target>$current", script)
        sequence = ["$verify $stageFile", "/container/add", "idle ", "/container/stop $cid", "/container/start $stage", "live ", "/container/start $cid"]
        offsets = [script.index(item) for item in sequence]
        self.assertEqual(offsets, sorted(offsets))
        for name in ["upgrade.inc", "online.rsc.in", "uninstall.rsc.in"]:
            text = (HERE/name).read_text()
            self.assertNotIn("check-certificate=no", text)
            self.assertNotIn("/ip/dns/set", text)
            self.assertNotIn("/system/reboot", text)
            self.assertNotIn(":parse", text)
