"""Pack committed source and the two verified images as one offline release."""
import hashlib
import subprocess
from pathlib import Path
from zipfile import ZipFile, ZIP_DEFLATED
from routeros import VERSION, archive_info

root = Path(__file__).resolve().parents[1]
dist = root / "dist"
out = dist / f"xbox-download-proxy-{VERSION}-kit.zip"
extra = [dist / "SHA256SUMS", dist / "deploy.html"]
html = extra[1].read_text(encoding="utf-8")
for arch in ("amd64", "arm64"):
    path, image_id = archive_info(dist, arch)
    if image_id not in html or hashlib.sha256(path.read_bytes()).hexdigest() not in html:
        raise SystemExit("Regenerate deploy.html with the current image archives")
    extra.append(path)
subprocess.run(["git", "archive", "--format=zip", "--prefix=xbox-download-proxy/", "-o", str(out), "HEAD"],
               cwd=root, check=True)
with ZipFile(out, "a", ZIP_DEFLATED) as z:
    for item in extra:
        z.write(item, "xbox-download-proxy/dist/" + item.name)
with ZipFile(out) as z:
    if z.testzip() or not (z.getinfo("xbox-download-proxy/deploy/install.sh").external_attr >> 16 & 0o111):
        raise SystemExit("Invalid installation kit")
    for row in z.read("xbox-download-proxy/dist/SHA256SUMS").decode().splitlines():
        digest, name = row.split()
        if hashlib.sha256(z.read("xbox-download-proxy/dist/" + name)).hexdigest() != digest:
            raise SystemExit("Checksum mismatch in kit")
print(out.name, hashlib.sha256(out.read_bytes()).hexdigest())
