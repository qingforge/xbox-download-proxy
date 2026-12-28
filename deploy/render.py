"""Build the offline assistant from the exact release artifacts."""
import hashlib
from html import escape
import json
from pathlib import Path
from routeros import VERSION, archive_info

root = Path(__file__).resolve().parent
dist = root.parent / "dist"
data = dict(version=VERSION)
for arch in ("amd64", "arm64"):
    path, image_id = archive_info(dist, arch)
    data[arch] = {"file": path.name, "sha256": hashlib.sha256(path.read_bytes()).hexdigest(),
                  "id": image_id, "size": path.stat().st_size}
html = (root / "installer.template.html").read_text(encoding="utf-8")
html = html.replace("__LICENSE__", escape((root.parent / "LICENSE").read_text(encoding="utf-8")))
(dist / "deploy.html").write_text(html.replace("__BUILD__", json.dumps(data)), encoding="utf-8")
