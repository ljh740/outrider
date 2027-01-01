// Copyright (c) 2026 outrider contributors. MIT License, see LICENSE-outrider.
// 只折叠从别的 Core 返回本机的 hv 代理。来源标签仅影响展示，不能提供操作权限。
// 缺少原生目标、出现手工窗格或布局未就绪时，保留无法确认的内容。
export function hvReturns(spaces, panes, terminals) {
  const hidden = new Set(), sources = new Map();
  const live = new Map(terminals.filter(t => t.state === "live").map(t => [t.address, t]));
  const byTab = new Map();
  for (const p of panes) {
    if (!byTab.has(p.tab)) byTab.set(p.tab, []);
    byTab.get(p.tab).push(p.terminal);
  }
  const local = new Map();
  for (const s of spaces) {
    if (s.machine) continue;
    for (const tab of s.tabs) {
      for (const id of byTab.get(tab.id) ?? []) {
        if (id && live.has(id) && !id.includes("/")) local.set(id, s.id + "/" + tab.id);
      }
    }
  }
  for (const s of spaces) {
    if (!s.machine) continue;
    let whole = s.tabs.length > 0;
    for (const tab of s.tabs) {
      const ids = byTab.get(tab.id) ?? [];
      if (!ids.length || ids.length !== tab.panes) whole = false;
      for (const id of ids) {
        const t = live.get(id);
        const key = t?.labels?.["hv.mirror"];
        const args = t?.argv;
        const m = typeof key === "string" &&
          /^v1\/(sp[0-9a-f]{32}\/tb[0-9a-f]{32})\/(t[a-zA-Z0-9]+(?:,t[a-zA-Z0-9]+)*)$/.exec(key);
        if (!m || !id?.startsWith(s.machine + "/") || !Array.isArray(args) ||
            args[args.length - 3] !== "--bridge" || !/^[a-f0-9]{32}$/.test(args[args.length - 2]) ||
            !/^(?:.*\/)?hv$/.test(args[args.length - 4])) {
          whole = false;
          continue;
        }
        const targets = m[2].split(",");
        if (!targets.every(addr => local.get(addr) === m[1])) {
          whole = false;
          continue;
        }
        sources.set(id, targets);
      }
    }
    if (whole && !s.active) hidden.add(s.id);
  }
  return { hidden, sources };
}

export function visibleAgents(agents, spaces, panes, terminals) {
  const { sources } = hvReturns(spaces, panes, terminals);
  const native = new Set(agents.map(a => a.address));
  return agents.filter(a => !sources.get(a.address)?.every(addr => native.has(addr)));
}
