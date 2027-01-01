"""Automated regressions for reproducible packaging, dirty-worktree guard, CA bundle validation, and RouterOS control options."""
from argparse import Namespace
import contextlib
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import unittest
from unittest.mock import patch
from zipfile import ZipFile

from deploy import kit, routeros, verify_offline

ROOT = Path(__file__).resolve().parent.parent


def make_synthetic_image_tar(folder: Path, version: str, arch: str) -> tuple[Path, str]:
    cfg_obj = {
        "architecture": arch,
        "os": "linux",
        "config": {
            "User": "65534:65534",
            "Entrypoint": ["/xbox-download-proxy"],
            "Labels": {"org.opencontainers.image.version": version},
        },
    }
    cfg_bytes = json.dumps(cfg_obj).encode("utf-8")
    image_id = hashlib.sha256(cfg_bytes).hexdigest()
    cfg_name = f"{image_id}.json"
    manifest_bytes = json.dumps([{"Config": cfg_name, "Layers": []}]).encode("utf-8")

    tar_path = folder / f"xbox-download-proxy-{version}-{arch}.tar"
    with tarfile.open(tar_path, "w") as tf:
        for name, raw in ((cfg_name, cfg_bytes), ("manifest.json", manifest_bytes)):
            ti = tarfile.TarInfo(name)
            ti.size = len(raw)
            tf.addfile(ti, io.BytesIO(raw))
    return tar_path, image_id


