"""Pack committed source (or an explicit verified dev snapshot) and the two verified images as one offline release."""
import argparse
import hashlib
import os
import subprocess
from tempfile import TemporaryDirectory
from pathlib import Path
from zipfile import ZipFile, ZIP_DEFLATED, ZipInfo
try:
    from deploy.routeros import VERSION, archive_info
except ImportError:
    from routeros import VERSION, archive_info


def git_dirty_files(root: Path) -> list[str]:
    res = subprocess.run(
        ["git", "status", "--porcelain","-z","--no-renames", "--untracked-files=normal"],
        cwd=root,
        text=True,
        stdout=subprocess.PIPE,
        check=True,
    )
    dirty = []
    for raw in res.stdout.split("\0"):
        if not raw.strip():
            continue
        rel = raw[3:]
        if rel == "dist" or rel.startswith("dist/"):
            continue
        dirty.append(rel)
    return dirty


def list_worktree_files(root: Path) -> list[str]:
    res = subprocess.run(
        ["git", "ls-files","-z", "--cached", "--others", "--exclude-standard"],
        cwd=root,
        text=True,
        stdout=subprocess.PIPE,
        check=True,
    )
    files = []
    for rel in sorted(set(res.stdout.split("\0"))):
        if not rel or rel == "dist" or rel.startswith("dist/"):
            continue
        p = root / rel
        if p.is_file():
            files.append(rel)
    return files


def write_exec_Aware(z: ZipFile, src: Path, arcname: str):
    st = src.stat()
    info = ZipInfo(arcname)
    info.compress_type = ZIP_DEFLATED
    mode = st.st_mode & 0o777
    info.external_attr = (0o100000 | mode) << 16
    z.writestr(info, src.read_bytes())


# Accept exactly the offline inputs produced by build.sh. Never follow
# arbitrary paths from a checksum file or include other files from dist/.
BINARY_FILES = ("cacert.pem",) + tuple(
    f"xbox-download-proxy-{arch}"
    for arch in ("amd64", "arm64")
)


def binary_inputs(dist: Path) -> list[Path]:
    manifest = dist / "BINARIES.SHA256SUMS"
    if manifest.is_symlink() or not manifest.is_file():
        raise SystemExit("Missing binary manifest. Run build.sh first.")
    expected = set(BINARY_FILES)
    files = [manifest]
    for line in manifest.read_text(encoding="utf-8").splitlines():
        digest, sep, name = line.partition("  ")
        if not sep or name not in expected:
            raise SystemExit(f"Invalid or duplicate binary entry: {name!r}")
        expected.remove(name)
        path = dist / name
        if path.is_symlink() or not path.is_file() or hashlib.sha256(path.read_bytes()).hexdigest() != digest:
            raise SystemExit(f"Missing or mismatched offline input: {name}")
        files.append(path)
    if expected:
        raise SystemExit(f"Incomplete binary manifest: {sorted(expected)}")
    return files


def build_kit(root: Path, version: str = VERSION, snapshot_dev: bool = False) -> Path:
    dist = root / "dist"
    dirty = git_dirty_files(root)
    if dirty and not snapshot_dev:
        preview = ", ".join(dirty[:6])
        raise SystemExit(
            f"Refusing to pack stale HEAD source while working tree is dirty ({len(dirty)} modified/untracked files: {preview}). "
            "Commit a clean release revision first, or pass --snapshot-dev for an explicitly labeled local development snapshot."
        )

    suffix = "-offline-dev-snapshot-kit.zip" if (snapshot_dev and dirty) else "-kit.zip"
    out = dist / f"xbox-download-proxy-{version}{suffix}"
    extra = [dist / "SHA256SUMS", dist / "deploy.html"]
    extra.extend(binary_inputs(dist))

    html = (dist / "deploy.html").read_text(encoding="utf-8")
    for arch in ("amd64", "arm64"):
        path, image_id = archive_info(dist, arch, version=version)
        if image_id not in html or hashlib.sha256(path.read_bytes()).hexdigest() not in html:
            raise SystemExit("Regenerate deploy.html with the current image archives")
        extra.append(path)

    # A bad build must leave the last verified archive intact.
    with TemporaryDirectory(dir=dist, prefix=".kit-") as folder:
        staged = Path(folder) / out.name
        write_kit(root, staged, version, dirty, extra, snapshot_dev)
        staged.replace(out)
    return out


