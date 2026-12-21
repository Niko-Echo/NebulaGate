// node --test internal/remote/panel_motion_test.mjs
import test from 'node:test'
import assert from 'node:assert/strict'
import {readFileSync} from 'node:fs'
import vm from 'node:vm'

const script=readFileSync(new URL('./panel.html',import.meta.url),'utf8').split('<script>')[1].split('</script>')[0]
function panel(){
  let now=0, calls=0, next=0
  const frames=new Map(), nodes={}
  const el=id=>nodes[id]??={hidden:true,value:id==='fill'?0:'',after(){},replaceChildren(){}}
  const ctx=vm.createContext({
    document:{getElementById:el},performance:{now:()=>now},setInterval(fn,ms){assert.equal(ms,1000)},
    requestAnimationFrame(fn){frames.set(++next,fn);return next},
    cancelAnimationFrame(id){frames.delete(id)},confirm:()=>true,
    async fetch(){calls++;return {ok:true,json:async()=>({Host:'Windows',Models:[],Phase:'ok'})}}
  })
  vm.runInContext(script,ctx)
  return {ctx,el,calls:()=>calls,step(t){
    now=t
    const list=[...frames.values()]
    frames.clear()
    assert.ok(list.length<=1)
    list.forEach(fn=>fn(now))
    return el('fill').value
  }}
}
const waking=(p,e=0)=>({wake_state:'waking',wake_percent:p,wake_elapsed:e,wake_stage:'加载模型'})
test('sparse samples, direct ready, bounded hold and no polling by frames',()=>{
  const {ctx,step,el,calls}=panel()
  ctx.observe({wake_state:'ready',wake_percent:100})
  assert.ok(el('prog').hidden)
  ctx.observe(waking(15))
  assert.ok(step(900)>15&&step(950)<16)
  ctx.observe(waking(90,1))
  assert.ok(step(960)<20)
  assert.ok(step(1700)>80)
  ctx.observe({wake_state:'ready'})
  assert.ok(step(1900)<100)
  assert.equal(step(2050),100)
  ctx.observe({wake_state:'ready',wake_percent:100})
  assert.equal(step(3049),100)
  assert.equal(step(3050),0)
  assert.ok(el('prog').hidden)
  assert.equal(calls(),0)
})
test('new run, timeout, abort, credential changes and connection failure',async()=>{
  const {ctx,step,el}=panel()
  ctx.observe(waking(99,15))
  assert.ok(step(4500)<100)
  ctx.observe(waking(1))
  assert.equal(step(4501),1)
  ctx.observe({wake_state:'failed'})
  assert.ok(el('prog').hidden)
  ctx.observe(waking(25))
  step(10100)
  assert.ok(el('prog').hidden)
  ctx.observe(waking(40))
  el('k').oninput()
  assert.equal(step(10500),0)
  ctx.observe(waking(40))
  ctx.fetch=async()=>{throw Error('offline')}
  await ctx.run('status')
  assert.ok(el('prog').hidden)
})
test('manual load can finish between polls',async()=>{
  const {ctx,step}=panel()
  await ctx.run('load')
  ctx.observe({wake_state:'ready',wake_percent:100})
  assert.ok(step(175)>50&&step(175)<100)
  assert.equal(step(350),100)
  assert.equal(step(1350),0)
})
test('standby to confirmed remote completion; repeated ready stays hidden',()=>{
  const {ctx,step,el}=panel()
  ctx.observe({wake_state:'standby'})
  ctx.observe({wake_state:'ready',wake_percent:100})
  assert.ok(step(175)>50&&step(175)<100)
  assert.equal(step(350),100)
  assert.equal(step(1350),0)
  ctx.observe({wake_state:'ready',wake_percent:100})
  assert.ok(el('prog').hidden)
})
