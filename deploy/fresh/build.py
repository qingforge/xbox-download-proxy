"""Create standalone Linux images and a RouterOS installer from a clean checkout."""
import hashlib, json, os, pathlib, re, subprocess, sys, tempfile, zipfile
from pathlib import Path
root=Path(__file__).resolve().parents[2]
here=root/'deploy/fresh'
sys.path.insert(0,str(root/'deploy/native'))
from agent import source
from image import pack
arch=sys.argv[1]
if arch not in ('amd64','arm64'):raise ValueError('architecture')
out=Path(sys.argv[2]).resolve()
out.mkdir(parents=True,exist_ok=True)
certs=Path(sys.argv[3]).read_bytes()
if hashlib.sha256(certs).hexdigest() not in ('a386d6cea5dc81a00217d48873a56c843511e05c60c203465aab85df34565bd5','e356a5219f234da64b8589947e3a6f1ed9fc0906358c8d354d804bf3c0ff2f12'):
    raise ValueError('unrecognized public roots')
version=(root/'VERSION').read_text().strip()
if not re.fullmatch('v[0-9]+[.][0-9]+[.][0-9]+', version): raise ValueError('stable release required')
runtime=dict(User='65534:65534',Entrypoint=['/xbox-download-proxy'],WorkingDir='/',Labels={'org.opencontainers.image.source':'https://github.com/qingforge/xbox-download-proxy','org.opencontainers.image.version':version})
os.chdir(root)
agent,hosts=source()
agent=agent.replace('policy=read,write,test','policy=read,write,test,ftp')
agent=agent.replace('chain=X3D','chain=XboxOut')
agent=agent.replace('    :local serverIP','''    :local userIP [:toip [/container/envs/get [find where list="xbox-proxy" and key="XBOX_DOWNLOAD_PROXY_CLIENT"] value]]
    :local lineIf [/container/envs/get [find where list="xbox-proxy" and key="XBOX_DOWNLOAD_PROXY_NATIVE_WAN"] value]
    :local serverIP''').replace('out-interface="@WAN@"','out-interface=$lineIf')
agent=agent.replace('chain=forward','chain=XboxIn')
agent=agent.replace(' and image-id="@IMAGE@"','')
agent=agent.replace('    :local state "mismatch"','''    :local ident [:tostr [/container/get $cid image-id]]
    :local label [:tostr [/container/get $cid comment]]
    :local appVersion [:pick $label 13 ([:len $label]-65)]
    :if ($label!=("xbox-managed-" . $appVersion . "-" . $ident) || [:tostr [/container/get $cid envlists]]!="xbox-proxy" || [:tostr [/container/get $cid mountlists]]!="xbox-proxy") do={:return 0}
    :local lastChange ""
    :if ([:len [/file/find where name="xbox-state/upgrade-status.txt"]]=1) do={:set lastChange [/file/get [find where name="xbox-state/upgrade-status.txt"] contents]}
    :local state "mismatch"''')
agent=agent.replace(':local stats {',':local stats {"Upgrade"=$lastChange;"AppVersion"=$appVersion;')
agent=agent.replace('    :local body {"Endpoint"',(here/'links.inc').read_text()+'    :local body {"Endpoint"',1)
agent=agent.replace('        :if ($op="install" ||', (here/'upgrade.inc').read_text().replace('@VERIFY@',(here/'check.inc').read_text())+'        :if ($op="install" ||',1).replace('        :set success true','        }\n        :set success true',1)
def render(template,values):
    text=template.read_text()
    for k,v in values.items():text=text.replace('@'+k+'@',v)
    if '@' in text or 'check-certificate=no' in text:raise ValueError('invalid template')
    return text.encode()
with tempfile.TemporaryDirectory() as tmp:
    bin=Path(tmp)/'xbox'
    subprocess.run(['go','build','-trimpath','-buildvcs=false','-ldflags=-s -w -X main.buildVersion='+version,'-o',bin,'.'],env={**os.environ,'CGO_ENABLED':'0','GOOS':'linux','GOARCH':arch},check=True)
    tar=out/'xbox.tar'
    reserve=49152
    image=pack(bin,certs,tar,runtime,arch,b' '*reserve)
    values=dict(AGENT=agent,HOSTS=hosts,IMAGE=image,MARK="stable1",VERSION=version,IP='172.29.253.2',VETH='veth-xbox',CLIENT='$userIP',SOURCE='172.29.253.3',CONTAINER='xbox-proxy',SIZE=str(tar.stat().st_size),ARCH='x86_64' if arch=='amd64' else arch)
    boot=(root/'deploy/native/install.rsc.in').read_text()
    values=dict(BOOT=boot,REMOVE=(here/'remove.inc').read_text(),**values)
    install=render(here/'install.rsc.in',values)
    if len(install)>reserve:raise ValueError('installer too large')
    (out/'install.rsc').write_bytes(install)
    (out/'uninstall.rsc').write_bytes(render(here/'uninstall.rsc.in',values))
    if pack(bin,certs,tar,runtime,arch,install.ljust(reserve,b'\n'))!=image or tar.stat().st_size!=int(values['SIZE']):raise ValueError('image changed')
    print(arch,image,tar.stat().st_size,len(install))
