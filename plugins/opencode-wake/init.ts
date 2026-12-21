import plugin from "@opencode/plugin"

type Config = {url:string, provider:string, token:string}
type Snapshot = {schema:number,state:string,stage?:string,percent?:number,elapsed?:number}
const endpoint = /^https:\/\/[a-z0-9-]+(?:\.[a-z0-9-]+)+\.ts\.net\/v1$/i
const key = "wake-v1"
export default plugin.defineWindow(ctx=>{
  const sessions=ctx.GetService("Sessions"), http=ctx.GetService("Http")
  const secrets=ctx.GetService("Secrets"), dialog=ctx.GetService("Dialog")
  let config:Config|undefined, current="", label="", done=false, seen=false, pending=false
  let epoch=0, attempts=0, hide=0, disposed=false
  const pill=ctx.AddComposerPill({
    id:"wake",order:-1000,
    show:({sessionId})=>sessionId===current && label ? {label,title:"NebulaGate · 冷启动阶段"} : null
  })
  function show(value:string){
    if(label===value)return
    label=value
    pill.Refresh()
  }
  function reset(id:string){
    epoch++;current=id;attempts=0;done=false;seen=false
    clearTimeout(hide);show("")
  }
  function finish(value:string){
    done=true;show(value)
    if(value)hide=setTimeout(()=>show(""),2400)
  }
  function eligible(){
    const s=sessions.Routed()
    return s && config && s.busy && s.providerId===config.provider ? s.id : ""
  }
  async function tick(){
    if(disposed)return
    const id=eligible()
    if(id!==current)reset(id)
    if(!id||!config||done||pending)return
    const tag=epoch
    pending=true
    try{
      const r=await http.FetchAsync<Snapshot>({url:config.url+"/wake/status",method:"GET",
        headers:{Authorization:"Bearer "+config.token},timeout:3})
      if(disposed || tag!==epoch || eligible()!==id)return
      const d=r.json
      if(!r.ok || !d || d.schema!==1){finish(seen?"进度连接中断":"");return}
      if(d.state==="waking"){
        seen=true
        const pct=Math.max(0,Math.min(99,Math.floor(Number(d.percent)||0)))
        const n=Math.round(pct/20)
        const stage=String(d.stage||"加载中").replace(/[\r\n]/g,"").slice(0,12)
        show(stage+" "+"▰".repeat(n)+"▱".repeat(5-n)+" "+pct+"% · "+Math.max(0,d.elapsed||0)+"s")
      }else if(d.state==="ready")finish(seen?"已就绪 100%":"")
      else if(d.state==="standby" && !seen && ++attempts<5)return
      else finish(({paused_manual:"唤醒暂停",paused_game:"游戏让路",cooling:"唤醒冷却中",failed:"唤醒失败"} as Record<string,string>)[d.state]||"")
    }catch{if(!disposed&&tag===epoch)finish(seen?"进度连接中断":"")}
    finally{pending=false}
  }
  ctx.AddCommand({id:"setup",title:"NebulaGate: 配置加载进度",run:async()=>{
    if(!secrets.Available()){await dialog.AlertAsync({title:"系统钥匙串不可用"});return}
    const url=(await dialog.PromptAsync({title:"可信 NebulaGate 地址（HTTPS，末尾 /v1）",initial:config?.url}))?.trim().replace(/\/+$/,"")
    if(!url)return
    if(!endpoint.test(url)){await dialog.AlertAsync({title:"只接受 HTTPS Tailscale 主机的 /v1 地址"});return}
    const provider=(await dialog.PromptAsync({title:"OpenCode 提供商 ID",initial:config?.provider||"launcher"}))?.trim()
    if(!provider)return
    const token=(await dialog.PromptAsync({title:"网关 API 密钥（存入系统钥匙串）",body:url,secret:true}))?.trim()
    if(!token||/\s/.test(token))return
    const next={url,provider,token}
    if(!await secrets.SetAsync(key,JSON.stringify(next))){await dialog.AlertAsync({title:"钥匙串保存失败"});return}
    config=next;reset("");void tick()
  }})
  ctx.AddCommand({id:"forget",title:"NebulaGate: 移除进度连接",run:async()=>{
    config=undefined;reset("");await secrets.DeleteAsync(key)
  }})
  const timer=setInterval(()=>void tick(),1500)
  ctx.Disposing.Connect(()=>{disposed=true;clearInterval(timer);clearTimeout(hide);config=undefined})
  sessions.RoutedChanged.Connect(()=>void tick())
  sessions.Changed.Connect(s=>{if(!s.busy&&s.id===current)reset("");else if(s.busy && !current)void tick()})
  if(secrets.Available())void secrets.GetAsync(key).then(raw=>{
    if(!raw||disposed||epoch)return
    const c=JSON.parse(raw) as Config
    if(endpoint.test(c.url)&&c.provider&&c.token){config=c;void tick()}
  }).catch(()=>{})
})
