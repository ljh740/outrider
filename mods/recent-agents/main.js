// Copyright (c) 2026 outrider contributors. MIT License, see LICENSE.
import { View, div } from "gpui-kit";
import { v_flex, h_flex, InputState, Input, ScrollHandle } from "gpui-base";
import { agents, spaces, panes, terminals, machines, exec as appExec, checking, theme, props, closeOverlay as appCloseOverlay, run as appRun } from "herdr";
import { visibleAgents } from "./hv-return.js";

// 检查模式下，任何回调都不运行命令、不写数据。
const live = (f, idle) => (...args) => (checking() ? idle : f(...args));
const exec = live(appExec, Promise.resolve({ code: 1, stdout: "", stderr: "检查模式不运行命令" }));
const closeOverlay = live(appCloseOverlay);
const run = live(appRun);
const save = live((key, value) => localStorage.setItem(key, value));

const listedAgents = (all = terminals()) => visibleAgents(agents(), spaces(), panes(), all);


// 排序只看 Herdr 自带的状态与 since，保证打开即可用；对话时间只作补充显示。
const RANK = { done: 3, blocked: 2 };
const VERB = { done: "完成于", blocked: "等待", working: "运行" };

function ago(ms) {
  const seconds = Math.max(0, Math.floor((Date.now() - ms) / 1000));
  return seconds < 60 ? `${seconds} 秒` : seconds < 3600 ? `${Math.floor(seconds / 60)} 分钟` : seconds < 86400 ? `${Math.floor(seconds / 3600)} 小时` : `${Math.floor(seconds / 86400)} 天`;
}

function loadStamps() {
  try {
    const value = JSON.parse(localStorage.getItem("stamps") ?? "{}");
    return value && typeof value === "object" && !Array.isArray(value) ? value : {};
  } catch {
    return {};
  }
}

export default class RecentAgents extends View {
  init(_props, cx) {
    // 先用上次的对话时间，后台刷新后再覆盖。
    this.stamps = loadStamps();
    this.errors = [];
    this.loading = false;
    this.filter = "";
    this.at = 0;
    this.scroll = ScrollHandle.new();
    this.input = InputState.new({ placeholder: "搜索机器、工作区、tab 或 agent…" });
    this.input.on("change", (_e, cx) => { this.filter = this.input.value(); this.at = 0; this.scroll.scroll_to_item(0); cx.notify(); });
    this.input.on("submit", () => this.go(this.rows()[this.at]));
    this.handle = cx.focus_handle();
    if (checking()) return;
    this.input.focus();
    this.refresh(cx);
  }

  refresh(cx) {
    if (this.loading || checking()) return;
    this.loading = true;
    this.errors = [];
    cx.spawn(async (cx) => {
      try {
        const groups = new Map();
        const connected = new Set(machines().filter(m => m.layout === "ready").map(m => m.name));
        for (const agent of listedAgents()) {
          const machine = spaces().find(s => s.id === agent.space)?.machine ?? null;
          if (machine && !connected.has(machine)) continue;
          const id = machine ? agent.address.slice(machine.length + 1) : agent.address;
          if (!groups.has(machine)) groups.set(machine, []);
          groups.get(machine).push(id);
        }
        await Promise.all([...groups].map(async ([machine, ids]) => {
          try {
            let result;
            try {
              result = await exec("herdr-mods", ["activity", ...ids], { on: machine, timeout: 25000 });
            } catch (error) {
              throw new Error(`读不到对话时间，无法启动 herdr-mods（${String(error)}）`);
            }
            if (result.code !== 0) throw new Error(result.stderr || `退出码 ${result.code}`);
            for (const item of JSON.parse(result.stdout)) {
              this.stamps[machine ? `${machine}/${item.terminal}` : item.terminal] = item;
            }
          } catch (error) {
            this.errors.push(`${machine ?? "本机"}：${String(error)}`);
          }
        }));
        save("stamps", JSON.stringify(this.stamps));
      } catch (error) {
        this.errors.push(String(error));
      }
      this.loading = false;
      cx.notify();
    });
  }