class PackagingAndCAValidationTests(unittest.TestCase):
    def test_version_source_unification(self):
        ver = (ROOT / "VERSION").read_text(encoding="utf-8").strip()
        self.assertTrue(ver)
        self.assertEqual(routeros.VERSION, ver)
        for compose_name in ("compose.yaml", "compose.host.yaml"):
            text = (ROOT / compose_name).read_text(encoding="utf-8")
            self.assertIn(f"ghcr.io/qingforge/xbox-download-proxy:{ver}", text)
            self.assertIn(":/state", text)

    def test_missing_and_mismatched_ca_bundle_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            build = Path(tmp) / "build.sh"
            shutil.copy2(ROOT / "build.sh", build)
            dist = Path(tmp) / "dist"
            dist.mkdir()
            (dist / "cacert.pem").write_bytes(b"original")
            bad_ca = Path(tmp) / "bad.pem"
            bad_ca.write_text("not a certificate\n", encoding="utf-8")
            env = dict(os.environ, XBOX_CA_BUNDLE=str(bad_ca), VERSION="v0.0.0-test")
            res = subprocess.run(
                ["sh", str(build), "binaries"],
                cwd=tmp,
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("PEM certificates", res.stderr)

            missing_ca = Path(tmp) / "missing.pem"
            env2 = dict(os.environ, XBOX_CA_BUNDLE=str(missing_ca), VERSION="v0.0.0-test")
            res2 = subprocess.run(
                ["sh", str(build), "binaries"],
                cwd=tmp,
                env=env2,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertNotEqual(res2.returncode, 0)
            self.assertIn("does not exist or is empty", res2.stderr)
            bad_ca.write_text("-----BEGIN CERTIFICATE-----\ninvalid\n")
            res3 = subprocess.run(["sh", str(build), "binaries"], cwd=tmp, env=env, capture_output=True, text=True)
            self.assertNotEqual(res3.returncode, 0)
            self.assertIn("SHA-256 mismatch", res3.stderr)
            self.assertEqual({p.name:p.read_bytes() for p in dist.iterdir()}, {"cacert.pem":b"original"})

    def test_dirty_worktree_rejected_and_snapshot_dev_matches_worktree(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            repo.mkdir()
            subprocess.run(["git", "init", "-q"], cwd=repo, check=True)
            subprocess.run(["git", "config", "user.email", "test@example.invalid"], cwd=repo, check=True)
            subprocess.run(["git", "config", "user.name", "Test"], cwd=repo, check=True)

            (repo / "VERSION").write_text("v1.0.0-test\n", encoding="utf-8")
            (repo / "LICENSE").write_text((ROOT / "LICENSE").read_text(encoding="utf-8"), encoding="utf-8")
            (repo / "main.go").write_text("package main\n// old committed version\n", encoding="utf-8")
            deploy_dir = repo / "deploy"
            deploy_dir.mkdir()
            install_sh = deploy_dir / "install.sh"
            install_sh.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            install_sh.chmod(0o755)
            shutil.copy2(ROOT / "deploy" / "installer.template.html", deploy_dir / "installer.template.html")

            subprocess.run(["git", "add", "."], cwd=repo, check=True)
            subprocess.run(["git", "commit", "-q", "-m", "initial"], cwd=repo, check=True)

            # Mutate main.go and add new untracked store.go in working tree
            (repo / "main.go").write_text("package main\n// modified candidate worktree\n", encoding="utf-8")
            (repo / "store.go").write_text("package main\n// new untracked file\n", encoding="utf-8")

            (repo / "验收 清单.md").write_text("测试", encoding="utf-8")
            self.assertIn("验收 清单.md", kit.list_worktree_files(repo))
            dist = repo / "dist"
            dist.mkdir()
            sums = []
            meta = {"version": "v1.0.0-test"}
            for arch in ("amd64", "arm64"):
                p, img_id = make_synthetic_image_tar(dist, "v1.0.0-test", arch)
                sha = hashlib.sha256(p.read_bytes()).hexdigest()
                sums.append(f"{sha}  {p.name}")
                meta[arch] = {"file": p.name, "sha256": sha, "id": img_id, "size": p.stat().st_size}
            (dist / "SHA256SUMS").write_text("\n".join(sums) + "\n", encoding="utf-8")
            tmpl = (deploy_dir / "installer.template.html").read_text(encoding="utf-8")
            (dist / "deploy.html").write_text(
                tmpl.replace("__BUILD__", json.dumps(meta)).replace("__LICENSE__", "MITNC"),
                encoding="utf-8",
            )

            # 1. Official kit MUST reject dirty worktree so stale HEAD source is never mixed with new images
            with self.assertRaises(SystemExit) as ctx:
                kit.build_kit(repo, version="v1.0.0-test", snapshot_dev=False)
            self.assertIn("dirty", str(ctx.exception))

            rows = []
            for name in kit.BINARY_FILES:
                item = dist / name
                item.write_bytes(name.encode())
                rows.append(f"{hashlib.sha256(item.read_bytes()).hexdigest()}  {name}")
            manifest = dist / "BINARIES.SHA256SUMS"
            manifest.write_text("\n".join(rows) + "\n")
            (dist / "unrelated.bin").write_bytes(b"do not ship")
            # 2. Explicit --snapshot-dev packs exact working tree + SOURCE-MANIFEST.sha256 + DEV-SNAPSHOT-NOTICE.txt
            out = kit.build_kit(repo, version="v1.0.0-test", snapshot_dev=True)
            self.assertTrue(out.name.endswith("-dev-snapshot-kit.zip"))
            with ZipFile(out) as zf:
                packed_main = zf.read("xbox-download-proxy/main.go").decode("utf-8")
                self.assertIn("modified candidate worktree", packed_main)
                self.assertIn("xbox-download-proxy/store.go", zf.namelist())
                self.assertIn("xbox-download-proxy/DEV-SNAPSHOT-NOTICE.txt", zf.namelist())
                self.assertIn("xbox-download-proxy/SOURCE-MANIFEST.sha256", zf.namelist())

                self.assertNotIn("xbox-download-proxy/dist/unrelated.bin", zf.namelist())
                for name in kit.BINARY_FILES:
                    self.assertEqual(zf.read("xbox-download-proxy/dist/" + name), name.encode())

            previous = out.read_bytes()
            for invalid in (rows[:-1], rows + rows[:1], rows + ["0" * 64 + "  ../main.go"]):
                manifest.write_text("\n".join(invalid) + "\n")
                with self.assertRaises(SystemExit):
                    kit.build_kit(repo, version="v1.0.0-test", snapshot_dev=True)
                self.assertEqual(out.read_bytes(), previous)
            manifest.write_text("\n".join(rows) + "\n")
            (dist / "cacert.pem").write_bytes(b"changed")
            with self.assertRaisesRegex(SystemExit, "cacert.pem"):
                kit.build_kit(repo, version="v1.0.0-test", snapshot_dev=True)
            self.assertEqual(out.read_bytes(), previous)

    def test_extracted_sources_and_image_payload(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            names = ["VERSION", "main.go", "deploy/install.sh", "LICENSE", "NOTICE", "验收 清单.md"]
            rows = []
            for name in names:
                path = root / name
                path.parent.mkdir(exist_ok=True)
                path.write_bytes(name.encode())
                rows.append(f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {name}")
            manifest = root / "SOURCE-MANIFEST.sha256"
            manifest.write_text("\n".join(rows))
            self.assertEqual(verify_offline.verify_sources(root), len(names))
            (root / "验收 清单.md").write_bytes(b"changed")
            with self.assertRaisesRegex(ValueError, "checksum mismatch"):
                verify_offline.verify_sources(root)
            manifest.write_text("\n".join(rows[:-1] + [rows[0]]))
            with self.assertRaisesRegex(ValueError, "Invalid or missing"):
                verify_offline.verify_sources(root)
            # A self-consistent outer checksum is insufficient when a loose
            # executable and its image were produced by different builds.
            layer = io.BytesIO()
            with tarfile.open(fileobj=layer, mode="w:gz") as tf:
                f = tarfile.TarInfo("xbox-download-proxy")
                f.size = len(b"main.go")
                tf.addfile(f, io.BytesIO(b"main.go"))
            image = root / "image.tar"
            with tarfile.open(image, "w") as tf:
                for name, data in [("manifest.json", b'[{"Layers":["data"]}]'), ("data", layer.getvalue())]:
                    f = tarfile.TarInfo(name)
                    f.size = len(data)
                    tf.addfile(f, io.BytesIO(data))
            files = {"xbox-download-proxy": root / "main.go"}
            verify_offline.check_layers(image, files)
            (root / "main.go").write_bytes(b"changed")
            with self.assertRaisesRegex(ValueError, "contents differ"):
                verify_offline.check_layers(image, files)

    def test_routeros_control_mode_requires_token_and_mounts_state(self):
        with tempfile.TemporaryDirectory() as tmp:
            dist = Path(tmp)
            ver = routeros.VERSION
            sums = []
            amd_tar, amd_id = make_synthetic_image_tar(dist, ver, "amd64")
            sums.append(f"{hashlib.sha256(amd_tar.read_bytes()).hexdigest()}  {amd_tar.name}")
            (dist / "SHA256SUMS").write_text("\n".join(sums) + "\n", encoding="utf-8")

            class FakeConn:
                def __init__(self):
                    self.commands = []
                    self.uploaded = None

                def upload(self, p, r):
                    self.uploaded = (p, r)

                def run(self, cmd):
                    self.commands.append(cmd)
                    if "architecture-name" in cmd:
                        return "x86_64"
                    if "device-mode" in cmd:
                        return "true"
                    if "veth get" in cmd:
                        return "172.24.8.2/29;172.24.8.3/29"
                    if cmd.startswith("/container print count-only where interface"):
                        return "1" if self.uploaded else "0"
                    if "mounts print" in cmd or "package print" in cmd or "veth print" in cmd or 'name="disk1"' in cmd:
                        return "1"
                    if "stopped=yes" in cmd or "running=yes" in cmd:
                        return "1"
                    if "count-only" in cmd:
                        return "0"
                    if "file get" in cmd:
                        return str(amd_tar.stat().st_size)
                    if "image-id" in cmd:
                        return amd_id
                    if "privileged" in cmd:
                        return "false"
                    if cmd.startswith(("/container envs add ", "/container add ", "/container start ")):
                        return "OK"
                    raise AssertionError(cmd)

            base_kwargs = dict(
                router="test-router",
                veth="veth-xbox",
                name="xbox-proxy",
                disk="disk1",
                listen="172.24.8.2",
                client="192.168.50.17",
                port=18080,
                sources="172.24.8.3",
                dist=dist,
                apply=True,
                dashboard=False,
                control=True,
                admin_token="",
                state_mount="xbox-state",
                ext_url="http://192.168.50.20:18081",
            )
            # Without token -> rejected fail-closed
            with self.assertRaises(ValueError):
                with patch("deploy.routeros.time.sleep"), contextlib.redirect_stdout(io.StringIO()):
                    routeros.install(Namespace(**base_kwargs), FakeConn(), dist)

            # With >=16-char token -> configures control, state, mount, and start-on-boot=no
            base_kwargs["admin_token"] = "admin-token-12345678"
            conn = FakeConn()
            with patch("deploy.routeros.time.sleep"), contextlib.redirect_stdout(io.StringIO()):
                routeros.install(Namespace(**base_kwargs), conn, dist)
            joined = "\n".join(conn.commands)
            self.assertIn('key="XBOX_DOWNLOAD_PROXY_DASHBOARD" value="control"', joined)
            self.assertIn('key="XBOX_DOWNLOAD_PROXY_STATE" value="/state/settings.json"', joined)
            self.assertIn('mountlists="xbox-state"', joined)
            self.assertIn("start-on-boot=no", joined)


if __name__ == "__main__":
    unittest.main()
