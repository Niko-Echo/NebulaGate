import {get} from 'node:https'
import {readFile} from 'node:fs/promises'
import {homedir} from 'node:os'
import {join} from 'node:path'
const rpc={id:'nebulagate-wake',events:{},methods:{status:{input:{type:'object',additionalProperties:false},output:{type:'string'}}}}
export async function status(){
 try {
  const config=JSON.parse(await readFile(join(homedir(),'.config/opencode/opencode.json'),'utf8'))
  const s=config.providers.launcher.settings
  const url=s.baseURL.replace(/\/+$/,'')
  if(!/^https:\/\/[a-z0-9.-]+\.ts\.net\/v1$/i.test(url)||!s.apiKey||s.apiKey.startsWith('{'))return ''
  const d=await new Promise((resolve,reject)=>{
    const req=get(url+'/wake/status',{headers:{Authorization:'Bearer '+s.apiKey},agent:false,signal:AbortSignal.timeout(3000)},res=>{
     let body=''
     res.setEncoding('utf8')
     res.on('data',v=>{body+=v;if(body.length>16384)req.destroy(new Error('status too large'))})
     res.on('error',reject)
     res.on('end',()=>{try{resolve(res.statusCode===200?JSON.parse(body):{})}catch(e){reject(e)}})
    })
    req.on('error',reject)
  })
  if(d.schema!==1)return ''
  return JSON.stringify({state:['ready','waking','standby'].includes(d.state)?d.state:'other',stage:String(d.stage||'加载中').replace(/[\r\n]/g,'').slice(0,32),percent:Math.min(99,Math.max(0,Math.floor(+d.percent||0))),elapsed:Math.max(0,Math.floor(+d.elapsed||0))})
 }catch{return ''}
}
export default {id:rpc.id,async setup(ctx){
 const registration=await ctx.rpc.register(rpc,{status})
 return ()=>registration.dispose()
}}
