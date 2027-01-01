import { chromium } from 'playwright-core'
import assert from 'node:assert/strict'
import {spawn,execFileSync} from 'node:child_process'
import fs from 'node:fs'
import {randomBytes} from 'node:crypto'
import os from 'node:os'
import path from 'node:path'
const tmp=fs.mkdtempSync(path.join(os.tmpdir(),"xbox-ui-"))
const token=randomBytes(32).toString('hex'),origin='https://127.0.0.1:29881'
// Run from project root with playwright-core and Chromium installed.
// Build a synthetic catalog through a Go overlay. Never modify the real snapshot.
const binary=path.join(tmp,'proxy')
const catalog=path.join(tmp,'node_catalog.json')
const groups=['XboxCn1','XboxCn2','Akamai','AkamaiV2','XboxApp','Ps'].map((key,i)=>({
 key,sha256:'ab'.repeat(32),entries:[1,2,3,4].map(j=>({ip:'8.8.'+i+'.'+j,country:'中国',province:['四川省','四川省','重庆市','广东省'][j-1],city:['成都','南充','重庆','广州'][j-1],carrier:j===1?'电信':'移动'}))
}))
fs.writeFileSync(catalog,JSON.stringify(groups))
const overlay=path.join(tmp,'overlay.json')
fs.writeFileSync(overlay,JSON.stringify({Replace:{[path.resolve('node_catalog.json')]:catalog}}))
execFileSync('go',['build','-overlay',overlay,'-o',binary,'.'])
const service=spawn(binary,[],{cwd:tmp,stdio:'inherit',env:{
 XBOX_DOWNLOAD_PROXY_LISTEN:'127.0.0.1:29880',XBOX_DOWNLOAD_PROXY_CLIENT:'127.0.0.1',
 XBOX_DOWNLOAD_PROXY_MGMT_TLS_LISTEN:'127.0.0.1:29881',XBOX_DOWNLOAD_PROXY_MGMT_ONLY_TLS:'1',
 XBOX_DOWNLOAD_PROXY_STATE:tmp,XBOX_DOWNLOAD_PROXY_DASHBOARD:'control',
 XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN:token,XBOX_DOWNLOAD_PROXY_VIEWER_TOKEN:'viewer-test'
}})
let browser
try{
 browser=await chromium.launch({executablePath:process.env.TEST_CHROME})
 const p=await browser.newPage({ignoreHTTPSErrors:true,viewport:{width:1487,height:1058}})
 const err=[],posts=[]
 p.setDefaultTimeout(4500)
 p.on('pageerror',e=>{console.log(e.message,e.stack?.split('\n')[1]);err.push(e.message)})
 await p.route('**/*',async route=>{
  const r=route.request(),url=new URL(r.url())
  if(url.origin!==origin){err.push('nonlocal');return route.abort()}
  if(r.method()==='POST'){
   posts.push(url.pathname)
   if(!['/api/v1/dns/preference','/api/v1/selection/profile','/api/v1/selection/plan-all','/api/v1/config/preview','/api/v1/config/apply'].includes(url.pathname)){err.push('blocked '+url.pathname);return route.abort()}
  }
  return route.continue()
 })
 const nav=v=>p.click('#primary [data-view="'+v+'"]')
 const snap=async name=>{
  await p.waitForTimeout(180)
  const size=await p.evaluate(()=>[document.documentElement.scrollWidth,innerWidth,document.documentElement.scrollHeight,document.querySelectorAll('main > section[data-pane]').length])
  console.log(name,...size);if(size[0]>size[1]+1||size[3]!==12)err.push('layout '+name)
  if(process.env.CAPTURE)await p.screenshot({path:process.env.CAPTURE+'/'+name+'.png',fullPage:true})
 }
 let ready=false
 for(let i=0;i<100;i++){
  assert.equal(service.exitCode,null)
  try{if((await fetch('http://127.0.0.1:29880/healthz')).ok){ready=true;break}}catch{}
  await new Promise(resolve=>setTimeout(resolve,100))
 }
 assert.ok(ready,'local service startup timeout')
 assert.equal((await fetch('http://127.0.0.1:29880/dashboard/')).status,403)
 await p.goto(origin+'/dashboard/')
 const login=async v=>{await p.fill('#authTokenInp',v);await p.click('#btnSaveToken')}
 await p.waitForSelector('#btnSaveToken:enabled');await snap('06')
 await login('wrong');await p.waitForSelector('#loginMessage:text("无效")')
 await login(token);await p.waitForSelector('#hostRows button')
 await snap('01');assert.equal(await p.locator('#hostRows button').count(),22)
 await nav("preference");await p.waitForSelector("#dnsModes input:checked")
 const setMode=async mode=>{
  await p.check('#dnsModes input[value="'+mode+'"]')
  await Promise.all([p.waitForResponse(r=>r.url().endsWith('/dns/preference')&&r.request().method()==='POST'&&r.ok()),p.click("#dnsSave")])
  await p.waitForSelector('#dnsSave:disabled')
  await p.reload();await p.waitForSelector('#dnsModes input[value="'+mode+'"]:checked')
 }
 await p.selectOption("#dnsPeriod","30");await p.check('#dnsMeasure')
 await setMode('conditional');assert.equal(await p.inputValue("#dnsPeriod"),"30")
 assert.ok(await p.isChecked('#dnsMeasure'));assert.match(await p.textContent('#dnsEstimate'),/36 MiB/)
 await p.click('#crossGlobal')
 assert.equal(await p.locator('#dnsRows input:checked').count(),12)
 assert.match(await p.innerText('#crossSummary'),/8 个域名/)
 assert.equal(await p.inputValue('[data-host="dlassets.xboxlive.com"]'),'XboxCn2')
 await p.selectOption('[data-host="d1.xboxlive.cn"]','Akamai,AkamaiV2')
 const saveDNS=async()=>{
  await Promise.all([p.waitForResponse(r=>r.url().endsWith('/dns/preference')&&r.request().method()==='POST'&&r.ok()),p.click('#dnsSave')])
  await p.waitForSelector('#dnsSave:disabled')
  await p.reload();await p.waitForSelector('#dnsModes input[value="conditional"]:checked')
 }
 await saveDNS()
 assert.equal(await p.inputValue('[data-host="d1.xboxlive.cn"]'),'Akamai,AkamaiV2')
 await snap('cross')
 await p.click('#crossClear')
 await p.evaluate(()=>{for(const b of document.querySelectorAll('#dnsRows input:checked'))if(b.value.endsWith('.com'))b.click()})
 await saveDNS()
 const beforePlan=posts.length
 await p.click('#dnsPlan')
 assert.equal(await p.locator('#planChoices input').count(),22)
 assert.equal(await p.locator('#planChoices input:disabled').count(),5)
 assert.equal(await p.locator('#planChoices input:checked').count(),4)
 await p.selectOption('#planKind','install')
 assert.equal(await p.inputValue('#planCode'),'') // real test server is loopback-only
 await p.click('#planClose')
 // Render a private deployment snapshot entirely inside the local browser.
 await p.evaluate(()=>openForwardPlan({...dnsSnapshot,Local:false,Bind:"10.9.8.2:1053",Listen:"10.9.8.2:1053",Networks:["10.9.8.1/32"]},dnsSnapshot.File.Policy.Domains))
 await p.selectOption('#planKind','install')
 const cmd=await p.inputValue('#planCode')
 assert.equal(cmd.match(/type=FWD /g).length,4)
 assert.equal(cmd.match(/chain=output /g).length,2)
 assert.ok(cmd.split('\n').filter(v=>v.includes('/add ')).every(v=>v.includes('disabled=yes')))
 assert.ok(!cmd.includes(token))
 await snap('command-preview')
 await p.selectOption('#planKind','activate')
 await p.fill('#planSource','10.9.8.4')
 assert.ok(await p.isDisabled('#planCopy'))
 await p.fill('#planSource','10.9.8.1')
 assert.match(await p.inputValue('#planCode'),/server-port=1053/)
 await p.evaluate(()=>{
  const snapshot={...dnsSnapshot,Local:false,Bind:"10.9.8.2:1053",Listen:"10.9.8.2:1053",Networks:["10.9.8.1/32"]}
  const selected=snapshot.File.Policy.Domains
  const empty={...snapshot,File:{Policy:{...snapshot.File.Policy,Domains:null}}}
  if(forwardingText(empty,selected,'activate','10.9.8.1').text)throw Error('empty policy')
  if(!forwardingText(empty,[],'inventory','').text)throw Error('missing inventory')
  if(forwardingText({...snapshot,Listen:""},selected,'activate','10.9.8.1').text)throw Error('listener unavailable')
  const install=forwardingText(snapshot,selected,'install','').text
  const tag=install.match(/disabled=yes comment="([^"]+)"/)[1]
  if(!forwardingText(snapshot,selected.slice().reverse(),'rollback','').text.includes(tag+'"'))throw Error('rollback tag changed')
  if(forwardingText(snapshot,selected.slice(1),'rollback','').text.includes(tag+'"'))throw Error('rollback tag collision')
 })
 await p.click('#planClear')
 await p.selectOption('#planKind','audit')
 const audit=await p.inputValue('#planCode')
 assert.doesNotMatch(audit,/proplist=\.id/)

 assert.equal(audit.match(/\/print without-paging/g).length,3)
 assert.doesNotMatch(audit,/\/(remove|set|enable|disable|add)/)
 await p.selectOption('#planKind','cleanup')
 const cleanup=await p.inputValue('#planCode')
 assert.equal(cleanup.match(/\/remove \$rule/g).length,3)
 assert.doesNotMatch(cleanup,/\/filter|\/container|\/ip\/dns\/set|\/flush/)
 for(const line of audit.trim().split('\n')){
  assert.ok(cleanup.includes('where '+line.split(' where ')[1]+'] do='))
 }
 const pattern=new RegExp(cleanup.match(/comment~"([^"]+)"/)[1].replace('\\$','$'))
 const tag=cmd.match(/disabled=yes comment="([^"]+)"/)[1]
 assert.ok(pattern.test(tag))
 for(const foreign of [tag+'-copy',tag.replace('-1053-','-1054-'),tag.replace('10.9.8.2','10.9.8.3'),'other-'+tag])assert.ok(!pattern.test(foreign))
 await p.selectOption('#planKind','activate')
 await p.selectOption('#planGroup','XboxApp')
 assert.ok(await p.isDisabled('#planAllVisible'))
 await p.selectOption('#planGroup','AkamaiV2')
 await p.click('#planAllVisible')
 assert.equal(await p.locator('#planChoices input:checked').count(),8)
 assert.ok(await p.isDisabled('#planCopy'))
 await p.selectOption('#planGroup','')
 await p.click('#planAllVisible')
 await p.selectOption('#planKind','install')
 assert.equal((await p.inputValue('#planCode')).match(/type=FWD /g).length,17)
 await p.selectOption('#planKind','inventory')
 assert.equal((await p.inputValue('#planCode')).trim().split('\n').length,23)
 const [download]=await Promise.all([p.waitForEvent('download'),p.click('#planDownload')])
 assert.equal(fs.readFileSync(await download.path(),'utf8'),await p.inputValue('#planCode'))
 await p.fill('#planSearch','assets1.xboxlive.cn')
 assert.equal(await p.locator('#planChoices label:visible').count(),1)
 await p.click('#planSaved')
 await p.selectOption('#planKind','rollback')
 assert.match(await p.inputValue('#planCode'),/scheduler\/remove/)
 await p.selectOption('#planKind','mac')
 assert.equal((await p.inputValue('#planCode')).match(/dig @10\.9\.8\.2 -p 1053/g).length,8)
 await p.selectOption('#planKind','check')
 assert.equal((await p.inputValue('#planCode')).match(/server-port=1053/g).length,4)
 await p.setViewportSize({width:390,height:844})
 await p.selectOption('#planKind','install')
 await snap('command-mobile')
 assert.ok(await p.locator('#forwardPlan').evaluate(d=>d.scrollWidth<=d.clientWidth+1))
 await p.setViewportSize({width:1487,height:1058})
 await p.click('#planClose')
 assert.equal(posts.length,beforePlan)
 assert.ok(await p.isDisabled('#dnsSave'))
 await setMode("benchmark");assert.ok(await p.isDisabled('#dnsLine'))
 assert.match(await p.textContent('#dnsBanner'),/无监听/)
 await setMode('standalone');assert.ok(await p.isEnabled('#dnsLine'))
 assert.equal(await p.locator('#dnsClients').count(),0)
 await snap("dns")
 await nav("nodes");await p.waitForSelector("#matrixBody input:enabled")
 await p.selectOption('#byRegion',{index:1});await p.selectOption('#byCarrier',{index:1});await p.selectOption('#byRegion','');await p.selectOption('#byCarrier','')
 for(let n=0;n<3;n++)await p.locator('#matrixBody input:enabled').nth(n).check()
 await snap('02')
 await p.click('#goPicked');await p.waitForSelector('#startJob:enabled')
 assert.equal(await p.locator('#outlets input:checked').count(),1)
 assert.equal(await p.textContent('#volume'),'13 MiB')
 await p.click('#scope button:first-child');await p.waitForSelector('#startJob:enabled');await snap('03')
 console.log('all',await p.textContent('#volume'));assert.equal(await p.textContent('#volume'),'254 MiB')
 await p.click('#batchFilters')
 await p.click('#cityMode')
 await p.fill('#regionQuery','成都市')
 await p.locator('#regionList input:enabled').first().check()
 await p.locator('#carrierList label').filter({hasText:'电信'}).locator('input').check()
 await snap('batch-dialog')
 await p.click('#regionApply')
 await p.waitForSelector('#startJob:enabled')
 assert.equal(await p.locator('[data-carrier].picked').count(),6)
 assert.equal(await p.locator('[data-region].picked').count(),6)
 const initial=await p.textContent('#volume')
 assert.equal(initial,'101 MiB');console.log('filtered',initial,await p.innerText('#explain'))
 await snap('filtered')
 await p.reload();await p.waitForSelector('#startJob:enabled')
 assert.equal(await p.textContent('#volume'),initial)
 await p.click('#saveProfile')
 await p.waitForSelector('#profileState:text("已保存")')
 await p.evaluate(()=>sessionStorage.removeItem("xdp_sweep_draft_v1"))
 await p.reload();await p.waitForSelector('#startJob:enabled')
 assert.equal(await p.textContent('#volume'),initial)
 await snap('saved')
 await p.click('#resetRegions');await p.waitForSelector('#startJob:enabled')
 await p.click('#restoreProfile');await p.waitForSelector('#startJob:enabled')
 assert.equal(await p.textContent('#volume'),initial)
 await p.setViewportSize({width:390,height:844})
 await snap('saved-mobile')
 await p.click('#batchFilters');await snap('dialog-mobile');await p.keyboard.press('Escape')
 await p.setViewportSize({width:1487,height:1058})
 await p.click('#resetRegions');await p.waitForSelector('#startJob:enabled')

 await p.click('[data-region="XboxCn1"]')
 await p.fill('#regionQuery','四川')
 await p.locator('#regionList input').check()
 await p.click('#regionApply');await p.waitForSelector('#startJob:enabled')
 assert.equal(await p.textContent('#volume'),'234 MiB')
 assert.equal(await p.locator('#scope button.on').textContent(),'按组测试')
 await p.click('[data-region="XboxCn2"]')
 await p.fill('#regionQuery','重庆')
 await p.click('#regionSelect');await p.click('#regionApply')
 await p.waitForSelector('#startJob:enabled')
 assert.equal(await p.textContent('#volume'),'216 MiB')
 await p.click('[data-region="XboxCn1"]')
 await p.fill('#regionQuery','没有此地区')
 assert.ok(await p.locator('#regionList').getByText('没有找到匹配地区').isVisible())
 await p.keyboard.press('Escape')
 await p.waitForSelector('#regionDialog',{state:'hidden'})
 await p.locator('#testGroups input').first().uncheck()
 await p.waitForSelector('#startJob:enabled')
 assert.equal(await p.textContent('#volume'),'183 MiB')
 await p.locator('#testGroups input').first().check()
 await p.waitForSelector('#startJob:enabled')
 assert.equal(await p.textContent('#volume'),'216 MiB')
 await nav('downloads');await p.goBack()
 await p.waitForSelector('#startJob:enabled');assert.equal(await p.textContent('#volume'),'216 MiB')
 await p.click('#resetRegions');await p.waitForSelector('#startJob:enabled')
 assert.equal(await p.textContent('#volume'),'254 MiB')
 await p.click('#scope button:nth-child(2)');await p.locator('#testGroups input').last().uncheck();await p.waitForSelector('#startJob:enabled')
 await nav('downloads');await p.waitForSelector('#downloadsBody tr');await p.waitForTimeout(2300);await snap('04')
 await nav('system');await snap('05')
 const q=await p.inputValue("#sysQueue"),value=q==='7'?'8':'7'
 await p.fill('#sysQueue',value);await p.waitForTimeout(2300);assert.equal(await p.inputValue('#sysQueue'),value);await p.click('#btnPreviewSys');await p.waitForSelector('#diffPreviewCard')
 await p.click('#btnConfirmApplyDraft');await p.waitForSelector('#notice:text("已保存")')
 await p.reload();await p.waitForSelector('#btnExportCfg');assert.ok(p.url().endsWith('#backup'));await nav('system');assert.equal(await p.inputValue('#sysQueue'),value)
 await p.click('#account summary');await p.selectOption('#themeSel','dark');await p.click('#account summary')
 for(const v of ['domains','preference','nodes','center','downloads','system']){await nav(v);await snap('dark-'+v)}
 await p.setViewportSize({width:390,height:844})
 for(const v of ['domains','preference','nodes','center','downloads','system']){await nav(v);await snap('mobile-'+v)}
 await p.click('#btnClearToken');await p.waitForSelector('#btnSaveToken:enabled');await snap('mobile-login')
 assert.equal(await p.evaluate(()=>sessionStorage.getItem("xdp_token")),null)
 await login('viewer-test');await p.waitForSelector('#sysQueue');await nav("system");assert.ok(await p.isDisabled("#btnSaveSys"))
 await nav("center");assert.ok(await p.isDisabled("#startJob"))
 await nav("system")
 await p.click('#btnClearToken');await p.waitForSelector('#btnSaveToken:enabled')
 await login(token);await p.waitForSelector('#sysQueue')
 await p.setViewportSize({width:1487,height:1058})
 // Local admin session, embedded pages and simulated RouterOS receipts.
 const consolePage=fs.readFileSync('internal/rosconsole/index.html','utf8')
 const nativePage=fs.readFileSync('dashboard.html','utf8').replace('data-native="0"','data-native="1"')
 const bridge={
  Online:true,Last:Date.now(),Domains:['assets1.xboxlive.cn'],Events:[],
  Config:{Router:'172.29.253.1',Proxy:'172.29.253.2',Client:'192.168.1.2',WAN:'wan-one',Source:'172.29.253.3',Container:'xbox-proxy',Interface:'veth-xbox'},
  Metrics:{Version:'7.25.2',State:'running',AppVersion:'v1.2.1',Auto:'false',CPU:'3',Free:'524288000',Memory:'5242880',Rules:'0',Test:'0',Firewall:'0',Uptime:'3d2h',
    WANs:[{Name:'wan-one',Address:'192.0.2.1',Running:true,RxBps:20e6,TxBps:1e6},{Name:'wan-two',Running:false}]}
 }
 const plans=[]
 await p.route(origin+'/dashboard/',route=>route.fulfill({contentType:'text/html',body:nativePage}))
 await p.route(origin+'/routeros/**',route=>{
  const req=route.request(),path=new URL(req.url()).pathname
  if(path==='/routeros/')return route.fulfill({contentType:'text/html',body:consolePage})
  if(req.method()!=='POST'||req.headers().authorization!=='Bearer '+token) return route.fulfill({status:403})
  if(path==='/routeros/status')return route.fulfill({json:bridge})
  if(path==='/routeros/plan'){
   const q=req.postDataJSON()
   plans.push(q)
   bridge.Job={ID:'job'+plans.length,Action:q.Action,Preview:!q.Confirm,Count:1,Expires:Date.now()+30000,State:q.Confirm?'succeeded':'ready'}
   return route.fulfill({json:bridge.Job})
  }
  err.push('unexpected native '+path);return route.abort()
 })
 await p.goto('about:blank')
 await p.goto(origin+'/dashboard/#lines')
 await p.waitForSelector('#nativeBadge:text("桥接在线")')
 await snap('native-desktop')
 assert.ok(await p.isHidden('#legacyRouter'))
 assert.equal(await p.locator('#nativeLines tr').count(),2)
 await p.setViewportSize({width:390,height:844});await snap('native-mobile')
 await p.click('#nativePanel a[href="/routeros/#networkControl"]')
 await p.waitForSelector('#macBtn:enabled')
 assert.ok(await p.isHidden('#login'))
 assert.equal(plans.length,0)
 await p.click('#macBtn')
 await p.waitForSelector('#confirm:enabled')
 assert.equal(plans[0].Confirm,'')
 assert.equal(plans[0].Action,'pause-test')
 p.once('dialog',dialog=>dialog.accept())
 await p.click('#confirm')
 await p.waitForSelector('#stage:text("路由器已确认")')
 assert.equal(plans[1].Confirm,'job1')
 bridge.Online=false
 await p.waitForSelector('#online:text("桥接离线")')
 assert.ok(await p.isDisabled('#bootBtn'))
 assert.ok(await p.isDisabled('#macBtn'))
 await p.click('#proxy')
 await p.waitForSelector('#nativeBadge:text("桥接离线")')
 await p.click('#nativeNav')
 await p.waitForSelector('#online:text("桥接离线")')
 assert.equal(plans.length,2)
 assert.ok(!posts.some(x=>x.startsWith('/api/v1/routeros/')))
 console.log('native navigation, session, preview, confirmation and offline lock passed')
 assert.deepEqual(err,[])
 console.log('browser passed',posts.length)
}finally{
 service.kill();if(browser)await browser.close()
 fs.rmSync(tmp,{recursive:true,force:true})
}
