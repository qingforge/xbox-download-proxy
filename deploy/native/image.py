"""Construct a single-architecture offline OCI archive with the pinned root bundle."""
import gzip, hashlib, io, json, pathlib, sys, tarfile
def sha(b): return hashlib.sha256(b).hexdigest()
def encode(v): return json.dumps(v,sort_keys=True,separators=(',',':')).encode()
def add(t,name,b,mode=0o644):
    f=tarfile.TarInfo(name)
    f.mode=mode
    f.size=len(b)
    if name=='state':
        f.type=tarfile.DIRTYPE
        f.uid=f.gid=65534
    t.addfile(f,io.BytesIO(b))
def pack(binary,certs,out,runtime,arch,installer=None):
    layer=io.BytesIO()
    with tarfile.open(mode='w',fileobj=layer) as tar:
        add(tar,'xbox-download-proxy',pathlib.Path(binary).read_bytes(),0o555)
        add(tar,'etc/ssl/certs/ca-certificates.crt',certs)
        for n in ['LICENSE','NOTICE']:add(tar,n,pathlib.Path(n).read_bytes())
        add(tar,'state',b'',0o755)
    data=layer.getvalue()
    fields={'architecture':arch,'os':'linux','config':runtime,'rootfs':{'type':'layers','diff_ids':['sha256:'+sha(data)]},'history':[{'created_by':'offline native build'}]}
    with tarfile.open(out,'w') as tar:
        if installer is not None:add(tar,'install.rsc',installer)
        def blob(kind,b):
            add(tar,'blobs/sha256/'+sha(b),b)
            return {'mediaType':'application/vnd.oci.image.'+kind,'size':len(b),'digest':'sha256:'+sha(b)}
        c=blob('config.v1+json',encode(fields))
        layer=blob('layer.v1.tar+gzip',gzip.compress(data,mtime=0))
        desc=blob('manifest.v1+json',encode({'schemaVersion':2,'mediaType':'application/vnd.oci.image.manifest.v1+json','config':c,'layers':[layer]}))
        desc.update(platform={'architecture':arch,'os':'linux'},annotations={'org.opencontainers.image.ref.name':'xbox-download-proxy:native'})
        add(tar,'index.json',encode({'schemaVersion':2,'manifests':[desc]}))
        add(tar,'oci-layout',encode({'imageLayoutVersion':'1.0.0'}))
        add(tar,'manifest.json',encode([{'Config':'blobs/sha256/'+c['digest'][7:],'RepoTags':['xbox-download-proxy:native'],'Layers':['blobs/sha256/'+layer['digest'][7:]]}]))
    return c['digest'][7:]
