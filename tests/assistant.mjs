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
get("field-telecom").value=get("field-listen").value;get("field-telecom").oninput();
assert.equal(get("code").value,"");
console.log("Offline assistant checks passed");
