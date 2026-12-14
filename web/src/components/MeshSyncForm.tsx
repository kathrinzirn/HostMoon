import { useState } from 'react';
import { apiFetch } from '../api';
import { GlassButton } from './ui/GlassPrimitives';

type Host = {id: string; name: string; kind: string; status: string};
type Report = {added: number; updated: number; removed: number; budget_skipped: number};
export function MeshSyncForm({hosts, onChanged}: {hosts: Host[]; onChanged: () => void}) {
  const [strategy, setStrategy] = useState('full');
  const [budget, setBudget] = useState('0');
  const [reps, setReps] = useState<string[]>([]);
  const [links, setLinks] = useState<{a: string; b: string}[]>([]);
  const [a, setA] = useState('');
  const [b, setB] = useState('');
  const [tcp, setTCP] = useState(false);
  const [reconcile, setReconcile] = useState(false);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState('');
  const nodes = hosts.filter(h => h.kind === 'agent' && h.status !== 'retired');
  const options = nodes.map(h => <option key={h.id} value={h.id}>{h.name}</option>);
  const names = new Map(nodes.map(h => [h.id, h.name]));
  const sync = async () => {
    setBusy(true); setResult('');
    try {
      const r = await apiFetch<Report>('/api/v1/network/mesh/sync', {method:'POST', body:JSON.stringify({
        strategy, include_tcp:tcp, max_per_source:Number(budget), reconcile,
        representatives:strategy === 'regional' ? reps : [], links:strategy === 'full' ? [] : links,
      })});
      setResult(`新增 ${r.added}，更新 ${r.updated}，移除 ${r.removed}，因预算跳过 ${r.budget_skipped}`);
      onChanged();
    } catch (e) { setResult(e instanceof Error ? e.message : '同步失败'); }
    finally {setBusy(false);}
  };
  return <details className="hm-card p-4 text-sm">
    <summary className="cursor-pointer font-semibold">节点互测策略</summary>
    <form className="mt-3 grid gap-3" onSubmit={e=>{e.preventDefault();void sync();}}>
      <label>探测范围 <select className="hm-input" value={strategy} onChange={e=>setStrategy(e.target.value)}>
        <option value="full">全网互测</option><option value="regional">区域内互测与跨区代表</option><option value="selected">指定链路</option>
      </select></label>
      {strategy === 'regional' && <label>跨区代表节点（可多选）<select className="hm-input w-full" multiple value={reps} onChange={e=>setReps(Array.from(e.target.selectedOptions,o=>o.value))}>{options}</select></label>}
      {strategy !== 'full' && <div className="space-y-2">
        <div className="flex flex-wrap items-center gap-2">
          <select aria-label="链路第一端" className="hm-input" value={a} onChange={e=>setA(e.target.value)}><option value="">第一端</option>{options}</select>
          <select aria-label="链路第二端" className="hm-input" value={b} onChange={e=>setB(e.target.value)}><option value="">第二端</option>{options}</select>
          <button type="button" className="hm-pill-btn px-3 py-1.5" disabled={!a||!b||a===b||links.some(p=>(p.a===a&&p.b===b)||(p.b===a&&p.a===b))} onClick={()=>setLinks([...links,{a,b}])}>添加链路</button>
        </div>
        {links.map((p,i)=><div key={p.a+p.b}>{names.get(p.a)} ↔ {names.get(p.b)} <button type="button" onClick={()=>setLinks(links.filter((_,j)=>j!==i))}>移除</button></div>)}
      </div>}
      <label>每源直连目标上限 <input className="hm-input w-24" required type="number" min="0" step="1" value={budget} onChange={e=>setBudget(e.target.value)}/>
        {budget && Number(budget) === 0 && <span className="ml-2 text-xs text-[var(--hm-muted)]">不限</span>}
      </label>
      <label><input type="checkbox" checked={tcp} onChange={e=>setTCP(e.target.checked)}/> 同时生成 TCP 探测</label>
      <label><input type="checkbox" checked={reconcile} onChange={e=>setReconcile(e.target.checked)}/> 移除范围外或超预算的自动互测目标</label>
      <div><GlassButton type="submit" size="sm" disabled={busy||(strategy==='selected'&&links.length===0)}>{busy?'同步中…':'应用互测策略'}</GlassButton></div>
      {result && <div role="status">{result}</div>}
    </form>
  </details>;
}
