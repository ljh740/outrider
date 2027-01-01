// 加载真实面板源码，核对检查模式无副作用，以及主要操作的真实行为。
import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";
import test from "node:test";
import { names, open, settle, world } from "./stub.mjs";

const { panels } = JSON.parse(readFileSync(new URL("../../mods/panels.json", import.meta.url), "utf8"));

test("检查模式不运行命令、不写数据、不启动定时器", async () => {
  for (const name of Object.keys(panels)) {
    // 有真实感的数据：待迁移的置顶、未记录的状态、顺序不对的 worktree、旧颜色。
    const store = { pins: '["t1"]', changed: "{}" };
    for (const s of [store, {}]) {
      const g = world({ checking: true, store: s, shared: { "space.colors": { gone: "ansi1" } } });
      const view = await open(name);
      if (name === "personal-spaces") {
        const repo = JSON.stringify([null, "/repo/.git"]);
        view.git = { '[null,"/repo/a"]': { name: "a", repo, linked: false }, '[null,"/repo/b"]': { name: "b", branch: "x", repo, linked: true } };
        view.render(g.cx);
      }
      await settle();
      assert.deepEqual(names(g), [], name);
    }
  }
});

test("检查模式下触发全部点击回调也没有副作用", async () => {
  for (const name of Object.keys(panels)) {
    const machine = { name: "lab", target: "lab-host", session: null, state: "unreachable", why: 'a different core answers there ("x")' };
    const g = world({ checking: true, machines: [{ name: "lab", layout: "away" }] });
    const view = await open(name);
    Object.assign(view, { targets: [{ name: "lab", target: "lab-host", session: null }], ready: true, busy: false });
    if (name === "personal-spaces") Object.assign(view, { machines: [machine] });
    view.render(g.cx);
    assert.ok(g.clicks.length > 0, name);
    for (const click of [...g.clicks]) click({ click_count: 1, modifiers: {} }, g.cx);
    if (name === "personal-spaces") view.reconnect(machine, g.cx);
    if (name === "machine-panel") { view.refresh(g.cx); view.busy = false; view.ready = true; view.toggle(view.targets[0], g.cx); }
    await settle();
    assert.deepEqual(names(g), [], name);
  }
});

test("personal-spaces 重连前核对连接，已变化时不删除", async () => {
  const old = { name: "lab", id: "c1", target: "lab-host", session: null, via: false, temporary: false, state: "unreachable", why: 'a different core answers there ("x")' };
  const attempt = async (now, { removed = false, addFails = false } = {}) => {
    let live = now ? [now] : [];
    const g = world({ hc: async (args) => {
      if (args[1] === "rm") live = [];
      if (args[1] === "add" && addFails) return { code: 1, stdout: "", stderr: "offline" };
      return { code: 0, stdout: JSON.stringify({ machines: live }), stderr: "" };
    } });
    const view = await open("personal-spaces");
    await settle();
    if (removed) view.reconnecting.lab = { machine: old, removed: true };
    view.reconnect(old, g.cx);
    await settle();
    return { view, calls: g.calls.filter((c) => c[0] === "hc" && c[1][1] !== "ls").map((c) => c[1].slice(1, 3).join(" ")), told: names(g).includes("notify") };
  };
  assert.deepEqual((await attempt(old)).calls, ["rm lab", "add lab-host"]);
  for (const now of [{ ...old, temporary: true }, { ...old, target: "other" }, { ...old, session: "s" }, { ...old, via: true }, { ...old, id: "c2" },
    { ...old, why: 'a different core answers there ("y")' }, { ...old, state: "connected", why: null }, null]) {
    const { calls, told, view } = await attempt(now);
    assert.deepEqual(calls, [], JSON.stringify(now));
    assert.ok(told);
    assert.equal(view.reconnecting.lab, undefined);
  }
  // 已删除但添加失败：重试只添加。期间别人用了同一名称则停止。
  const failed = await attempt(old, { addFails: true });
  assert.deepEqual([failed.view.reconnecting.lab.removed, failed.view.reconnecting.lab.error], [true, "offline"]);
  assert.deepEqual((await attempt(null, { removed: true })).calls, ["add lab-host"]);
  assert.deepEqual((await attempt({ ...old, target: "other" }, { removed: true })).calls, []);
});

test("正常模式确实会产生这些调用，证明替身有效", async () => {
  const expected = {
    handoff: ["exec"],
    "machine-panel": ["hc", "readTextFile", "timer"],
    "recent-agents": ["exec", "localStorage.setItem"],
    "personal-agents": ["localStorage.setItem", "nextCommand", "run", "setAgentOrder", "timer"],
    "personal-spaces": ["hc", "run", "setShared", "timer"],
  };
  assert.deepEqual(Object.keys(expected).sort(), Object.keys(panels).sort());
  for (const [name, wanted] of Object.entries(expected)) {
    const g = world({ store: { pins: '["t1"]' } });
    const view = await open(name);
    if (name === "personal-spaces") {
      const repo = JSON.stringify([null, "/repo/.git"]);
      view.git = { '[null,"/repo/a"]': { name: "a", repo, linked: false }, '[null,"/repo/b"]': { name: "b", branch: "x", repo, linked: true } };
      view.render(g.cx);
    }
    await settle();
    for (const call of wanted) assert.ok(names(g).includes(call), `${name} 应调用 ${call}，实际 ${names(g)}`);
  }
});

