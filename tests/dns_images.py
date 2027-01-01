"""Exercise the two local images with synthetic DNS state and no external network."""
import json
import os
import secrets
from pathlib import Path
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]
# Build a tiny static client for the container's loopback network namespace.
CLIENT = r'''package main
import("fmt";"net";"io";"os";"time")
func main(){
 for _, network:=range []string{"udp4","tcp4"}{
  conn,e:=net.DialTimeout(network,"127.0.0.1:11053",time.Second)
  if os.Args[1]=="benchmark" && e!=nil {continue}
  if e!=nil{panic(e)}
  conn.SetDeadline(time.Now().Add(2*time.Second))
  b:=[]byte("\x01\x02\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07assets1\x08xboxlive\x02cn\x00\x00\x01\x00\x01")
  tcp:=network=="tcp4"
  if tcp{b=append([]byte{0,byte(len(b))},b...)}
  if _,e=conn.Write(b);e!=nil{panic(e)}
  var out [512]byte
  n:=0
  if tcp{
   _,e=io.ReadFull(conn,out[:2]);if e==nil{n,e=io.ReadFull(conn,out[:int(out[1])])}
  }else{n,e=conn.Read(out[:])}
  conn.Close()
  if os.Args[1]=="benchmark"{
   if tcp||e==nil{panic("unexpected listener")}
   continue
  }
  if e!=nil||n<16||out[7]!=1||net.IP(out[n-4:n]).String()!="8.8.8.8"{panic(fmt.Sprint(network,e,n))}
 }
}
'''


def docker(*args):
    return subprocess.check_output(["docker", *args], timeout=35, text=True).strip()


def test_images():
    ver = (ROOT / "VERSION").read_text().strip()
    with tempfile.TemporaryDirectory() as tmp:
        main = Path(tmp) / "client.go"
        main.write_text(CLIENT)
        for arch in ("arm64", "amd64"):
            binary = Path(tmp) / ("client-" + arch)
            subprocess.run(["go", "build", "-o", binary, main], check=True, env=dict(
                os.environ, GOOS="linux", GOARCH=arch, CGO_ENABLED="0", GOPROXY="off"))
            for mode in ("benchmark", "standalone", "conditional"):
                state = Path(tmp) / (arch + "-" + mode)
                state.mkdir()
                state.chmod(0o777)
                h = "assets1.xboxlive.cn"
                now = int(time.time()*1000)
                f = dict(Policy=dict(Mode=mode, Line="direct", Enabled=True, Minutes=15, Revision=1,
                                     Domains=[h]), Source="0.0.0.0", Choices={h: dict(
                                         Checked=now, Until=now+1020000, Healthy=[dict(IP="8.8.8.8", Millis=10)])})
                (state / "dns-preference.json").write_text(json.dumps(f))
                (state / "dns-preference.json").chmod(0o644)
                cid = docker("run", "--pull=never", "--network=none", "--read-only", "--cap-drop=ALL",
                             "--security-opt=no-new-privileges", "--memory=256m", "--platform=linux/"+arch,
                             "-v", f"{state}:/state", "-v", f"{binary}:/probe:ro",
                             "-e", "XBOX_DOWNLOAD_PROXY_LISTEN=127.0.0.1:18080",
                             "-e", "XBOX_DOWNLOAD_PROXY_CLIENT=127.0.0.1",
                             "-e", "XBOX_DOWNLOAD_PROXY_DNS_LISTEN=127.0.0.1:11053",
                             "-e", "XBOX_DOWNLOAD_PROXY_DNS_MODE="+mode,
                             "-e", "XBOX_DOWNLOAD_PROXY_PERSIST=1",
                             "-e", "XBOX_DOWNLOAD_PROXY_DASHBOARD=control",
                             "-e", "XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN="+secrets.token_hex(24),
                             "-e", "XBOX_DOWNLOAD_PROXY_MGMT_ONLY_TLS=1",
                             "-e", "XBOX_DOWNLOAD_PROXY_MGMT_TLS_LISTEN=127.0.0.1:18443",
                             "-d", f"xbox-download-proxy:{ver}-{arch}")
                try:
                    time.sleep(1)
                    docker("exec", cid, "/xbox-download-proxy", "-check")
                    docker("exec", cid, "/probe", mode)
                    print(arch, mode, "PASS", flush=True)
                except Exception:
                    print(docker("logs", cid))
                    raise
                finally:
                    docker("rm", "-f", cid)


if __name__ == "__main__":
    test_images()
