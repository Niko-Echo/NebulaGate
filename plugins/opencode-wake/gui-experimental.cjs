const {Plugin,Slot}=require('@opencode/plugin/gui')
const {onCleanup}=require('solid-js')
const rpc={id:'nebulagate-wake',events:{},methods:{status:{input:{type:'object',additionalProperties:false},output:{type:'string'}}}}
module.exports.default=Plugin.define({setup(ctx){
 ctx.add(Slot,{at:'window.bottom',order:5,render(){
  console.info('NebulaGate mounted')
  const el=document.createElement('div')
  el.style.cssText='display:none;box-sizing:border-box;width:100%;padding:5px 14px;color:inherit;font:13px system-ui;font-variant-numeric:tabular-nums;text-align:center'
  el.setAttribute('role','status')
  let turn='',done=false,pending=false,disposed=false,tries=0,epoch=0
  function active(includeIdle=false){
   const s=ctx.sessions.current()
   if(!s || (!includeIdle && s.server.data.session.status(s.id)!=='running'))return ''
   const m=s.server.data.session.message.list(s.id)
   const a=m.findLast(x=>x.type==='assistant')
   const model=a?.model||s.server.data.session.get(s.id)?.model
   return model?.providerID==='launcher'?s.id+':'+m.findLast(x=>x.type==='user')?.id:''
  }
  const label=document.createElement('span'),track=document.createElement('span')
  const fill=document.createElement('span'),badge=document.createElement('span')
  el.style.textAlign='left'
  track.style.cssText='display:inline-block;width:min(30%,260px);height:5px;background:#8494aa40;border-radius:4px;overflow:hidden;margin:0 10px;vertical-align:middle'
  fill.style.cssText='display:block;height:100%;background:#60a5fa;transform-origin:left;transform:scaleX(0)'
  track.append(fill)
  el.append(label,track,badge)
  let frame,hide,cold=false,value=0,elapsed=0
  function reset(){
   clearTimeout(hide);cancelAnimationFrame(frame)
   cold=false;value=0;elapsed=0;el.style.display='none'
  }
  function paint(d,ready){
   cold=true
   const start=performance.now(),from=value
   const target=ready?100:Math.max(from,Math.min(99,Number(d.percent)||0))
   if(!ready)elapsed=d.elapsed
   label.textContent=ready?'模型已就绪':d.stage
   el.style.display='block'
   cancelAnimationFrame(frame)
   function draw(){
    const t=Math.min(1,(performance.now()-start)/(ready?350:1300))
    value=from+(target-from)*(1-(1-t)**(ready?3:1.4))
    fill.style.transform='scaleX('+value/100+')'
    fill.style.background=value===100?'#10b981':'#60a5fa'
    badge.textContent=Math.floor(value)+'% · '+elapsed+'s'
    if(t<1)frame=requestAnimationFrame(draw)
    else if(ready)hide=setTimeout(reset,1100)
   }
   draw()
  }
  async function tick(){
   if(disposed)return
   const id=active()||(cold&&active(true)===turn?turn:'')
   if(id!==turn){turn=id;epoch++;done=false;tries=0;reset()}
   if(!id||done||pending)return
   const tag=epoch
   pending=true
   try{
    const raw=await ctx.client.rpc(rpc).status({})
    if(disposed||tag!==epoch||active(true)!==id)return
    const d=raw?JSON.parse(raw):null
    if(d?.state==='ready'){
     done=true
     if(cold)paint(d,true)
    }else if(!active()||d?.state==='other'){done=true;reset()}
    else if(d?.state==='waking'){tries=0;paint(d,false)}
    else if(cold||++tries>=10){done=true;reset()}
   }catch{if(!disposed&&tag===epoch&&++tries>=3){done=true;reset()}}
   finally{pending=false}
  }
  const timer=setInterval(()=>void tick(),1250)
  onCleanup(()=>{disposed=true;clearInterval(timer);reset()})
  void tick()
  return el
 }})
}})
