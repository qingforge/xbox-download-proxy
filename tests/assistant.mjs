// Run the generated offline page against a minimal DOM. No network or RouterOS access.
import fs from 'node:fs';
import vm from 'node:vm';
import assert from 'node:assert/strict';
const html = fs.readFileSync('dist/deploy.html','utf8');
const code=html.split("<script>")[1].split("</script>")[0];
assert(!code.includes('__BUILD__'));
assert(html.includes("https://github.com/skydevil88/XboxDownload"));
assert(html.includes("LicenseRef-MITNC-1.0"));
assert(!html.includes("__LICENSE__"));
assert(getTitle(html).includes("Xbox Download Proxy"));
function getTitle(page){return page.split("<title>")[1].split("</title>")[0]}
const ids=new Map();
function el(id){
 let o={id,children:[],add(){},setAttribute(){},append(child){ids.set(child.id,child)},replaceChildren(){this.children=[]}};
 ids.set(id,o);
 return o;
}
const get=id=>ids.get(id)??el(id);
get("modes").children=["docker","host","ssh","winbox"].map(el);
vm.runInNewContext(code,{document:{getElementById:get,createElement:()=>el('')},Option:class{}});
assert.match(get("code").value,/--offline/);
get('winbox').onclick();
for(const arch of ['arm64','amd64']){
 const field=get('field-arch');field.value=arch;field.oninput();
 let cmd=get("code").value;
 assert(cmd.includes(arch+'.tar'));
 assert.match(cmd,/image-id\]!="[a-f0-9]{64}"/);
 assert(!cmd.includes('undefined'));
 assert(!cmd.match(/\/ip |\/system reboot|\/routing |remove |start-on-boot=yes/));
 assert(cmd.indexOf('image-id')<cmd.indexOf('/container start'));
}
get('ssh').onclick();
assert.match(get("code").value,/--dist dist --apply/);
get("field-router").value="example; evil";get("field-router").oninput();
assert.equal(get("code").value,"");
assert(get('copy').disabled);
get("host").onclick();
assert.match(get("code").value,/--host/);
function change(name,value){const input=get("field-"+name);input.value=value;input.oninput()}
change("router","my-router");
for(const mode of ["docker","host","ssh","winbox"]){
 get(mode).onclick();
 change("dashboard","0");
 assert(!get("code").value.includes("DASHBOARD=1")&&!get("code").value.includes("--dashboard"));
 change("dashboard","1");
 assert(get("note").textContent.includes("/dashboard/"));
 if(mode==="docker"){assert(get("code").value.includes("--dashboard"));continue}
 for(const n of [0,1,2,3,4,8,0]){
  change("count",String(n));
  const cmd=get("code").value;
  assert(cmd&&!cmd.includes("undefined"));
  const list=Array.from({length:n},(_,i)=>"172.24.8."+(i+3)).join(",");
  if(n)assert(cmd.includes(list));
  if(mode==="ssh")assert.equal(cmd.includes("--sources "),n>0);
  if(mode==="winbox"){
   assert(cmd.includes("[:len $ips]!="+(n+1)));
   assert.equal(cmd.includes("XBOX_DOWNLOAD_PROXY_SOURCES"),n>0);
   assert(cmd.includes("XBOX_DOWNLOAD_PROXY_DASHBOARD"));
  }else assert(cmd.includes("--dashboard"));
 }
}
get("host").onclick();change("count","2");
change("source1",get("field-listen").value);
assert.equal(get("code").value,"");
console.log("Offline assistant checks passed");
for (const mode of ['ssh','winbox']){
 get(mode).onclick();change('count','0')
 change('dnsMode','conditional');change('network','192.168.50.0/24')
 assert.ok(get('code').value.includes('conditional'))
 assert.ok(get('code').value.includes('192.168.50.0/24'))
 assert.ok(!get('code').value.includes('/ip/'))
 change('network','0.0.0.0/0');assert.equal(get('code').value,'')
 change('network','192.168.50.1/32');change('dnsMode','standalone')
 assert.ok(get('code').value.includes('standalone'))
 change('dnsMode','benchmark');assert.ok(get('code').value.includes('benchmark'))
 change('mount','unsafe";');assert.equal(get('code').value,'')
 change('mount','xbox-state')
}
console.log('Offline DNS assistant checks passed')
