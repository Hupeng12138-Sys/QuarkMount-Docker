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
 querySelector(){return new Element('button')}
 querySelectorAll(){return [0,1,2,3,4,5,6].map(i=>{const b=new Element('nav'+i);b.dataset.tab=String(i);return b})}
}
const document={title:'',querySelectorAll(){return []},getElementById(id){assert(ids.has(id),'Unknown HTML id '+id);if(!elements.has(id))elements.set(id,new Element(id));return elements.get(id)}};
const status={Mobile:true,Account:true,Mounted:true,Root:'0',Shared:false,Base:'http://192.168.1.88:9868',Prefs:{Minutes:60,Automatic:true,Original:false,Quality:'auto',HLSCompat:false},Count:1,Runs:[],Running:false,Dirs:1,Found:1};
const secondID='1234567890abcdef',newID='abcdef1234567890';
const accountList=[{ID:'default',Name:'主账号',Mount:'主账号',Enabled:true,MountPath:'mount/Quark/@accounts/主账号',STRMPath:'strm/',Root:'0',Account:true},{ID:secondID,Name:'第二账号',Mount:'家庭',Enabled:true,MountPath:'mount/Quark/@accounts/家庭',STRMPath:'strm-accounts/'+secondID,Root:'0',Account:true}];
const profiles={default:status,[secondID]:structuredClone(status)};
const item={Name:'测试.mp4',Path:'测试.strm',Token:'fixture-token',Size:1,Updated:1};
const cap={At:Date.now(),Mobile:true,Directory:{State:'ok',Message:'目录可读'},Playback:{State:'error',Code:14018,Message:'需更新手机凭据'}};
const calls=[];
const fetch=async(url,opt)=>{const route=url.slice('/api/admin/'.length),body=opt.body&&JSON.parse(opt.body);const account=opt.headers['X-QuarkMount-Account']||'default';calls.push({route,body,account});let data=null,code=200;
 if(route==='login'||route==='auth/password')code=204;
 else if(route==='auth/profile')data={Username:'admin'};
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
const sandbox={document,fetch,console,URL,Blob,structuredClone,Date,setTimeout:()=>1,clearTimeout(){},navigator:{},confirm:()=>true};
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
 document.getElementById('username').value='admin';document.getElementById('password').value='UI-test-password#2026';await document.getElementById('loginform').onsubmit({preventDefault(){},currentTarget:document.getElementById('loginform')});assert(calls.some(c=>c.route==='login'&&c.body.Username==='admin'&&c.body.Password==='UI-test-password#2026'&&!Object.hasOwn(c.body,'Key')));assert.equal(document.getElementById('password').value,'');
 await vm.runInContext('navigate(3)',sandbox);await flush();document.getElementById('adminUsername').value='owner';document.getElementById('currentAdminPassword').value='UI-test-password#2026';document.getElementById('newAdminPassword').value='UI-next-password#2026';document.getElementById('confirmAdminPassword').value='UI-next-password#2026';await document.getElementById('adminPasswordForm').onsubmit({preventDefault(){}});assert.equal(document.getElementById('app').hidden,true);assert.equal(document.getElementById('currentAdminPassword').value,'');assert.equal(document.getElementById('newAdminPassword').value,'');assert(calls.some(c=>c.route==='auth/password'&&c.body.Username==='owner'));
 console.log('Web runtime smoke passed: multi-directory selection, overlapping folders, pause conversion; username/password login, password update and clearing sensitive fields;  multi-account create/select/edit/disable/remove, isolated headers and playback links; navigation, logs, separate checks, quality/HLS settings, per-video checks, scan settings preserve playback policy');
})().catch(e=>{console.error(e);process.exitCode=1});
