// Automated verification for the embedded dashboard.html web management platform.
// Ensures zero external resources, valid JS syntax, all 12 focused navigation views,
// primary multi-WAN tab, zero legacy duplicate node tables, and Light/Dark/System themes.
import fs from 'node:fs';
import vm from 'node:vm';
import assert from 'node:assert/strict';

const html = fs.readFileSync('dashboard.html', 'utf8');

// 1. Offline & attribution invariants
assert(html.includes('Xbox Download Proxy'), 'missing project title');
assert(html.includes('下载监测'), 'missing monitoring landmark');
assert(html.includes('https://github.com/skydevil88/XboxDownload'), 'missing reference attribution');
assert(html.includes('MIT + NO CLAUDE'), 'missing license attribution');
assert(!/<script[^>]+src=/i.test(html), 'external script forbidden');
assert(!/<link[^>]+href=["']https?:/i.test(html), 'external stylesheet/font forbidden');
assert(!/@import\s+url\(/i.test(html), 'external CSS import forbidden');

// 2. All 12 focused navigation views exist as buttons and sections
const requiredViews = [
  'domains', 'preference', 'lines', 'nodes', 'center', 'downloads',
  'system', 'service', 'platforms', 'backup', 'logs', 'about'
];
for (const view of requiredViews) {
  assert(html.includes(`data-view="${view}"`), `missing nav button for ${view}`);
  assert(html.includes(`data-pane="${view}"`), `missing content section for ${view}`);
}
// Multi-WAN ('lines') must be promoted into top-level primary navigation
const primaryNav = html.match(/<nav id="primary"[\s\S]*?<\/nav>/)?.[0] || '';
for (const topView of ['domains', 'preference', 'lines', 'nodes', 'center', 'downloads', 'system']) {
  assert(primaryNav.includes(`data-view="${topView}"`), `missing top-level nav button ${topView}`);
}

// Removed tools, legacy views, and duplicate legacy node tables must stay gone
assert.equal((html.match(/<section data-pane=/g) || []).length, requiredViews.length);
for (const view of ['files', 'store', 'devices', 'disks', 'overview', 'speedtest', 'dns', 'stats', 'update']) {
  assert(!html.includes('data-view="' + view + '"'), 'retired view button ' + view);
  assert(!html.includes('data-pane="' + view + '"'), 'retired view pane ' + view);
}
for (const retired of [
  '其他工具与设备', 'data-storetab', '/api/v1/devices', '/api/v1/ext/',
  '/api/v1/security/', '/api/v1/dns/compare', '/api/v1/dns/query', '/api/v1/dns/cache/flush',
  '/api/v1/platforms/export', '/api/v1/platforms/simulate', '/api/v1/platforms/preset',
  'btnStoreSearch', 'btnScanExtDir', 'btnCreateDeviceTask', 'pending_local_confirm',
  'UI_PHRASES', 'id="catalogPanel"', 'id="ipListBody"', 'id="nodeTableBody"'
]) {
  assert(!html.includes(retired), 'retired dashboard dependency ' + retired);
}
for (const [, id] of html.matchAll(/\$\("([^"]+)"\)/g)) {
  assert(html.includes('id="' + id + '"'), 'dangling control #' + id);
}

// Controls retained in the focused dashboard
for (const id of [
  'matrixHead', 'matrixBody', 'groupTabs', 'byRegion', 'byCarrier', 'byState', 'byHost', 'goPicked',
  'poolDiscover', 'poolReload', 'catalogExport', 'btnImportNodes', 'btnClearNodes',
  'pickApply', 'pickVerify', 'syncHours', 'dlSearch',
  'svcTogglePause', 'btnSaveLines', 'btnSavePlatforms', 'btnSaveSys', 'btnPreviewSys', 'btnExportCfg', 'btnResetDefault',
  'rosBridgeBadge', 'rosWansBody', 'rosIntentsBody', 'btnRosRefresh', 'btnRosRestartProxy', 'btnGenRosCli', 'btnCopyRosCli', 'rosCliOut'
]) {
  assert(html.includes(`id="${id}"`), `missing interactive control #${id}`);
}
// 3. All 3 themes exist
for (const theme of ['system', 'light', 'dark']) {
  assert(html.includes(`value="${theme}"`), `missing theme option ${theme}`);
}

// 4. Compile embedded JS and execute initial render cycle against a mock DOM
const scriptMatch = html.match(/<script>([\s\S]*?)<\/script>/);
assert(scriptMatch, 'missing inline script');
const jsSource = scriptMatch[1];
new vm.Script(jsSource, { filename: 'dashboard.html' });

const elements = new Map();
function makeEl(id = '') {
  const el = {
    id,
    value: '',
    checked: false,
    hidden: false,
    disabled: false,
    textContent: '',
    className: '',
    style: { setProperty() {} },
    dataset: {},
    options: [],
    children: [],
    classList: { toggle() {}, add() {}, remove() {} },
    setAttribute(k, v) { this[k] = v; },
    removeAttribute(k) { delete this[k]; },
    append(...kids) { this.children.push(...kids); },
    replaceChildren(...kids) { this.children = [...kids]; },
    add(opt) { this.options.push(opt); },
    querySelectorAll() { return []; },
    close() {}
  };
  if (id) elements.set(id, el);
  return el;
}

const storage = new Map();
const mockStorage = {
  getItem: k => storage.get(k) ?? null,
  setItem: (k, v) => storage.set(k, String(v)),
  removeItem: k => storage.delete(k)
};

const mockStatus = {
  Version: 'v1.1.0-test',
  ConfigVersion: 2,
  PolicyEpoch: 2,
  StaleDrops: 1,
  Uptime: 3720,
  Controls: true,
  Saving: true,
  Listener: '127.0.0.1:18080',
  Client: '127.0.0.1',
  Resolvers: ['223.5.5.5:53', '119.29.29.29:53'],
  Domains: ['assets1.xboxlive.cn', 'assets1.xboxlive.com'],
  Mappings: { 'assets1.xboxlive.com': 'assets1.xboxlive.cn' },
  Active: 1,
  Queued: 0,
  Handovers: 2,
  Primary: 'line-1',
  Preferred: '',
  Measuring: false,
  Resolving: false,
  TestWait: 0,
  LookupWait: 0,
  Memory: { heapAllocBytes: 420000, sysBytes: 19000000, goroutines: 4, warning: false, pressure: false },
  Settings: {
    Parallel: 8, Queue: 32, Interval: 90, Cooldown: 20,
    AutoTest: true, SlowRepair: true, Paused: false, Log: true,
    Resolver: '', Lines: { 'line-1': { Label: '中国电信', Enabled: true }, 'line-2': { Label: '中国联通', Enabled: true } },
    Original: {}
  },
  Lines: [
    { Name: 'line-1', Label: '中国电信', Source: '172.24.8.3', Enabled: true, Health: 'healthy', Speed: 320.5, Sent: 10485760, Active: 1, TTFBMs: 18, SuccessRate: 100, Attempts: 4, NodeFaults: 0, DomainFaults: 0, LineFaults: 0, EgressVerified: true },
    { Name: 'line-2', Label: '中国联通', Source: '172.24.8.4', Enabled: true, Health: 'degraded', Speed: 210.0, Sent: 2097152, Active: 0, TTFBMs: 25, SuccessRate: 80, Attempts: 5, NodeFaults: 1, DomainFaults: 1, LineFaults: 0, DomainCooldowns: 1, EgressVerified: true }
  ],
  Nodes: [{ wan: 'line-1', host: 'assets1.xboxlive.cn', ip: '23.45.67.89', speedMbps: 320.5, ttfbMs: 18, successes: 4, failures: 0, cooldown: 0 }],
  Audits: [{ seq: 1, at: Date.now(), actor: '127.0.0.1', role: 'admin', action: 'init', version: 2, policyEpoch: 2, summary: 'loaded' }],
  Records: []
};

let rendered = false;
const ctx = {
  console,
  Date, Math, Number, String, Boolean, Array, Object, Set, Map, JSON, RegExp, Error, Promise,
  Uint8Array, TextDecoder, URL, Blob,
  Option: class { constructor(t, v) { this.text = t; this.value = v; } },
  AbortController: class { constructor() { this.signal = {}; } abort() {} },
  AbortSignal: { timeout: () => ({}) },
  localStorage: mockStorage,
  sessionStorage: mockStorage,
  confirm: () => true,
  navigator: { clipboard: { writeText: async () => {} } },
  window: { open() {}, scrollTo() {} },
  history: { pushState() {} },
  location: { hash: '', host: '127.0.0.1:18080', hostname: '127.0.0.1', protocol: 'http:' },
  setTimeout: () => 1,
  clearTimeout: () => {},
  document: {
    documentElement: { dataset: {}, lang: 'zh-CN' },
    getElementById: id => elements.get(id) ?? makeEl(id),
    createElement: tag => makeEl(''),
    createDocumentFragment: () => makeEl(''),
    querySelector: () => makeEl(''),
    querySelectorAll: () => []
  },
  fetch: async (url) => {
    if (url === '/api/v1/capabilities') {
      return { ok: true, status: 200, text: async () => JSON.stringify({ role: 'admin', controls: true }) };
    }
    if (url === '/dashboard/status') {
      rendered = true;
      return { ok: true, status: 200, text: async () => JSON.stringify(mockStatus) };
    }
    return { ok: true, status: 200, text: async () => '{}' };
  }
};

vm.runInNewContext(jsSource, ctx);
await new Promise(r => setImmediate(r));
assert(rendered, 'dashboard initial poll did not render status');
assert.equal(elements.get('navLineCnt').textContent, '2');
assert.equal(elements.get('svcListen').textContent, '127.0.0.1:18080');
assert.equal(elements.get('connState').textContent, '已连接');
console.log('Dashboard UI automated checks passed (12 modules, 7 top-level tabs, 3 themes, mock render OK)');

const evaluate = code => vm.runInNewContext(code, ctx);
const ui = id => elements.get(id);

// 5. Primary selection & matrix workflow (apply -> verify -> hit)
const selectionCalls = [];
const pickWinner = { wan: 'line-1', ip: '1.1.1.1', speedMbps: 118, ok: true, verifiedSha256: true, ttfbMs: 10 };
const pick = {
  now: 1000, epoch: 2, lists: { Hours: 24 },
  hosts: { XboxCn1: ['assets1.xboxlive.cn'] },
  trial: { ID: 12, Epoch: 2, Applied: false, Verifying: false, Expires: 101000, Cells: [pickWinner], Winner: pickWinner, Total: 6, Done: 6, Lines: ['line-1', 'line-2'], IPs: ['1.1.1.1'] }
};
ctx.fetch = async (path, opts) => {
  const verb = path.split('/').pop();
  const payload = opts?.body && JSON.parse(opts.body);
  if (payload) selectionCalls.push([verb, payload]);
  if (verb === 'apply') pick.trial.Applied = true;
  if (verb === 'verify') { pick.trial.Applied = false; pick.trial.Hit = { Matched: true, IP: '1.1.1.1', Line: 'line-1', Mbps: 77 }; }
  const value = verb === 'pool'
    ? [{ ip: '1.1.1.1', province: '四川省', city: '成都', carrier: '电信', sources: ['地址库'] }, { ip: '8.8.8.8', province: '广东省', city: '广州', carrier: '移动', sources: ['地址库'] }]
    : verb === 'catalog' ? [] : pick;
  return { ok: true, status: 200, text: async () => JSON.stringify(value) };
};
evaluate('activeView="nodes";cachedRole="admin"');
await evaluate('loadCatalog()');
assert.equal(ui('pickBest').textContent, '中国电信 · 1.1.1.1');
assert.equal(ui('pickApply').disabled, false);
await ui('pickApply').onclick();
assert.equal(ui('pickVerify').disabled, false);
await ui('pickVerify').onclick();
assert.equal(ui('pickHit').textContent, '已命中');
assert.deepEqual(selectionCalls, [['apply', { ID: 12 }], ['verify', { ID: 12 }]]);
evaluate('downloadJSON = (name, rows) => { window.exported = rows; }');
ui('catalogExport').onclick();
assert.equal(ctx.window.exported.length, 2);
console.log('Node library matrix, export, apply and verified download checks passed');

// Replay a result for an independent host and confirm the new panels reset.
evaluate(`
  const demo = {ip:"8.8.8.8",wan:"line-1",speedMbps:90,ok:true};
  selectionState.cooling=[{Host:domain,IP:"1.1.1.1",Line:"line-1",Level:2,Reason:"http_status",Status:403,Until:selectionState.now+300000}];
  renderRank({Finalists:[{Initial:demo,Median:demo,Rounds:[demo,demo,demo]}]},
    {Matched:true,Verified:true,Mbps:80,TransferMbps:88,SetupMs:10,ElapsedMs:105});
`);
assert.equal(ui('podium').children.length,1);
assert.equal(ui('verificationStats').children.length,4);
assert.equal(ui('coolRows').children.length,1);
evaluate('selectionState.cooling=[];renderRank({},null)');
for (const id of ['runoff','verificationStats','coolPanel']) assert.equal(ui(id).hidden,true);
console.log('Domain ranking, timing and cooldown panels passed');

// 6. Download view works without requests to retired tools
const requestedViews = [];
ctx.fetch = async path => {
  requestedViews.push(path);
  return { ok: true, status: 200, text: async () => JSON.stringify({ active: [{ id: 2, startedAt: 10, line: 'line-1', state: 'active', sanitizedUrl: 'http://example.org/sample', delivered: 64 }], recent: [] }) };
};
for (const view of ['downloads', 'stats', 'files', 'store', 'devices', 'disks']) {
  await evaluate('loadViewData(' + JSON.stringify(view) + ')');
}
assert.deepEqual(requestedViews, ['/api/v1/downloads']);
assert.equal(ui('navTaskCnt').textContent, '1');
ui('dlSearch').value = 'sample';
ui('dlSearch').oninput();
assert.equal(ui('downloadsBody').children[0].children[0].children.length, 10);
console.log('Download list and search work without requests to removed tools');

// 7. RouterOS zero-credential multi-WAN telemetry, intent queueing and CLI generator checks
const rosCalls = [];
ctx.confirm = () => true;
ctx.fetch = async (path, opts) => {
  rosCalls.push([path, opts?.method || 'GET', opts?.body ? JSON.parse(opts.body) : null]);
  if (path === '/api/v1/routeros/status') {
    return {
      ok: true, status: 200,
      text: async () => JSON.stringify({
        enabled: true, peer: '172.24.8.1', online: true, staleSeconds: 2,
        telemetry: {
          identity: 'Chengdu-RB5009', version: '7.18.2', board: 'RB5009UG+S+',
          cpuLoad: 8, freeMemoryBytes: 536870912, totalMemoryBytes: 1073741824,
          containerStatus: 'running',
          wans: [
            { name: 'pppoe-ct', type: 'pppoe-out', running: true, disabled: false, sourceIp: '172.24.8.3', lineName: 'line-1', routingTable: 'to-ct', publicIp: '118.112.1.2', uptime: '2d5h', rxBps: 120000000, txBps: 15000000 },
            { name: 'pppoe-cu', type: 'pppoe-out', running: false, disabled: false, sourceIp: '172.24.8.4', lineName: 'line-2', routingTable: 'to-cu', publicIp: '', uptime: '', rxBps: 0, txBps: 0 }
          ]
        },
        pendingIntent: null,
        recentIntents: [{ id: 'ros-1', action: 'redial_wan', target: 'pppoe-cu', state: 'succeeded', resultMessage: 'redialed pppoe-cu', completedAt: Date.now() }]
      })
    };
  }
  if (path === '/api/v1/routeros/intent') {
    return { ok: true, status: 202, text: async () => JSON.stringify({ ok: true, intent: { id: 'ros-2', action: 'restart_proxy', state: 'pending' } }) };
  }
  if (path === '/api/v1/routeros/cli-plan') {
    return { ok: true, status: 200, text: async () => JSON.stringify({ script: '/interface/veth/set [find name="veth-xbox"] address=172.24.8.2/29' }) };
  }
  return { ok: true, status: 200, text: async () => '{}' };
};
evaluate('activeView="lines";cachedRole="admin";menu()');
assert.equal(ui('sidebar').hidden, true, 'lines must be a top-level view without settings sidebar');
await evaluate('loadViewData("lines")');
assert.equal(ui('rosBridgeBadge').textContent, '已连接');
assert(ui('rosHostSummary').textContent.includes('Chengdu-RB5009'));
assert.equal(ui('rosWansBody').children[0].children.length, 2);
assert.equal(ui('rosIntentsBody').children[0].children.length, 1);
assert.equal(ui('btnRosRestartProxy').disabled, false);
await ui('btnRosRestartProxy').onclick();
assert(rosCalls.some(([p, m, b]) => p === '/api/v1/routeros/intent' && m === 'POST' && b.action === 'restart_proxy'));
ctx.document.getElementById('rosCliVeth').value = 'veth-xbox';
ctx.document.getElementById('rosCliGateway').value = '172.24.8.1';
ctx.document.getElementById('rosCliListen').value = '172.24.8.2';
ctx.document.getElementById('rosCliContainer').value = 'xbox-proxy';
ctx.document.getElementById('rosCliLines').value = '172.24.8.3 pppoe-ct to-ct 中国电信';
await ui('btnGenRosCli').onclick();
assert(ui('rosCliOut').textContent.includes('/interface/veth/set'));
console.log('RouterOS multi-WAN telemetry, intent queue and CLI generator UI checks passed');

// The one-click installer provides the native console, not the separate WAN bridge.
ctx.document.documentElement.dataset.native='1';
let online=true,allowed=true,modern=false;
const nativeCalls=[];
ctx.fetch=async(path,opts)=>{
  nativeCalls.push(path);
  assert.equal(path,'/routeros/status');
  assert.equal(opts.method,'POST');
  assert.equal(opts.body,'{}');
  return {ok:allowed,status:allowed?200:403,text:async()=>JSON.stringify({
    Online:online, Last:Date.now(),Config:{WAN:'bound',Router:'192.168.1.1',Source:'172.24.8.3'},
    Metrics:{State:'running',Auto:'false',AppVersion:'v1.2.0',CPU:'1',Free:'524288',Rules:'0',
      WANs:modern?[{Name:'bound',Running:true,RxBps:2e6,TxBps:0},{Name:'secondary',Running:false}]:undefined}
  })};
};
await evaluate('loadViewData("lines")');
assert.equal(ui('legacyRouter').hidden,true);
assert.equal(ui('nativePanel').hidden,false);
assert.equal(ui('nativeBadge').textContent,'桥接在线');
assert.equal(ui('nativeLines').children[0].children[1].textContent,'未上报');
modern=true;
await ui('nativeRefresh').onclick();
assert.equal(ui('nativeLines').children.length,2);
assert.equal(ui('nativeLines').children[0].children[4].textContent,'172.24.8.3');
assert.equal(ui('nativeLines').children[1].children[4].textContent,'—');
online=false;
await ui('nativeRefresh').onclick();
assert.equal(ui('nativeBadge').textContent,'桥接离线');
assert.equal(ui('nativeLines').children.length,0);
allowed=false;
await ui('nativeRefresh').onclick();
assert.equal(ui('nativeBadge').textContent,'读取失败');
await evaluate('cachedRole="viewer";loadViewData("lines")');
assert.equal(ui('nativePanel').hidden,true);
assert.equal(nativeCalls.length,4);
assert(!html.includes('deploy/routeros-bridge.rsc'));
console.log('Native management, legacy agent, multiple interfaces, offline and permissions passed');
