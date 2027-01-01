import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import test from "node:test";
import {hvReturns, visibleAgents} from "../../mods/personal-spaces/hv-return.js";

const sid = "sp" + "a".repeat(32), tid = "tb" + "b".repeat(32);
function fixture() {
  const spaces = [
    {id: sid, name:"demo", machine:null, tabs:[{id:tid,panes:1}]},
    {id:"remote/s", name:"demo", machine:"remote", tabs:[{id:"remote/t",panes:1}]},
  ];
  const panes = [{terminal:"t1",tab:tid},{terminal:"remote/t1",tab:"remote/t"}];
  const local = {address:"t1",state:"live"};
  const proxy = {address:"remote/t1",state:"live",labels:{"hv.mirror":"v1/"+sid+"/"+tid+"/t1"},
    argv:["/opt/demo/bin/hv","--bridge","f".repeat(32),"0"]};
  const input=[spaces,panes,[local,proxy]];
  return {spaces,panes,local,proxy,result:()=>hvReturns(...input),list:(l)=>visibleAgents(l,...input)};
}

test("只隐藏远端代理，保留同名的原生会话",()=>{
  const f=fixture();
  assert.deepEqual([...f.result().hidden],["remote/s"]);
  assert.deepEqual(f.list([f.proxy,f.local]),[f.local]);
  assert.deepEqual(f.list([f.proxy]),[f.proxy]);
  f.proxy.argv=["hv","--bridge","f".repeat(32),"0"];
  assert.deepEqual([...f.result().hidden],["remote/s"]);
});
test("混合 Space、活动 Space 和额外窗格仍然可见",()=>{
  for (const mutate of [s=>s.tabs.push({id:"extra",panes:1}),s=>s.active=true,s=>s.tabs[0].panes=2]){
    const f=fixture();mutate(f.spaces[1]);
    assert.equal(f.result().hidden.size,0);
  }
});
test("来源不明、原生地址已移动、非 hv 程序和未接入的目标不折叠",()=>{
  for (const mutate of [
    f=>delete f.proxy.labels, f=>f.local.state="finished", f=>f.proxy.argv[0]="/opt/demo/bin/other",
    f=>f.proxy.labels["hv.mirror"]+=",t2", f=>f.spaces[0].machine="another",
    f=>f.panes[0].tab="other", f=>f.proxy.argv=[]
  ]) {
    const f=fixture();mutate(f);
    assert.equal(f.result().hidden.size,0);
    assert.equal(f.list([f.local,f.proxy]).length,2);
  }
});
test("三个独立加载的面板使用同一份过滤规则",()=>{
  const rules=["personal-spaces","personal-agents","recent-agents"].map(m=>
    readFileSync(new URL("../../mods/"+m+"/hv-return.js",import.meta.url),"utf8"));
  assert.equal(new Set(rules).size,1);
});
