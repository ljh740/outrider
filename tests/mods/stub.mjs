// 以替身加载真实面板源码，记录所有命令、写入和定时器。不需要 Herdr App。
import { register } from "node:module";

const herdr = `
const g = new Proxy({}, { get: (_t, k) => globalThis.__herdr[k] }); // 每次取当前 world
const call = (name, value) => (...args) => { g.calls.push([name, ...args]); return typeof value === "function" ? value(...args) : value; };
export const checking = () => g.checking;
export const agents = () => g.agents, spaces = () => g.spaces, panes = () => g.panes, terminals = () => g.terminals, machines = () => g.machines;
export const focused = () => ({}), props = () => g.props, layout = () => ({ id: "root", children: [{ id: "sidebar", size: { px: 268 } }] });
export const window = () => ({ active: true, platform: "macos" }), appHome = () => "/app";
export const theme = () => new Proxy({}, { get: (_t, k) => (typeof k === "string" ? "#000000" : undefined) });
export const shared = (k) => g.shared[k];
export const setShared = call("setShared", (k, v) => { g.shared[k] = v; }), setAgentOrder = call("setAgentOrder"), run = call("run"), notify = call("notify");
export const openOverlay = call("openOverlay"), closeOverlay = call("closeOverlay"), writeTextFile = call("writeTextFile");
export const hc = call("hc", (a) => g.hc(a)), exec = call("exec", (...a) => g.exec(...a)), watchFolder = call("watchFolder", () => new Promise(() => {}));
export const readTextFile = call("readTextFile", async (p) => g.files?.[p] ?? null), nextCommand = call("nextCommand", () => g.nextCommand());
`;
// 元素是可无限链式调用的替身。when/children 等按真实参数执行，确保行内代码真的运行。
const kit = `
const el = () => { const t = function () {}; const p = new Proxy(t, { get: (_t, k) => {
  if (k === Symbol.toPrimitive) return () => "el";
  if (k === "then") return undefined;
  if (k === "when") return (c, f) => { if (c) f(p); return p; };
  if (k === "on_click") return (f) => { globalThis.__herdr.clicks.push(f); return p; };
  return () => p; } }); return p; };
export class View {}
export const div = el, image = el, svg = el, v_flex = el, h_flex = el;
export const ScrollHandle = { new: () => ({ scroll_to_item() {} }) };
export const InputState = { new: () => ({ on() {}, value: () => "", focus() {} }) };
export const Input = { new: el };
`;
const hooks = `
const src = ${JSON.stringify({ herdr, "gpui-kit": kit, "gpui-base": kit })};
export async function resolve(s, c, next) { return s in src ? { url: "stub:" + s, shortCircuit: true } : next(s, c); }
export async function load(u, c, next) {
  if (u.startsWith("stub:")) return { format: "module", source: src[u.slice(5)], shortCircuit: true };
  return next(u, u.includes("/mods/") && u.endsWith(".js") ? { ...c, format: "module" } : c);
}`;
register("data:text/javascript," + encodeURIComponent(hooks));

export function world(over = {}) {
  const spaces = ["b", "a"].map((id, i) => ({
    id, name: `space ${id}`, machine: null, folder: `/repo/${id}`, active: i === 0, status: "idle", tabs: [{ id: `tab-${id}`, name: "1", named: false, panes: 1 }],
  }));
  const agent = (address, status, tab, seq) => ({ address, status, tab: `tab-${tab}`, space: tab, space_name: `space ${tab}`, tab_name: "1", app: "codex", title: "", seq, since: seq, pane: `p-${address}`, program: { name: "codex", key: "codex", agent: true } });
  const g = {
    checking: false, calls: [], clicks: [], props: { overlay: "o" }, shared: {}, files: {}, spaces, machines: [],
    agents: [agent("t1", "idle", "a", 1), agent("t2", "done", "b", 2)],
    panes: [{ pane: "p-t1", tab: "tab-a", terminal: "t1", cwd: "/repo/a" }, { pane: "p-t2", tab: "tab-b", terminal: "t2", cwd: "/repo/b" }],
    terminals: ["t1", "t2"].map((address) => ({ address, state: "live", labels: {} })),
    hc: async () => ({ code: 0, stdout: '{"machines":[]}', stderr: "" }),
    exec: async () => ({ code: 0, stdout: "[]", stderr: "" }),
    nextCommand: () => new Promise(() => {}),
    ...over,
  };
  globalThis.__herdr = g;
  const store = new Map(Object.entries(over.store ?? {}));
  globalThis.localStorage = {
    getItem: (k) => store.get(k) ?? null,
    setItem: (k, v) => { g.calls.push(["localStorage.setItem", k]); store.set(k, v); },
    removeItem: (k) => { g.calls.push(["localStorage.removeItem", k]); store.delete(k); },
  };
  g.jobs = [];
  g.cx = {
    notify() {}, stop_propagation() {}, focus_handle: () => ({}), write_to_clipboard: (t) => g.calls.push(["clipboard", t]),
    spawn: (f) => g.jobs.push(f(g.cx)), timer: { every: (ms) => g.calls.push(["timer", ms]) },
  };
  return g;
}

export async function open(name) {
  const g = globalThis.__herdr;
  const { default: Panel } = await import(new URL(`../../mods/${name}/main.js`, import.meta.url));
  const view = new Panel();
  view.init(null, g.cx);
  view.render(g.cx);
  return view;
}
export const settle = () => new Promise((done) => setTimeout(done, 20));
export const names = (g) => [...new Set(g.calls.map((c) => c[0]))].sort();
