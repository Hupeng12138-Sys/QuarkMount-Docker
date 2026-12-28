const fs=require('fs'),vm=require('vm'),assert=require('assert/strict');
const html=fs.readFileSync(require('path').join(__dirname,'../src/web/index.html'),'utf8');
const ids=new Set([...html.matchAll(/\bid="([^"]+)"/g)].map(x=>x[1]));
const elements=new Map();
class Element{
 constructor(id){this.id=id;this.hidden=false;this.value='';this.checked=false;this.dataset={};this.style={};this.classList={toggle(){},add(){},remove(){}};this._html=''}
 set innerHTML(s){this._html=s}get innerHTML(){return this._html}
 set outerHTML(s){this._outer=s}get outerHTML(){return this._outer}
 setAttribute(){}removeAttribute(){}replaceChildren(){this._html=''}append(){}
 querySelector(){return new Element('button')}
 querySelectorAll(){return [0,1,2,3,4].map(i=>{const b=new Element('nav'+i);b.dataset.tab=String(i);return b})}
}
const document={title:'',querySelectorAll(){return []},getElementById(id){assert(ids.has(id),'Unknown HTML id '+id);if(!elements.has(id))elements.set(id,new Element(id));return elements.get(id)}};
const status={Mobile:true,Account:true,Mounted:true,Root:'0',Shared:false,Base:'http://192.168.1.88:9868',Prefs:{Minutes:60,Automatic:true,Original:false,Quality:'auto',HLSCompat:false},Count:1,Runs:[],Running:false,Dirs:1,Found:1};
const item={Name:'测试.mp4',Path:'测试.strm',Token:'fixture-token',Size:1,Updated:1};
const cap={At:Date.now(),Mobile:true,Directory:{State:'ok',Message:'目录可读'},Playback:{State:'error',Code:14018,Message:'需更新手机凭据'}};
const calls=[];
const fetch=async(url,opt)=>{const route=url.slice('/api/admin/'.length),body=opt.body&&JSON.parse(opt.body);calls.push({route,body});let data=null,code=200;
 if(route==='status')data=status;
 else if(route.startsWith('videos?'))data={Total:1,Items:[item]};
 else if(route==='playback/logs')data=[{At:Date.now(),Action:'redirect',Client:'kodi',Video:'fixture…',Quality:'super',DurationMS:5,Kind:'ok',Message:'取链成功'}];
 else if(route==='capabilities'){data=cap;status.Capabilities=cap}
 else if(route==='playback/check')data={Result:{State:'ok',Message:'取链通过'},Quality:'super'};
 else if(route==='playback/settings'){Object.assign(status.Prefs,body);code=204}
 else if(route==='settings'){Object.assign(status.Prefs,body);code=204}
 else if(route==='account/cancel')code=204;
 else throw Error('Unexpected route '+route);
 return {ok:true,status:code,json:async()=>structuredClone(data),text:async()=>''};
};
const sandbox={document,fetch,console,URL,Blob,structuredClone,Date,setTimeout:()=>1,clearTimeout(){},navigator:{}};
vm.createContext(sandbox);
vm.runInContext(html.match(/<script nonce=.*?>([\s\S]*?)<\/script>/)[1],sandbox);
const flush=()=>new Promise(resolve=>setImmediate(resolve));
(async()=>{
 await flush();await flush();
 assert.equal(elements.get('app').hidden,false);
 await vm.runInContext('navigate(4)',sandbox);await flush();
 assert.equal(elements.get('playback').hidden,false);assert.equal(elements.get('settings').hidden,true);
 assert.match(elements.get('playbackRows').innerHTML,/302 跳转/);
 await elements.get('capabilityCheck').onclick();assert.match(elements.get('capabilityResult').innerHTML,/14018/);
 elements.get('quality').value='high';elements.get('hlsCompat').checked=true;
 await elements.get('playbackConfig').onsubmit({preventDefault(){}});
 assert.equal(status.Prefs.Quality,'high');assert.equal(status.Prefs.HLSCompat,true);
 await vm.runInContext('navigate(1)',sandbox);await flush();
 await elements.get('rows').onclick({target:{closest(){return {dataset:{act:'test',id:'0'}}}}});
 assert(calls.some(c=>c.route==='playback/check'&&c.body.Token==='fixture-token'));
 await vm.runInContext('navigate(3)',sandbox);await flush();
 elements.get('minutes').value='30';elements.get('automatic').checked=true;elements.get('mode').value='strm';
 await elements.get('config').onsubmit({preventDefault(){}});
 assert.equal(status.Prefs.Quality,'high');assert.equal(status.Prefs.HLSCompat,true);
 console.log('Web runtime smoke passed: navigation, logs, separate checks, quality/HLS settings, per-video checks, scan settings preserve playback policy');
})().catch(e=>{console.error(e);process.exitCode=1});