  rows() {
    const text = this.filter.toLowerCase();
    return listedAgents().map(a => {
      const machine = spaces().find(s => s.id === a.space)?.machine ?? "本机";
      return { ...a, machine, stamp: this.stamps[a.address] };
    }).filter(a => [a.machine, a.space_name, a.tab_name, a.app, a.title].join(" ").toLowerCase().includes(text))
      .sort((a, b) => (RANK[b.status] ?? 0) - (RANK[a.status] ?? 0) || this.when(b) - this.when(a) || a.address.localeCompare(b.address));
  }

  go(row) {
    if (!row || !listedAgents().some(a => a.address === row.address)) return;
    run("agent.focus", { terminal: row.address });
    closeOverlay(props().overlay);
  }

  // 状态最后变化时间（毫秒）；旧 core 的远端 agent 可能缺 since，退回对话时间。
  when(row) {
    return row.since ?? (row.stamp?.timestamp ? row.stamp.timestamp * 1000 : 0);
  }

  age(row) {
    const at = this.when(row);
    if (!at) return "时间未知";
    const text = ago(at);
    return VERB[row.status] ? `${VERB[row.status]} ${text}${row.status === "done" ? "前" : ""}` : `${text}前`;
  }

  hint(row) {
    if (row.stamp?.timestamp) return `最后对话 ${ago(row.stamp.timestamp * 1000)}前 · ${row.address}`;
    return row.stamp?.reason ?? (this.loading ? `对话时间读取中… · ${row.address}` : row.address);
  }

  render() {
    const t = theme();
    const rows = this.rows();
    this.at = Math.max(0, Math.min(this.at, rows.length - 1));
    return v_flex().id("recent-agents").track_focus(this.handle).size_full().p(18).gap(10).text_size(13).bg(t.popover).text_color(t.foreground)
      .on_key_down((event, cx) => {
        if (event.key === "escape") { closeOverlay(props().overlay); return; }
        if (event.key === "down") this.at = (this.at + 1) % Math.max(1, rows.length);
        else if (event.key === "up") this.at = (this.at + rows.length - 1) % Math.max(1, rows.length);
        else return;
        this.scroll.scroll_to_item(this.at);
        cx.stop_propagation(); cx.notify();
      })
      .child(h_flex().items_center().gap(12)
        .child(div().flex_1().font_semibold().child("最近活动 · 完成优先"))
        .child(div().id("recent-refresh").cursor_pointer().text_color(t.accent).on_click((_e, cx) => this.refresh(cx)).child(this.loading ? "读取中…" : "刷新"))
        .child(div().id("recent-close").cursor_pointer().on_click(() => closeOverlay(props().overlay)).child("Esc")))
      .child(Input.new(this.input).w_full().h(34).text_color(t.foreground))
      .child(div().text_size(12).text_color(t.muted).child("未看完成 › 等待处理 › 其余按状态时间 · 悬停看最后对话时间 · ↑↓ 选择 · Enter 跳转"))
      // overflow_*_scrollbar 会包一层，flex 尺寸到不了外层；用 relative 容器 + absolute 滚动层（同官方 changes mod）。
      .child(div().flex_1().min_h(0).relative().child(v_flex().id("recent-list").absolute().inset_0().overflow_y_scroll().track_scroll(this.scroll)
        .children(rows.map((a, index) => h_flex().id(`recent-${a.address}`).h(34).flex_none().px(8).gap(10).items_center().rounded(5)
          .when(index === this.at, el => el.bg(t.selected))
          .hover(el => el.bg(t.hover)).cursor_pointer().on_click(() => this.go(a))
          .tooltip(this.hint(a))
          .child(div().w(14).text_color(t[a.status] ?? t.dim).child(a.status === "idle" ? "○" : "●"))
          .child(div().w(66).text_size(12).text_color(t.muted).child(a.machine))
          .child(div().flex_1().min_w(0).truncate().child(`${a.space_name} / ${a.title || a.tab_name} · ${a.app ?? "agent"}`))
          .child(div().w(110).flex_none().text_size(12).text_color(t.muted).child(this.age(a)))))))
      .when(rows.length === 0, el => el.child(div().py(16).child("没有匹配的 agent")))
      .child(div().text_size(12).text_color(t.dim).child(`${rows.length ? this.at + 1 : 0} / ${rows.length}`))
      .children(this.errors.map((message, index) => div().id(`error-${index}`).text_size(11).text_color(t.blocked).child(message)));
  }
}
