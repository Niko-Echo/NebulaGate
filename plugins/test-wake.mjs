import {strict as assert} from "node:assert"
import fs from "node:fs"
import vm from "node:vm"
import ts from "../.native-tmp/sdk/node_modules/typescript/lib/typescript.js"
import {createTrackerState,stepColdTracker,isAgentTargetingNebulaGate,fetchWakeStatus} from "./paseo-wake-progress/server/monitor.ts"
const creds={matchedOpenCodeProviders:["launcher"],baseV1Url:"https://fixture.example.ts.net/v1",bearerToken:"fixture"}
assert(isAgentTargetingNebulaGate({provider:"opencode",model:"launcher/qwen"},creds))
for(const model of ["cloud/qwen","","launcher-other/x"])assert(!isAgentTargetingNebulaGate({provider:"opencode",model},creds))
const t=createTrackerState()
const next=(state,percent=0)=>stepColdTracker(t,"s",{ok:true,data:{schema:1,state,percent}})
assert.equal(next("ready").event,null)
assert.equal(next("standby").event,null)
assert.equal(next("waking",25).event.percent,25)
assert.equal(next("waking",25).event,null)
assert.equal(next("waking",75).event.percent,75)
assert.equal(next("ready").event.phase,"ready_flash")
assert.equal(next("ready").stopPolling,true)
assert.equal(next("paused_game").event.phase,"paused_game")
import https from "node:https"
import {syncBuiltinESMExports} from "node:module"
import {Readable} from "node:stream"
import {EventEmitter} from "node:events"
const originalGet=https.get
let statusCode=200, calls=0
try {
  https.get=(url,opts,receive)=>{
    calls++
    assert.equal(url,creds.baseV1Url+"/wake/status")
    assert.equal(opts.agent,false)
    assert.equal(opts.headers.Authorization,"Bearer fixture")
    const response=Readable.from([JSON.stringify({schema:1,state:"waking"})])
    response.statusCode=statusCode
    queueMicrotask(()=>receive(response))
    return new EventEmitter()
  }
  syncBuiltinESMExports()
  const read=()=>fetchWakeStatus(creds,new AbortController().signal)
  assert.deepEqual(await read(),{ok:true,data:{schema:1,state:"waking"}})
  statusCode=302
  assert.deepEqual(await read(),{ok:false,status:302,disconnected:false})
  assert.equal(calls,2)
} finally {
  https.get=originalGet
  syncBuiltinESMExports()
}
const source=fs.readFileSync(new URL("./opencode-wake/init.ts",import.meta.url),"utf8")
let timer,pill,clear,dispose,requests=0,reply={state:"ready"}
const s={busy:true,providerId:"other",id:"s"}
const signal={Connect(){}}
const services={Sessions:{Routed:()=>s,Changed:signal,RoutedChanged:signal},Secrets:{Available:()=>true,GetAsync:async()=>JSON.stringify({url:creds.baseV1Url,provider:"launcher",token:"fixture"})},Http:{FetchAsync:async o=>{
requests++;assert.equal(o.url,creds.baseV1Url+"/wake/status");assert.equal(o.headers.Authorization,"Bearer fixture")
if(!reply)throw Error()
return {ok:true,json:{schema:1,...reply}}
}}}
const ctx={GetService:n=>services[n],AddCommand(){},AddComposerPill(spec){pill=spec;return {Refresh(){}}},Disposing:{Connect(fn){dispose=fn}}}
vm.runInNewContext(ts.transpileModule(source,{compilerOptions:{module:ts.ModuleKind.CommonJS,target:ts.ScriptTarget.ES2022,esModuleInterop:true}}).outputText,{
exports:{},require:()=>({defineWindow:f=>f(ctx)}),setInterval:f=>{timer=f},setTimeout:f=>{clear=f},clearTimeout(){},clearInterval(){}})
async function tick(){timer();await new Promise(r=>setImmediate(r))}
const label=()=>pill.show({sessionId:"s"})?.label
await tick();assert.equal(requests,0)
s.providerId="launcher";await tick();assert.equal(requests,1);assert(!label())
await tick();assert.equal(requests,1)
s.busy=false;await tick();s.busy=true;reply={state:"waking",stage:"加载模型",elapsed:5,percent:50};await tick()
assert.match(label(),/50% · 5s/);assert(!pill.show({sessionId:"other"}))
reply={state:"ready"};await tick();assert.match(label(),/100%/);clear();assert(!label())
s.busy=false;await tick();s.busy=true;reply={state:"waking"};await tick();reply=null;await tick();assert.match(label(),/中断/)
dispose()
console.log("Paseo tracker + OpenCode GUI mock PASS")

