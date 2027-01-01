"""Exercise the installer's failure paths with a local Docker command double."""
import hashlib
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


class InstallerTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.trace = self.root / "commands"
        self.script = Path(__file__).resolve().parents[1] / "deploy/install.sh"
        docker = self.root / "docker"
        docker.write_text("""#!/bin/sh
echo "$* image=${XBOX_DOWNLOAD_PROXY_IMAGE:-none} dash=${XBOX_DOWNLOAD_PROXY_DASHBOARD:-0}" >> "$TRACE"
case "$*" in
  'info '*) echo arm64 ;;
  'compose -f compose.yaml ps -q proxy') echo previous ;;
  'inspect '*) echo sha256:old ;;
  'compose -f compose.yaml up '*) test "$XBOX_DOWNLOAD_PROXY_IMAGE" = sha256:old ;;
  'load '*) echo 'Loaded image: xbox-download-proxy:v0.9.0-arm64' ;;
esac
""")
        docker.chmod(0o755)
        self.env = dict(PATH=f"{self.root}:{os.environ['PATH']}", TRACE=str(self.trace),
                        XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN="isolated-test-token")

    def test_failed_update_restores_old_image(self):
        result = subprocess.run(["sh", self.script, "--control"], env=self.env, capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Restored previous image sha256:old", result.stderr)
        attempts = [row for row in self.trace.read_text().splitlines() if " up -d " in row]
        self.assertEqual(len(attempts), 2)
        self.assertIn("image=sha256:old dash=control", attempts[1])

    def test_unverified_archive_never_loaded(self):
        archive = self.root / "xbox-download-proxy-v0.9.0-arm64.tar"
        archive.write_bytes(b"invalid")
        manifest = self.root / "SHA256SUMS"
        manifest.write_text(f"{hashlib.sha256(b'valid').hexdigest()}  {archive.name}\n")
        result = subprocess.run(["sh", self.script, "--rollback", archive], env=self.env, capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Checksum mismatch", result.stderr)
        self.assertNotIn("load -i", self.trace.read_text())
