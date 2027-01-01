"""Build a shareable kit from the two outputs of build.py; never include router data."""
from pathlib import Path
import hashlib,io,json,sys,tarfile,zipfile,shutil
root=Path(__file__).resolve().parents[2]
out=Path(sys.argv[3]).resolve()
out.mkdir(parents=True,exist_ok=False)
def digest(b):return hashlib.sha256(b).hexdigest()
for arch,src in zip(('amd64','arm64'),sys.argv[1:3]):
    d=out/('x86_64' if arch=='amd64' else arch)
    d.mkdir()
    for f in ('install.rsc','uninstall.rsc','xbox.tar'):
        shutil.copyfile(Path(src)/f,d/f)
    data=(d/'xbox.tar').read_bytes()
    script=(d/'install.rsc').read_bytes()
    assert 0<len(script)<=49152 and data[512:512+49152].rstrip()==script.rstrip()
    assert str(len(data)).encode() in script and b'@' not in script
    with tarfile.open(fileobj=io.BytesIO(data)) as t:
        m=json.load(t.extractfile('manifest.json'))[0]
        cfg=t.extractfile(m['Config']).read()
        assert digest(cfg).encode() in script
        c=json.loads(cfg)
        assert c['architecture']==arch and c['os']=='linux' and c['config']['User']=='65534:65534'
        assert not c['config'].get('Env')
        with tarfile.open(fileobj=t.extractfile(m['Layers'][0])) as l:
            assert set(l.getnames())=={'xbox-download-proxy','LICENSE','NOTICE','state','etc/ssl/certs/ca-certificates.crt'}
            elf=l.extractfile('xbox-download-proxy').read(20)
            assert elf[:4]==b'\x7fELF' and int.from_bytes(elf[18:20],'little')=={'amd64':62,'arm64':183}[arch]
for f in ('LICENSE','NOTICE','docs/ROUTEROS-FRESH.md'):shutil.copyfile(root/f,out/Path(f).name)
files=sorted(p for p in out.rglob('*') if p.is_file())
checks=out/'SHA256SUMS'
checks.write_text(''.join(digest(f.read_bytes())+'  '+str(f.relative_to(out))+'\n' for f in files))
with zipfile.ZipFile(out/'Xbox-Download-Proxy-offline.zip','x',zipfile.ZIP_DEFLATED) as z:
    for f in files+[checks]:z.write(f,f.relative_to(out))
