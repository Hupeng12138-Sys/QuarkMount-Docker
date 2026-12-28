const fs=require('fs'),vm=require('vm'),assert=require('assert/strict');
const releaseImage=fs.readFileSync(require('path').join(__dirname,'../compose.yaml'),'utf8').match(/image:\s*(quarkmount-local:[0-9.]+)/)?.[1];
assert(releaseImage&&fs.readFileSync(require('path').join(__dirname,'../manage.sh'),'utf8').includes(releaseImage),'Administrator helper and Compose image tags must match');
const html=fs.readFileSync(require('path').join(__dirname,'../src/web/index.html'),'utf8');
const ids=new Set([...html.matchAll(/\bid="([^"]+)"/g)].map(x=>x[1]));
const elements=new Map();
class Element{
 constructor(id){this.id=id;this.hidden=false;this.value='';this.checked=false;this.dataset={};this.style={};this.classList={toggle(){},add(){},remove(){}};this._html=''}
 set innerHTML(s){this._html=s}get innerHTML(){return this._html}
 set outerHTML(s){this._outer=s}get outerHTML(){return this._outer}
 setAttribute(){}removeAttribute(){}replaceChildren(){this._html=''}append(){}
 addEventListener(name,fn){this.listeners??={};this.listeners[name]=fn}
 querySelector(){return new Element('button')}
 querySelectorAll(){return [0,1,2,3,4,5,6,8,9].map(i=>{const b=new Element('nav'+i);b.dataset.tab=String(i);return b})}
}
const document={title:'',querySelectorAll(){return []},getElementById(id){assert(ids.has(id),'Unknown HTML id '+id);if(!elements.has(id))elements.set(id,new Element(id));return elements.get(id)}};
document.body=new Element('body');
const status={Mobile:true,Account:true,Mounted:true,Root:'0',Shared:false,Base:'http://192.168.1.88:9868',Prefs:{Minutes:60,Automatic:true,Original:false,Quality:'auto',HLSCompat:false},Count:1,Runs:[],Running:false,Dirs:1,Found:1};
const secondID='1234567890abcdef',newID='abcdef1234567890';
const accountList=[{ID:'default',Name:'主账号',Mount:'主账号',Enabled:true,MountPath:'mount/Quark/@accounts/主账号',STRMPath:'strm/',Root:'0',Account:true},{ID:secondID,Name:'第二账号',Mount:'家庭',Enabled:true,MountPath:'mount/Quark/@accounts/家庭',STRMPath:'strm-accounts/'+secondID,Root:'0',Account:true}];
const profiles={default:status,[secondID]:structuredClone(status)};
const item={Name:'测试.mp4',Path:'测试.strm',Token:'fixture-token',Size:1,Updated:1};
const cap={At:Date.now(),Mobile:true,Directory:{State:'ok',Message:'目录可读'},Playback:{State:'error',Code:14018,Message:'需更新手机凭据'}};
const calls=[];
let resourceConfig={URL:'http://pansou:8888',HasToken:true,Configured:true},clipboard='';
const resourceFixtures=Array.from({length:18},(_,i)=>({Title:i===0?'<script>测试资料</script>':'资源 '+i,URL:'https://pan.quark.cn/s/demo'+i,Password:'1234',Source:'plugin:fixture',Datetime:'2026-12-24'}));
const transferJobs={default:[],[secondID]:[]};
const watches=[];
const discoverFixtures=[{ID:'movie_1',Title:'影片<script>测试</script>',Year:'2026',Rating:8.9,Poster:'/api/admin/discover/poster?id='+'f'.repeat(64),URL:'https://movie.douban.com/subject/1/',Kind:'movie',Overview:'影片简介'},{ID:'tv_2',Title:'第二部',Year:'2025',Rating:0,Poster:'javascript:unsafe',URL:'https://movie.douban.com/subject/2/',Kind:'tv',Overview:''}];
const fetch=async(url,opt)=>{const route=url.slice('/api/admin/'.length),body=opt.body&&JSON.parse(opt.body);const account=opt.headers['X-QuarkMount-Account']||'default';calls.push({route,body,account});let data=null,code=200;
 if(route==='login'||route==='auth/password')code=204;
 else if(route==='auth/profile')data={Username:'admin'};
 else if(route==='watches')data=watches;
 else if(route==='watches/save'){const {SourcePassword,...cfg}=body;const existing=watches.find(v=>v.ID===body.ID),row={...cfg,ID:body.ID||'c'.repeat(64),Revision:existing?existing.Revision+1:1,Destination:{ID:body.Destination.at(-1)||body.Root,Path:body.Destination.map(x=>x==='a'?'Movies':x).join('/'),Trail:body.Destination.map(ID=>({ID,Name:ID==='a'?'Movies':ID}))},AccountName:accountList.find(a=>a.ID===body.Account).Name,Saved:[],LastEpisode:0,LastCheck:0,Next:Date.now(),State:body.Enabled?'waiting':'paused',Message:'已关注',HasPassword:!!SourcePassword,Blocked:false};if(existing)Object.assign(existing,row);else watches.push(row);data={ID:row.ID,Revision:row.Revision};}
 else if(route==='watches/toggle'){const v=watches.find(v=>v.ID===body.ID);v.Enabled=body.Enabled;v.Revision++;v.State=v.Enabled?'waiting':'paused';data={OK:true};}
 else if(route==='watches/run'){data={OK:true};}
 else if(route==='watches/review'){const v=watches.find(v=>v.ID===body.ID);v.Blocked=false;v.Revision++;data={OK:true};}
 else if(route==='watches/remove'){watches.splice(watches.findIndex(v=>v.ID===body.ID),1);data={OK:true};}
 else if(route.startsWith('discover/list?')){const next=route.includes('page=2');data={Items:next?[discoverFixtures[0],{...discoverFixtures[1],ID:'movie_3',Title:'第三部'}]:discoverFixtures,Board:'热门电影',Page:next?2:1,Year:0,More:!next,Updated:Date.now(),Cached:false,Stale:false,Message:''};}
 else if(route==='resources/settings'&&!body)data=resourceConfig;
 else if(route==='resources/settings'&&body){resourceConfig={URL:body.URL,HasToken:body.Token===undefined?resourceConfig.HasToken:!!body.Token,Configured:!!body.URL};data=resourceConfig;}
 else if(route==='resources/search')data={Total:resourceFixtures.length,Items:resourceFixtures,Truncated:false};
 else if(route==='share/open'||route==='share/browse')data={Preview:'preview-'+account,Listing:'listing-'+(body.Parent||'0'),Title:'分享<script>资料</script>',URL:'https://pan.quark.cn/s/demo0',Parent:body.Parent||'0',Trail:body.Parent?[{ID:body.Parent,Name:'分享目录'}]:[],Page:body.Page||1,More:false,Items:[{ID:'file1',Name:'文件<script>.mp4',Size:100,Dir:false,Savable:true},{ID:'dir1',Name:'子目录',Size:0,Dir:true,Savable:true}]};
 else if(route==='share/jobs')data=transferJobs[account]||[];
 else if(route==='share/save'){data={ID:'fixture-job',State:'pending',Title:'分享资料',ShareURL:'https://pan.quark.cn/s/demo0',Destination:'Movies',Count:body.Files.length,Started:Date.now(),Message:'夸克已接收，后台转存中',ScanQueued:false};transferJobs[account]=[data];}
 else if(route==='share/status'){data=transferJobs[account].find(j=>j.ID===body.ID);Object.assign(data,{State:'success',Message:'后台确认转存成功',ScanQueued:true});}
 else if(route==='accounts')data=accountList;
 else if(route==='selection'&&!body)data={Root:'0',Selection:profiles[account].Selection||{Root:'0',Folders:[]},RootChanged:false};
 else if(route==='selection'&&body){const names={a:'Movies',b:'TV',season:'Season'};const Selection={Root:body.Root,Folders:body.Paths.map(ids=>({ID:ids.at(-1)||body.Root,Path:ids.map(id=>names[id]).join('/'),Trail:ids.map(id=>({ID:id,Name:names[id]}))}))};profiles[account].Selection=Selection;data={Selection};}
 else if(route.startsWith('folders?id=')){const id=decodeURIComponent(route.split('=')[1]);data=id==='0'?[{ID:'a',Name:'Movies'},{ID:'b',Name:'TV'}]:id==='a'?[{ID:'season',Name:'Season'}]:[];}
 else if(route==='status'){const meta=accountList.find(a=>a.ID===account);data={...profiles[account],...meta,AccountID:account,AccountName:meta.Name,PlayPrefix:account==='default'?'/v/':'/a/'+account+'/v/'};}
 else if(route==='accounts/create'){const a={...body,ID:newID,Enabled:true,MountPath:'mount/Quark/@accounts/'+body.Mount,STRMPath:'strm-accounts/'+newID,Root:'0',Account:false};accountList.push(a);profiles[newID]=structuredClone(status);data=a;code=201}
 else if(route==='accounts/save'){Object.assign(accountList.find(a=>a.ID===body.ID),body);code=204}
 else if(route==='accounts/remove'){accountList.splice(accountList.findIndex(a=>a.ID===body.ID),1);code=204}
 else if(route.startsWith('videos?'))data={Total:1,Items:[item]};
 else if(route==='playback/logs')data=[{At:Date.now(),Action:'redirect',Client:'kodi',Video:'fixture…',Quality:'super',DurationMS:5,Kind:'ok',Message:'取链成功'}];
 else if(route==='capabilities'){data=cap;status.Capabilities=cap}
 else if(route==='playback/check')data={Result:{State:'ok',Message:'取链通过'},Quality:'super'};
 else if(route==='playback/settings'){Object.assign(profiles[account].Prefs,body);code=204}
 else if(route==='settings'){Object.assign(profiles[account].Prefs,body);code=204}
 else if(route==='account/cancel')code=204;
 else throw Error('Unexpected route '+route);
 return {ok:true,status:code,json:async()=>structuredClone(data),text:async()=>''};
};
const sandbox={document,fetch,console,URL,Blob,AbortController,structuredClone,Date,setTimeout:()=>1,clearTimeout(){},navigator:{clipboard:{async writeText(s){clipboard=s}}},confirm:()=>true};
vm.createContext(sandbox);
vm.runInContext(html.match(/<script nonce=.*?>([\s\S]*?)<\/script>/)[1],sandbox);
const flush=()=>new Promise(resolve=>setImmediate(resolve));
(async()=>{
 await flush();await flush();
 assert.equal(document.getElementById('app').hidden,false);
 await vm.runInContext('navigate(4)',sandbox);await flush();
 assert.equal(document.getElementById('playback').hidden,false);assert.equal(document.getElementById('settings').hidden,true);
 assert.match(document.getElementById('playbackRows').innerHTML,/302 跳转/);
 await document.getElementById('capabilityCheck').onclick();assert.match(document.getElementById('capabilityResult').innerHTML,/14018/);
 document.getElementById('quality').value='high';document.getElementById('hlsCompat').checked=true;
 await document.getElementById('playbackConfig').onsubmit({preventDefault(){}});
 assert.equal(status.Prefs.Quality,'high');assert.equal(status.Prefs.HLSCompat,true);
 await vm.runInContext('navigate(1)',sandbox);await flush();
 await document.getElementById('rows').onclick({target:{closest(){return {dataset:{act:'test',id:'0'}}}}});
 assert(calls.some(c=>c.route==='playback/check'&&c.body.Token==='fixture-token'));
 await vm.runInContext('navigate(3)',sandbox);await flush();
 document.getElementById('minutes').value='30';document.getElementById('automatic').checked=true;document.getElementById('mode').value='strm';
 await document.getElementById('config').onsubmit({preventDefault(){}});
 assert.equal(status.Prefs.Quality,'high');assert.equal(status.Prefs.HLSCompat,true);
 await vm.runInContext('navigate(5)',sandbox);await flush();assert.match(document.getElementById('accountRows').innerHTML,/第二账号/);
 await vm.runInContext('selectAccount(\"'+secondID+'\",1)',sandbox);await flush();assert.match(document.getElementById('rows').innerHTML,new RegExp('/a/'+secondID+'/v/'));
 await document.getElementById('rows').onclick({target:{closest(){return {dataset:{act:'test',id:'0'}}}}});assert(calls.some(c=>c.route==='playback/check'&&c.account===secondID));
 document.getElementById('newAccountName').value='新增账号';document.getElementById('newAccountMount').value='新增目录';await document.getElementById('accountCreate').onsubmit({preventDefault(){}});assert.equal(document.getElementById('accountSelect').value,newID);
 document.getElementById('accountEditID').value=newID;document.getElementById('editAccountName').value='已修改';document.getElementById('editAccountMount').value='独立目录';document.getElementById('editAccountEnabled').checked=false;await document.getElementById('accountEdit').onsubmit({preventDefault(){}});assert.equal(accountList[2].Enabled,false);
 await document.getElementById('accountRows').onclick({target:{closest(){return {dataset:{account:'2',action:'remove'}}}}});assert.equal(accountList.length,2);assert.equal(document.getElementById('accountSelect').value,'default');
 await vm.runInContext('navigate(6)',sandbox);await flush();await flush();assert.match(document.getElementById('scopeFolderRows').innerHTML,/Movies/);
 await vm.runInContext('toggleScope([{ID:"a",Name:"Movies"}],true);toggleScope([{ID:"b",Name:"TV"}],true)',sandbox);await document.getElementById('scopeSave').onclick();assert(calls.some(c=>c.route==='selection'&&c.body&&c.body.Root==='0'&&c.body.Paths.length===2&&c.account==='default'));assert.equal(profiles.default.Selection.Folders.length,2);
 await vm.runInContext('toggleScope([{ID:"a",Name:"Movies"},{ID:"season",Name:"Season"}],true)',sandbox);assert.equal(vm.runInContext('scopeDraft.length',sandbox),2);document.getElementById('scopeClear').onclick();await document.getElementById('scopeSave').onclick();assert.equal(profiles.default.Selection.Folders.length,0);
 await vm.runInContext('navigate(7)',sandbox);await flush();assert.equal(document.getElementById('resourceSearch').hidden,false);assert.equal(document.getElementById('directorySelection').hidden,true);assert.equal(document.getElementById('resourceURL').value,'http://pansou:8888');assert.equal(document.getElementById('resourceToken').value,'');
 document.getElementById('resourceKeyword').value='测试资料';await document.getElementById('resourceForm').onsubmit({preventDefault(){}});assert(calls.some(c=>c.route==='resources/search'&&c.body.Keyword==='测试资料'&&c.account==='default'));assert.match(document.getElementById('resourceRows').innerHTML,/&#60;script&#62;/);assert(!document.getElementById('resourceRows').innerHTML.includes('<script>'));assert.equal(document.getElementById('resourcePage').textContent,'1 / 2');document.getElementById('resourceNext').onclick();assert.equal(document.getElementById('resourcePage').textContent,'2 / 2');
 document.getElementById('resourceFilter').value='测试资料';document.getElementById('resourceFilter').oninput();assert.equal(document.getElementById('resourcePage').textContent,'1 / 1');await document.getElementById('resourceRows').onclick({target:{closest(){return {dataset:{resourceCopy:'0'}}}}});assert.equal(clipboard,'https://pan.quark.cn/s/demo0 提取码：1234');
 await vm.runInContext('selectAccount("'+secondID+'",7)',sandbox);await flush();document.getElementById('resourceToken').value='UI-search-token';await document.getElementById('resourceConfig').onsubmit({preventDefault(){}});assert.equal(document.getElementById('resourceToken').value,'');assert(calls.some(c=>c.route==='resources/settings'&&c.body?.Token==='UI-search-token'&&c.account==='default'));assert.equal(vm.runInContext('resourceItems.length',sandbox),0);
 document.getElementById('resourceKeyword').value='取消测试';document.getElementById('resourceForm').onsubmit({preventDefault(){}});document.getElementById('resourceCancel').onclick();await flush();assert.equal(vm.runInContext('resourceItems.length',sandbox),0);assert.equal(document.getElementById('resourceMessage').textContent,'搜索已取消');
 await vm.runInContext('openTransfer({URL:"https://pan.quark.cn/s/demo0",Password:"1234"})',sandbox);await flush();assert.equal(document.getElementById('transferTarget').value,secondID);assert.equal(document.getElementById('transferPanel').hidden,false);assert.match(document.getElementById('transferSourceRows').innerHTML,/&#60;script&#62;/);assert(!document.getElementById('transferSourceRows').innerHTML.includes('<script>'));assert(calls.some(c=>c.route==='share/open'&&c.account===secondID&&c.body.Password==='1234'));
 document.getElementById('transferDestRows').onclick({target:{closest(){return {dataset:{transferDest:'0'}}}}});await flush();assert.match(document.getElementById('transferDestPath').textContent,/Movies/);document.getElementById('transferAll').checked=true;document.getElementById('transferAll').onchange();assert.equal(vm.runInContext('transferSelected.size',sandbox),2);await document.getElementById('transferSave').onclick();assert(calls.some(c=>c.route==='share/save'&&c.account===secondID&&c.body.Confirmed&&c.body.Destination[0]==='a'&&c.body.Files.length===2&&!Object.hasOwn(c.body,'Stoken')));assert.match(document.getElementById('transferJobRows').innerHTML,/转存成功/);assert.match(document.getElementById('transferJobRows').innerHTML,/STRM 扫描/);assert.equal(vm.runInContext('transferPreview',sandbox),null);
 const saveCount=calls.filter(c=>c.route==='share/save').length;await document.getElementById('transferSave').onclick();assert.equal(calls.filter(c=>c.route==='share/save').length,saveCount);document.getElementById('transferTarget').value='default';await document.getElementById('transferTarget').onchange();assert.equal(vm.runInContext('transferSelected.size',sandbox),0);assert.equal(vm.runInContext('transferPreview',sandbox),null);await document.getElementById('transferRead').onclick();document.getElementById('transferAll').checked=true;document.getElementById('transferAll').onchange();sandbox.confirm=()=>false;await document.getElementById('transferSave').onclick();assert.equal(calls.filter(c=>c.route==='share/save').length,saveCount);sandbox.confirm=()=>true;
 document.getElementById('discoverBoard').value='movie_hot';await vm.runInContext('navigate(8)',sandbox);await flush();assert.equal(document.getElementById('discovery').hidden,false);assert.equal(document.getElementById('resourceSearch').hidden,true);assert.equal(document.title,'发现 · 云桥');assert.equal(document.getElementById('findToolbar').hidden,false);assert(!document.getElementById('nav').innerHTML.includes('data-tab="7"'));assert.match(document.getElementById('discoverGrid').innerHTML,/&#60;script&#62;/);assert(!document.getElementById('discoverGrid').innerHTML.includes('<script>'));assert(!document.getElementById('discoverGrid').innerHTML.includes('javascript:unsafe'));assert.match(document.getElementById('discoverGrid').innerHTML,/★ 8.9/);assert(calls.some(c=>c.route.startsWith('discover/list?')&&c.account==='default'));
 await document.getElementById('discoverMore').onclick();assert.equal(vm.runInContext('discoverItems.length',sandbox),3);assert.equal(document.getElementById('discoverMore').hidden,true);document.getElementById('discoverFilter').value='第三部';document.getElementById('discoverFilter').oninput();assert.match(document.getElementById('discoverGrid').innerHTML,/第三部/);assert(!document.getElementById('discoverGrid').innerHTML.includes('第二部'));const failedPoster={tagName:'IMG',hidden:false};document.getElementById('discoverGrid').listeners.error({target:failedPoster});assert.equal(failedPoster.hidden,true);
 document.getElementById('discoverGrid').onclick({target:{closest(){return {dataset:{discover:'0'}}}}});assert.equal(document.getElementById('discoverDetail').hidden,false);assert.equal(document.getElementById('discoverDetailTitle').textContent,'影片<script>测试</script>');assert.equal(document.getElementById('discoverDouban').href,'https://movie.douban.com/subject/1/');await document.getElementById('discoverSearch').onclick();await flush();assert.equal(document.getElementById('resourceSearch').hidden,false);assert(calls.some(c=>c.route==='resources/search'&&c.body.Keyword==='影片<script>测试</script>'));assert.equal(calls.filter(c=>c.route==='share/save').length,saveCount);
 await vm.runInContext('navigate(8)',sandbox);await flush();document.getElementById('discoverYear').value='2025';await document.getElementById('discoverYear').onchange();assert(calls.some(c=>c.route.includes('discover/list?')&&c.route.includes('year=2025')));vm.runInContext('loadDiscovery();navigate(0)',sandbox);await flush();assert.equal(vm.runInContext('discoverItems.length',sandbox),0);assert.equal(document.getElementById('discovery').hidden,true);
 await vm.runInContext('openWatch({Title:"追剧<script>测试</script>",Year:"2026",SourceURL:"https://pan.quark.cn/s/demo0",Password:"watch-private-passcode"})',sandbox);await flush();assert.equal(document.getElementById('watchSection').hidden,false);assert.equal(document.getElementById('watchForm').hidden,false);assert.equal(document.getElementById('watchSave').disabled,true);document.getElementById('watchFolders').onclick({target:{closest(){return {dataset:{watchFolder:'0'}}}}});await flush();assert.equal(document.getElementById('watchSave').disabled,false);await document.getElementById('watchForm').onsubmit({preventDefault(){}});assert.equal(watches.length,1);assert.equal(document.getElementById('watchPassword').value,'');assert(calls.some(c=>c.route==='watches/save'&&c.body.Confirmed&&c.body.IncludeSTRM&&c.body.Destination[0]==='a'&&c.body.Account===secondID));assert.match(document.getElementById('watchList').innerHTML,/&#60;script&#62;/);assert(!document.getElementById('watchList').innerHTML.includes('<script>'));
 await document.getElementById('watchList').onclick({target:{closest(){return {dataset:{watchIndex:'0',watchAction:'toggle'}}}}});assert.equal(watches[0].Enabled,false);await document.getElementById('watchList').onclick({target:{closest(){return {dataset:{watchIndex:'0',watchAction:'edit'}}}}});assert.equal(document.getElementById('watchPassword').value,'');assert.equal(document.getElementById('watchTitle').value,'追剧<script>测试</script>');document.getElementById('watchCancel').onclick();await document.getElementById('watchList').onclick({target:{closest(){return {dataset:{watchIndex:'0',watchAction:'remove'}}}}});assert.equal(watches.length,0);assert.equal(calls.filter(c=>c.route==='share/save').length,saveCount);
 document.getElementById('username').value='admin';document.getElementById('password').value='UI-test-password#2026';await document.getElementById('loginform').onsubmit({preventDefault(){},currentTarget:document.getElementById('loginform')});assert(calls.some(c=>c.route==='login'&&c.body.Username==='admin'&&c.body.Password==='UI-test-password#2026'&&!Object.hasOwn(c.body,'Key')));assert.equal(document.getElementById('password').value,'');
 await vm.runInContext('navigate(3)',sandbox);await flush();document.getElementById('adminUsername').value='owner';document.getElementById('currentAdminPassword').value='UI-test-password#2026';document.getElementById('newAdminPassword').value='UI-next-password#2026';document.getElementById('confirmAdminPassword').value='UI-next-password#2026';await document.getElementById('adminPasswordForm').onsubmit({preventDefault(){}});assert.equal(document.getElementById('app').hidden,true);assert.equal(document.getElementById('currentAdminPassword').value,'');assert.equal(document.getElementById('newAdminPassword').value,'');assert(calls.some(c=>c.route==='auth/password'&&c.body.Username==='owner'));
 assert.equal(document.getElementById('resourceKeyword').value,'');assert.equal(document.getElementById('resourceRows').innerHTML,'');
 assert.equal(document.getElementById('transferPassword').value,'');assert.equal(document.getElementById('transferPanel').hidden,true);assert.equal(document.getElementById('transferJobRows').innerHTML,'');
 assert.equal(vm.runInContext('discoverItems.length',sandbox),0);assert.equal(document.getElementById('discoverKeyword').value,'');
 assert.equal(document.getElementById('watchPassword').value,'');assert.equal(document.getElementById('watchForm').hidden,true);
 console.log('Web runtime smoke passed: merged discovery/resources navigation, watch creation with explicit automation consent, directory/account selection, pause/edit/remove, secret clearing and safe rendering; poster, search, transfer, account, directory and playback workflows');
})().catch(e=>{console.error(e);process.exitCode=1});
