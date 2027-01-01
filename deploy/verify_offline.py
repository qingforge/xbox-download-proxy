"""Read-only consistency checks for an extracted installation kit. No Docker or network."""
import hashlib
import json
from pathlib import Path
import re
import tarfile

if __package__:
    from .kit import binary_inputs
    from .routeros import archive_info
else:
    from kit import binary_inputs
    from routeros import archive_info


def verify_sources(root: Path) -> int:
    checked = set()
    for line in (root / "SOURCE-MANIFEST.sha256").read_text(encoding="utf-8").splitlines():
        digest, sep, name = line.partition("  ")
        path = root / name
        if (not sep or not name or name in checked or Path(name).is_absolute()
                or ".." in Path(name).parts or path.resolve() != path or not path.is_file()):
            raise ValueError(f"Invalid or missing source: {name!r}")
        if hashlib.sha256(path.read_bytes()).hexdigest() != digest:
            raise ValueError(f"Source checksum mismatch: {name}")
        checked.add(name)
    if not {"VERSION", "main.go", "deploy/install.sh", "LICENSE", "NOTICE"} <= checked:
        raise ValueError("Incomplete source manifest")
    return len(checked)


def check_layers(image: Path, files: dict[str, Path]):
    # These scratch images contain one copy of each file. Never extract a layer.
    remaining = dict(files)
    with tarfile.open(image, "r:") as archive:
        manifest, = json.load(archive.extractfile("manifest.json"))
        for layer in manifest["Layers"]:
            with tarfile.open(fileobj=archive.extractfile(layer), mode="r|*") as contents:
                for entry in contents:
                    name = entry.name.removeprefix("./")
                    if entry.isdir() or (name == "state/.keep" and entry.isfile() and entry.size == 0):
                        continue
                    expected = remaining.pop(name, None)
                    if not expected or not entry.isfile() or entry.size != expected.stat().st_size:
                        raise ValueError(f"Unexpected image entry or size: {name}")
                    if contents.extractfile(entry).read() != expected.read_bytes():
                        raise ValueError(f"Image contents differ: {name}")
    if remaining:
        raise ValueError(f"Missing image entries: {sorted(remaining)}")


def verify(root: Path):
    root = root.resolve()
    count = verify_sources(root)
    dist = root / "dist"
    version = (root / "VERSION").read_text().strip()
    if not re.fullmatch(r"[a-zA-Z0-9._-]+", version):
        raise ValueError("Invalid version")
    files = binary_inputs(dist)
    print(f"{version} verified {count} source files and {len(files)-1} binary inputs")
    html = (dist / "deploy.html").read_text(encoding="utf-8")
    for arch in ("amd64", "arm64"):
        path, image_id = archive_info(dist, arch, version=version)
        if image_id not in html or hashlib.sha256(path.read_bytes()).hexdigest() not in html:
            raise ValueError(f"Deployment page mismatch: {arch}")
        check_layers(path, {
            "xbox-download-proxy": dist / f"xbox-download-proxy-{arch}",
            "etc/ssl/certs/ca-certificates.crt": dist / "cacert.pem",
            "NOTICE": root / "NOTICE",
            "LICENSE": root / "LICENSE",
        })
        print(f"{arch} verified image {image_id}")


if __name__ == "__main__":
    try:
        verify(Path(__file__).resolve().parents[1])
    except (OSError, ValueError, KeyError, tarfile.TarError) as exc:
        raise SystemExit(f"Verification failed: {exc}") from exc
