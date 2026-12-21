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
// Run the compiled Paseo footer hook with fake React refs and timers.
{
 const src=fs.readFileSync(new URL('./paseo-wake-progress/index.client.tsx',import.meta.url),'utf8')
 const hook=src.slice(src.indexOf('const lastWakingPercent'),src.indexOf('function useLiveAgentWakeState')) + '\n' + src.slice(src.indexOf('function useAnimatedPercent'),src.indexOf('function ColdWakeBar('))
 let refs=[],i=0,now=0,val,frame,cleanup
 const host={useRef:v=>refs[i++]??={current:v},useState:()=>[val,v=>val=v],useEffect:f=>{cleanup?.();cleanup=f()},
 Date:{now:()=>now},setInterval:f=>frame=f,clearInterval:()=>frame=null}
 vm.runInNewContext(ts.transpileModule(hook,{compilerOptions:{target:ts.ScriptTarget.ES2022}}).outputText,host)
 function event(phase,percent,seq){i=0;const ev={agentId:'a',phase,percent,seq};host.noteWakeEvent(ev);host.useAnimatedPercent(ev)}
 event('waking',65,1);now=700;frame();assert(val>0&&val<65)
 const mid=val;event('waking',10,2);now+=100;frame();assert(val>=mid)
 const beforeSwap=val;refs=[] // The assistant bar mounts after the footer.
 event('ready_flash',100,3);assert.equal(val,beforeSwap);now+=175;frame();assert(val>mid&&val<100)
 now+=175;frame();assert.equal(val,100)
 event('hidden',0,4);refs=[]
 event('waking',12,1);assert.equal(val,0)
 event('failed',0,2);assert.equal(frame,null)
}
console.log("Mac GUI and Paseo motion PASS")

