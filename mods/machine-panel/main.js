import { View, div } from "gpui-kit";
import { v_flex, h_flex } from "gpui-base";
import { hc as appHc, shared, setShared as appSetShared, checking, appHome, readTextFile as appReadTextFile, props, closeOverlay as appCloseOverlay, theme } from "herdr";

// 检查模式下，任何回调都不运行命令、不写数据。
const live = (f, idle) => (...args) => (checking() ? idle : f(...args));
const hc = live(appHc, Promise.resolve({ code: 1, stdout: "", stderr: "检查模式不运行命令" }));
const setShared = live(appSetShared);
const readTextFile = live(appReadTextFile, Promise.resolve(null));
const closeOverlay = live(appCloseOverlay);

const STORAGE = "machine-panel.targets";
const STATES = { connected: "已连接", connecting: "连接中", needs_login: "需要登录", disconnected: "连接中断" };

export default class MachinePanel extends View {
  init(_props, cx) {
    this.targets = [];
    this.live = [];
    this.busy = false;
    this.ready = false;
    this.error = "";
    if (!checking()) {
      this.refresh(cx);
      cx.timer.every(3000, (cx) => this.refresh(cx));
    }
  }

  async query() {
    const result = await hc(["machine", "ls", "--json"]);
    if (result.code !== 0) throw new Error(result.stderr || "读取连接失败");
    return JSON.parse(result.stdout).machines.filter(m => !m.temporary);
  }

  async load() {
    const live = await this.query();
    const seed = await readTextFile(`${appHome()}/machine-panel.json`);
    const known = [...(seed ? JSON.parse(seed).targets : []), ...(shared(STORAGE) ?? [])];
    const targets = new Map(known.map(m => [m.name, m]));
    // 连接列表只提供 via 布尔值，无法还原自定义命令，故不提供此类连接的移除开关。
    for (const m of live) {
      if (!m.via && m.target) targets.set(m.name, { name: m.name, target: m.target, session: m.session ?? null });
    }
    this.targets = [...targets.values()].sort((a, b) => a.name.localeCompare(b.name));
    this.live = live;
    if (JSON.stringify(shared(STORAGE) ?? []) !== JSON.stringify(this.targets)) setShared(STORAGE, this.targets);
    this.ready = true;
  }

  refresh(cx) {
    if (this.busy) return;
    this.busy = true;
    this.error = "";
    cx.spawn(async (cx) => {
      try { await this.load(); }
      catch (error) { this.ready = false; this.error = String(error); }
      this.busy = false;
      cx.notify();
    });
  }

  toggle(target, cx) {
    if (this.busy || !this.ready) return;
    this.busy = true;
    this.error = "";
    cx.spawn(async (cx) => {
      try {
        const current = (await this.query()).find(m => m.name === target.name);
        if (current && (current.via || current.target !== target.target || (current.session ?? null) !== (target.session ?? null))) {
          throw new Error("连接配置已改变，请刷新后再操作。");
        }
        // 先保存重连信息；移除 core profile 后仍能在面板里重新勾选。
        setShared(STORAGE, this.targets);
        const args = current
          ? ["machine", "rm", target.name, "--json"]
          : ["machine", "add", target.target, "--name", target.name, "--json", ...(target.session ? ["--session", target.session] : [])];
        const result = await hc(args);
        if (result.code !== 0) throw new Error(result.stderr || result.stdout || "连接操作失败");
        await this.load();
      } catch (error) {
        this.error = String(error);
        // 失败后不猜状态，刷新成功前禁止继续切换。
        this.ready = false;
      }
      this.busy = false;
      cx.notify();
    });
  }

  render() {
    const t = theme();
    return v_flex().id("machine-panel").w_full().p(20).gap(12).bg(t.popover).text_color(t.foreground).text_size(13)
      .child(h_flex().gap(12).items_center()
        .child(div().flex_1().font_semibold().text_size(16).child("机器连接"))
        .child(div().id("machine-refresh").text_color(t.accent).cursor_pointer().on_click((_e, cx) => this.refresh(cx)).child(this.busy ? "处理中…" : "刷新"))
        .child(div().id("machine-close").cursor_pointer().on_click(() => closeOverlay(props().overlay)).child("关闭")))
      .child(div().text_color(t.muted).child("勾选连接，取消勾选断开；远端终端和任务继续运行。"))
      .children(this.targets.map(target => {
        const current = this.live.find(m => m.name === target.name);
        const enabled = Boolean(current);
        const supported = !current?.via;
        return h_flex().id(`machine-${target.name}`).h(48).px(10).gap(12).items_center().rounded(6).bg(t.surface)
          .when(!this.busy && this.ready && supported, el => el.cursor_pointer().hover(s => s.bg(t.hover)))
          .on_click((_e, cx) => { if (supported) this.toggle(target, cx); })
          .child(div().text_size(20).text_color(enabled ? t.accent : t.muted).child(enabled ? "☑" : "☐"))
          .child(div().w(95).font_semibold().child(target.name))
          .child(div().flex_1().min_w(0).truncate().text_color(t.muted).child(target.target))
          .child(div().flex_none().text_color(current?.state === "connected" ? t.done : t.muted)
            .child(this.busy ? "处理中…" : !this.ready ? "状态待刷新" : !supported ? "自定义连接" : enabled ? STATES[current.state] ?? current.state : "已断开"));
      }))
      .when(this.ready && this.targets.length === 0, el => el.child(div().text_color(t.muted).child("暂无已保存的 SSH 目标。可先通过 App 添加机器。")))
      .when(Boolean(this.error), el => el.child(div().text_color(t.blocked).text_size(12).child(this.error)));
  }
}