test("machine-panel 只在点击时改动连接，配置变化时拒绝", async () => {
  let live = [{ name: "lab", target: "lab-host", session: null, state: "connected" }, { name: "sandbox", target: "x", temporary: true }];
  const g = world({ hc: async (args) => {
    if (args[1] === "rm") live = [];
    return { code: 0, stdout: JSON.stringify({ machines: live }), stderr: "" };
  } });
  const view = await open("machine-panel");
  await settle();
  const writes = () => g.calls.filter((c) => c[0] === "hc" && c[1][1] !== "ls").map((c) => c[1]);
  assert.deepEqual(writes(), []);
  assert.deepEqual(view.targets.map((t) => t.name), ["lab"]);
  view.toggle(view.targets[0], g.cx);
  await settle();
  assert.deepEqual(writes(), [["machine", "rm", "lab", "--json"]]);
  view.toggle(view.targets[0], g.cx);
  await settle();
  assert.deepEqual(writes()[1], ["machine", "add", "lab-host", "--name", "lab", "--json"]);
  live = [{ name: "lab", target: "other", session: null, state: "connected" }];
  view.toggle({ name: "lab", target: "lab-host", session: null }, g.cx);
  await settle();
  assert.equal(writes().length, 2);
  assert.match(view.error, /已改变/);
});

test("personal-agents 的快捷命令只选择仍在列表中的 agent", async () => {
  const queue = ["select-1", "latest-done", "select-9", "other"];
  const g = world({ nextCommand: () => (queue.length ? Promise.resolve(queue.shift()) : new Promise(() => {})) });
  await open("personal-agents");
  await settle();
  assert.deepEqual(g.calls.filter((c) => c[0] === "run").map((c) => c.slice(1)),
    [["agent.focus", { terminal: "t2" }], ["agent.focus", { terminal: "t2" }]]);
  assert.equal(g.calls.filter((c) => c[0] === "notify").length, 1);
});

test("recent-agents 在各台机器上用本机地址读取对话时间，读不到时只影响那一台", async () => {
  const g = world({ machines: [{ name: "lab", layout: "ready" }, { name: "old", layout: "ready" }], exec: async (program, args, { on }) => {
    if (on === "old") throw new Error("not found");
    return { code: 0, stdout: JSON.stringify(args.slice(1).map((terminal) => ({ terminal, timestamp: 1, reason: null }))), stderr: "" };
  } });
  for (const [space, machine] of [["far", "lab"], ["away", "old"]]) {
    g.spaces.push({ ...g.spaces[0], id: space, machine, tabs: [] });
    g.agents.push({ ...g.agents[0], address: `${machine}/t9`, space });
  }
  const view = await open("recent-agents");
  await settle();
  const runs = g.calls.filter((c) => c[0] === "exec").map(([, program, args, { on }]) => [on, program, args[0], args.slice(1).sort()]);
  assert.deepEqual(runs.sort((a, b) => String(a[0]).localeCompare(String(b[0]))),
    [["lab", "herdr-mods", "activity", ["t9"]], [null, "herdr-mods", "activity", ["t1", "t2"]], ["old", "herdr-mods", "activity", ["t9"]]]);
  assert.deepEqual(Object.keys(view.stamps).sort(), ["lab/t9", "t1", "t2"]);
  assert.equal(view.errors.length, 1);
  assert.match(view.errors[0], /^old：.*herdr-mods/);
});

test("面板目录与清单一致，许可和来源齐全", () => {
  const root = new URL("../../mods/", import.meta.url);
  const generated = new Set(["gpui-kit.d.ts", "herdr.d.ts", "jsconfig.json"]);
  const read = (f) => readFileSync(new URL(f, root), "utf8");
  const dirs = readdirSync(root, { withFileTypes: true }).filter((d) => d.isDirectory()).map((d) => d.name).sort();
  assert.deepEqual(dirs, Object.keys(panels).sort());
  const mit = read("../LICENSE");
  for (const [name, p] of Object.entries(panels)) {
    const files = readdirSync(new URL(name + "/", root)).filter((f) => !generated.has(f)).sort();
    assert.deepEqual(files, [...p.files].sort(), name);
    assert.equal(p.files.at(-1), "main.js", "入口必须最后写入");
    assert.equal(read(`${name}/${p.files.includes("LICENSE-outrider") ? "LICENSE-outrider" : "LICENSE"}`), mit);
  }
  for (const [name, version, upstream] of [["personal-agents", "0.1.16", "agents"], ["personal-spaces", "0.1.21", "spaces"]]) {
    assert.match(read(`${name}/LICENSE`), /Apache License\s+Version 2\.0/);
    assert.match(read(`${name}/main.js`).split("\n")[0], new RegExp(`Modified from the "${upstream}" panel of Herdr App v${version}`));
    assert.deepEqual(JSON.parse(read(`${name}/mod.json`)).cloned_from, { name: upstream, version });
    assert.match(read(`${name}/README.md`), /相对上游的修改/);
  }
  assert.equal(read("personal-agents/LICENSE"), read("personal-spaces/LICENSE"));
});
