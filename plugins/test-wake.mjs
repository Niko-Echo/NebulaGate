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
const r=await fetchWakeStatus(creds,new AbortController().signal,async(url,opts)=>{
assert.equal(url,creds.baseV1Url+"/wake/status");assert.equal(opts.redirect,"error")
assert.equal(opts.headers.Authorization,"Bearer fixture")
return Response.json({schema:1,state:"waking"})
})
assert(r.ok)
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