def write_kit(root: Path, out: Path, version: str, dirty: list[str], extra: list[Path], snapshot_dev: bool):
    manifest_rows = []
    if not snapshot_dev:
        subprocess.run(
            ["git", "archive", "--format=zip", "--prefix=xbox-download-proxy/", "-o", str(out), "HEAD"],
            cwd=root,
            check=True,
        )
        with ZipFile(out, "r") as zf:
            for name in sorted(zf.namelist()):
                if name.endswith("/") or name.startswith("xbox-download-proxy/dist/"):
                    continue
                rel = name[len("xbox-download-proxy/"):]
                digest = hashlib.sha256(zf.read(name)).hexdigest()
                manifest_rows.append(f"{digest}  {rel}")
        with ZipFile(out, "a", ZIP_DEFLATED) as z:
            z.writestr("xbox-download-proxy/SOURCE-MANIFEST.sha256", "\n".join(manifest_rows) + "\n")
            for item in extra:
                z.write(item, "xbox-download-proxy/dist/" + item.name)
    else:
        head_rev = subprocess.run(
            ["git", "rev-parse", "--short=12", "HEAD"],
            cwd=root,
            text=True,
            stdout=subprocess.PIPE,
            check=True,
        ).stdout.strip()
        work_files = list_worktree_files(root)
        with ZipFile(out, "w", ZIP_DEFLATED) as z:
            for rel in work_files:
                src = root / rel
                digest = hashlib.sha256(src.read_bytes()).hexdigest()
                manifest_rows.append(f"{digest}  {rel}")
                write_exec_Aware(z, src, "xbox-download-proxy/" + rel)
            z.writestr("xbox-download-proxy/SOURCE-MANIFEST.sha256", "\n".join(manifest_rows) + "\n")
            notice = (
                "DEVELOPMENT SNAPSHOT KIT (NOT FOR PRODUCTION RELEASE)\n"
                f"Base HEAD commit: {head_rev}\n"
                f"Candidate version: {version}\n"
                f"Dirty worktree files included: {len(dirty)}\n"
                "All packed source files match the exact working tree used to compile the bundled images.\n"
            )
            z.writestr("xbox-download-proxy/DEV-SNAPSHOT-NOTICE.txt", notice)
            for item in extra:
                z.write(item, "xbox-download-proxy/dist/" + item.name)

    with ZipFile(out) as z:
        if z.testzip() or not (z.getinfo("xbox-download-proxy/deploy/install.sh").external_attr >> 16 & 0o111):
            raise SystemExit("Invalid installation kit")
        for row in z.read("xbox-download-proxy/SOURCE-MANIFEST.sha256").decode().splitlines():
            if not row.strip():
                continue
            digest, rel = row.split(None, 1)
            if hashlib.sha256(z.read("xbox-download-proxy/" + rel)).hexdigest() != digest:
                raise SystemExit(f"Source manifest checksum mismatch for {rel}")
        for manifest in ("SHA256SUMS", "BINARIES.SHA256SUMS"):
            for row in z.read("xbox-download-proxy/dist/" + manifest).decode().splitlines():
                digest, name = row.split()
                if hashlib.sha256(z.read("xbox-download-proxy/dist/" + name)).hexdigest() != digest:
                    raise SystemExit(f"Checksum mismatch in kit: {name}")


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--version", default=os.environ.get("VERSION", VERSION))
    p.add_argument("--snapshot-dev", action="store_true", help="Pack exact working tree snapshot with SOURCE-MANIFEST.sha256 for local candidate testing")
    args = p.parse_args()
    root = Path(__file__).resolve().parents[1]
    out = build_kit(root, version=args.version, snapshot_dev=args.snapshot_dev)
    print(out.name, hashlib.sha256(out.read_bytes()).hexdigest())


if __name__ == "__main__":
    main()