// Exercise the actual Mac 2.4.4 renderer with a deterministic clock.
{
 let now=0, frame, poll, hide, cleanup, setup, render, running=true, user='1'
 let data={state:'ready'}
 const element=()=>({style:{},children:[],setAttribute(){},append(...nodes){this.children.push(...nodes)}})
 const gui={Plugin:{define(d){setup=d.setup}},Slot:{}}
 const host={module:{exports:{}},console,require:n=>n==='solid-js'?{onCleanup:f=>cleanup=f}:gui,
  performance:{now:()=>now},document:{createElement:element},setInterval:f=>poll=f,clearInterval(){},
  requestAnimationFrame:f=>frame=f,cancelAnimationFrame:()=>frame=null,
  setTimeout:(f,ms)=>hide={f,ms},clearTimeout:()=>hide=null}
 vm.runInNewContext(fs.readFileSync(new URL('./opencode-wake/gui-experimental.cjs',import.meta.url),'utf8'),host)
 const session={id:'s',server:{data:{session:{status:()=>running?'running':'idle',get:()=>({model:{providerID:'launcher'}}),message:{list:()=>[{id:user,type:'user'}]}}}}}
 setup({add:(_,o)=>render=o.render,sessions:{current:()=>session},client:{rpc:()=>({status:async()=>JSON.stringify(data)})}})
 const root=render(), flush=()=>new Promise(r=>setImmediate(r))
 await flush()
 assert.equal(root.style.display,'none')
 user='2';data={state:'waking',percent:70,stage:'loading',elapsed:4}
 poll();await flush()
 const percent=()=>parseInt(root.children[2].textContent)
 now=500;frame();assert(percent()>0&&percent()<70)
 now=1100;frame();assert(percent()<70)
 running=false;data={state:'ready'};poll();await flush()
 now+=175;frame();assert(percent()>70&&percent()<100)
 now+=175;frame();assert.equal(percent(),100);assert.equal(hide.ms,1100)
 assert.equal(root.style.display,'block');hide.f();assert.equal(root.style.display,'none')
 running=true;user='3';data={state:'waking',percent:10,elapsed:1}
 poll();await flush();now+=250;frame();assert(percent()<10)
 data={state:'other'};poll();await flush();assert.equal(root.style.display,'none')
 cleanup()
}
// Run both plugin entrypoints with an in-memory host, local wire and fake clock.
{
 let now=0, probes=0, subscriptions=0
 const timers=new Map(), hooks={}, rows=[], replies=[], wire=new Map(), cleanup=[]
 const clock={Date:{now:()=>now},setTimeout(fn,ms){timers.set(fn,now+ms);return fn},
   clearTimeout(fn){timers.delete(fn)},queueMicrotask,AbortController}
 const flush=()=>new Promise(resolve=>setImmediate(resolve))
 async function advance(ms){
   const end=now+ms
   while(true){
     const next=[...timers].sort((a,b)=>a[1]-b[1])[0]
     if(!next || next[1]>end)break
     now=next[1];timers.delete(next[0]);next[0]();await flush()
   }
   now=end
 }
 function load(file,imports={}){
   const src=fs.readFileSync(new URL('./paseo-wake-progress/'+file,import.meta.url),'utf8')
   const exports={}
   const js=ts.transpileModule(src,{fileName:file,compilerOptions:{
     module:ts.ModuleKind.CommonJS,jsx:ts.JsxEmit.ReactJSX,target:ts.ScriptTarget.ES2022}}).outputText
   vm.runInNewContext(js,{...clock,exports,require:key=>imports[key]??{}})
   return exports
 }
 let handle, anchor, footer, serial=0
 const paseo={agents:{ref:id=>({refresh:async()=>({agent:{provider:'opencode',model:'launcher/test'}}),
   timeline:id==='legacy'?undefined:{append:async item=>{rows.push({id,item})}}})}}
 const server=load('index.server.ts',{
   'node:crypto':{randomUUID:()=>String(++serial)},
   './server/monitor.js':{createTrackerState,stepColdTracker,isAgentTargetingNebulaGate,
     resolveHostCredentials:async()=>creds,fetchWakeStatus:async()=>{
       probes++;return {ok:true,data:{state:replies.shift(),percent:68}}
     }}
 }).default({
   registerSettings:()=>({subscribe:()=>()=>{}}),
   addHook(key,fn){hooks[key]=fn;return ()=>{}},handle(_,fn){handle=fn}
 })
 const jsx=(type,props)=>typeof type==='function'?type(props):{type,props}
 const client=load('index.client.tsx',{
   './client/wake.js':load('client/wake.ts'),'./client/format.js':load('client/format.ts'),
   zod:{z:{object:()=>({}),string:()=>({min(){}})}},
   'react/jsx-runtime':{jsx,jsxs:jsx},
   'react-native':{View:'View',Text:'Text',StyleSheet:{create:x=>x}},
   react:{useMemo:f=>f(),useEffect(){},useState:n=>[n,()=>{}],
     useSyncExternalStore(sub,read){const initial=read();cleanup.push(sub(()=>{}));return initial}}
 }).default({
   addSettingsScreen:()=>()=>{},addTimelineRenderer(x){anchor=x.Component;return ()=>{}},
   addChatFooterItem(x){footer=x.Component;return ()=>{}},
   subscribe(_,input,send,opts){
     subscriptions++
     const ctrl=new AbortController()
     const off=handle(input,{signal:ctrl.signal,paseo,push:async ev=>send(ev)})
     wire.set(input.agentId,{send,close:opts.onClosed})
     return ()=>{ctrl.abort();off()}
   }
 })
 const before=async (id,turnId,...states)=>{
   replies.push(...states)
   await hooks['agent.turn.before']({agent:{id,provider:'opencode'},turnId},{paseo});await flush()
 }
 const after=(id,turnId,kind='completed')=>hooks['agent.turn.after']({agent:{id},turnId,outcome:{kind}})
 const render=({id,item})=>anchor({agentId:id,item,layout:{compact:true},theme:{colors:{}}})
 const percent=row=>parseFloat(render(row).props.children[1].props.children.props.style[1].width)
 const visible=id=>rows.filter(r=>r.id===id&&r.item.type==='plugin'&&render(r)).length
 for(const agentId of ['a','a','b'])assert.equal(footer({agentId}),null)
 assert.equal(subscriptions,2)
 await before('a','hot','ready');assert.equal(rows.length,0)
 await after('a','hot')
 await before('a','short','waking','ready')
 const first=rows[0]
 assert.equal(visible('a'),1)
 await advance(700)
 const mid=percent(first);assert(mid>0&&mid<68)
 // Native complete arrives before ready; never transformed or held.
 rows.push({id:'a',item:{type:'assistant_message',data:{},text:'OK'}})
 await after('a','short');assert.equal(visible('a'),1)
 await advance(800);assert(percent(first)>mid&&percent(first)<100)
 await advance(350);assert.equal(percent(first),100)
 let replay
 const detach=handle({agentId:'a'},{paseo,signal:new AbortController().signal,push:async ev=>{replay=ev}})
 assert.equal(replay.ageMs,350);assert.equal(replay.round,first.item.data.round)
 detach()
 await advance(1000);assert.equal(percent(first),100)
 await advance(100);assert.equal(render(first).props.style[1].opacity,0.5)
 await advance(100);assert.equal(visible('a'),0)
 await before('a','next','waking')
 await before('b','parallel','waking','ready','ready')
 assert.equal(visible('a'),1);assert.equal(visible('b'),1);assert.equal(render(first),null)
 await advance(1500)
 const latest=rows.at(-1)
 await advance(175);const value=percent(latest);assert(value>68&&value<100)
 // Ready before first streaming text: remount samples the same animation.
 rows.push({id:'b',item:{type:'assistant_message',text:'```js\n1\n```'}})
 assert.equal(rows.at(-2),latest)
 assert.equal(percent(latest),value)
 await after('a','short','failed');assert.equal(visible('a'),1)
 await after('a','next','canceled');assert.equal(visible('a'),0);assert.equal(visible('b'),1)
 wire.get('b').close();assert.equal(visible('b'),0)
 wire.get('b').send({agentId:'b',round:latest.item.data.round,seq:900,phase:'waking',percent:50})
 assert.equal(visible('b'),0)
 await before('a','error','waking');await after('a','error','failed')
 assert.equal(visible('a'),0);assert.equal(probes,8)
 await before('legacy','old','waking','ready')
 await advance(1500);assert.equal(visible('legacy'),0)
 await after('legacy','old')
 assert.equal(probes,10)
 cleanup.forEach(off=>off());client();server();await flush()
 assert.equal(timers.size,0)
}
console.log("Mac GUI + Paseo native anchor, wire, turns and motion PASS")

