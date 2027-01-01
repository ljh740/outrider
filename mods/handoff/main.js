// Handoff 台账面板：只读展示 Go CLI 的 JSON 输出，不复制业务状态机，不把 shared/localStorage 当台账。
import { View, div } from "gpui-kit";
import { v_flex, h_flex } from "gpui-base";
import { agents, machines, exec as appExec, checking, theme, props, closeOverlay as appCloseOverlay, run as appRun } from "herdr";

// 检查模式下，任何回调都不运行命令、不写数据。
const live = (f, idle) => (...args) => (checking() ? idle : f(...args));
const exec = live(appExec, Promise.resolve({ code: 1, stdout: "", stderr: "检查模式不运行命令" }));
const closeOverlay = live(appCloseOverlay);
const run = live(appRun);

const STATUS_TEXT = { queued: "排队", in_progress: "进行中", blocked: "受阻", awaiting_user: "待用户", done: "完成", dropped: "放弃" };

// checking() 下的演示数据：只用于 herdr-app check 渲染，不代表真实 UI 联调。
const DEMO_ACTOR = { id: "manual:demo", kind: "manual", name: "demo", verified: false };
const DEMO = {
  projects: [{ project_id: "pdemo", name: "demo-project", git_common_dir: "/demo/.git" }],
  tasks: [{
    task_id: "h-demo", kind: "handoff", title: "演示任务", status: "in_progress", open: true, needs_review: true,
    delivery: "received", last_sequence: 3, owner: DEMO_ACTOR, recipient: DEMO_ACTOR,
    latest_event: { seq: 3, kind: "result", actor: DEMO_ACTOR, created_at: "2026-01-01T00:00:00Z" },
  }],
};

export default class Handoff extends View {
  init(_props, cx) {
    this.bin = props()?.bin || "handoff";
    this.serviceBin = props()?.serviceBin || "ask-human";
    this.serviceBins = props()?.serviceBins || {};
    this.view = ["tasks", "messages", "approvals"].includes(props()?.view) ? props().view : "tasks";
    this.extraRows = [];
    // 隔离数据：stateDir 作用于本机，stateDirs 按机器名映射；未设置时用 CLI 默认状态根。
    this.stateDir = props()?.stateDir || null;
    this.stateDirs = props()?.stateDirs || {};
    this.machine = null; // null = 本机
    this.projects = [];
    this.projectId = null;
    this.box = "all"; // all | inbox | outbox
    this.openOnly = true;
    this.agentAddr = null; // inbox/outbox 的身份来源（live agent 地址）
    this.tasks = [];
    this.detail = null;
    this.selected = props()?.taskId || null;
    this.ids = {}; // actor id -> 已核验的 live agent 地址
    this.errors = [];
    this.loading = false;
    this.handle = cx.focus_handle();
    if (checking()) {
      this.projects = DEMO.projects;
      this.projectId = "pdemo";
      this.tasks = DEMO.tasks;
      return;
    }
    this.refresh(cx);
  }

  // 运行 CLI：失败时把结构化错误转成可读文本，不回退到其他数据源。
  stateArgs(machine) {
    const dir = machine === null ? this.stateDir : this.stateDirs[machine];
    return dir ? ["--state-dir", dir] : [];
  }

  async cli(args) {
    let r;
    try {
      r = await exec(this.bin, [...this.stateArgs(this.machine), ...args], { on: this.machine, timeout: 30000 });
    } catch (error) {
      throw new Error(`${this.bin} 无法在${this.machine ?? "本机"}启动：${String(error)}`);
    }
    let out;
    try { out = JSON.parse(r.stdout); } catch { throw new Error(`${this.bin} 输出非 JSON（退出码 ${r.code}）：${(r.stderr || r.stdout).slice(0, 300)}`); }
    if (r.code !== 0 || out.error) throw new Error(`${out.error?.code ?? "error"}：${out.error?.message ?? `退出码 ${r.code}`}`);
    return out;
  }

  machineOptions() {
    return [{ name: null, layout: "ready" }, ...machines().filter(m => m.name !== null)];
  }

  refresh(cx) {
    if (this.loading || checking()) return;
    const m = this.machineOptions().find(x => x.name === this.machine);
    if (!m || m.layout !== "ready") {
      this.errors = [`${this.machine ?? "本机"} 当前不可用（${m?.layout ?? "unknown"}），未读取台账`];
      this.tasks = []; this.detail = null;
      cx.notify();
      return;
    }
    this.loading = true;
    this.errors = [];
    this.tasks = []; this.extraRows = []; this.detail = null;
    cx.spawn(async (cx) => {
      try {
        if (this.view === "messages" || this.view === "approvals") {
          const data = await this.serviceCLI([this.view]);
          this.extraRows = data[this.view === "messages" ? "messages" : "requests"] || [];
          return;
        }
        this.projects = (await this.cli(["project", "list"])).projects;
        if (!this.projects.some(p => p.project_id === this.projectId)) this.projectId = this.projects[0]?.project_id ?? null;
        await this.verifyAgents();
        await this.loadTasks();
      } catch (error) {
        this.errors.push(String(error.message ?? error));
      } finally { this.loading = false; cx.notify(); }
    });
  }

  // 为每个 live agent 用 CLI 解析协作身份（core id + terminal + created_ms）；
  // 只有解析一致的地址才提供跳转，terminal 关闭或 id 复用时不会匹配。
  async verifyAgents() {
    this.ids = {};
    const live = agents();
    await Promise.all(live.map(async (a) => {
      try {
        const r = await exec(this.bin, ["identity", "--terminal", a.address], { timeout: 15000 });
        const id = JSON.parse(r.stdout)?.actor?.id;
        if (r.code === 0 && id) this.ids[id] = this.ids[id] === undefined ? a.address : null; // 重复则不提供跳转
      } catch { /* 无法核验的 agent 不提供跳转 */ }
    }));
  }

  actorIdFor(address) {
    return Object.keys(this.ids).find(id => this.ids[id] === address) ?? null;
  }

  async loadTasks() {
    this.tasks = []; this.detail = null;
    if (!this.projectId) return;
    const args = [this.box === "all" ? "list" : this.box, "--project", this.projectId];
    if (this.openOnly) args.push("--open");
    if (this.box !== "all") {
      const id = this.agentAddr && this.actorIdFor(this.agentAddr);
      if (!id) { this.errors.push("收件/发件需先选择一个已核验身份的 agent"); return; }
      args.push("--actor", id);
    }
    args.push("--limit", "200");
    this.tasks = (await this.cli(args)).tasks;
    if (this.selected && this.tasks.some(t => t.task_id === this.selected)) await this.loadDetail(this.selected);
    else this.selected = null;
  }

  async loadDetail(taskId) {
    this.selected = taskId;
    this.detail = (await this.cli(["show", taskId, "--project", this.projectId])).task;
  }

  act(cx, fn) {
    if (this.loading || checking()) return;
    this.loading = true;
    this.errors = [];
    cx.spawn(async (cx) => {
      try { await fn(); } catch (error) { this.errors.push(String(error.message ?? error)); }
      this.loading = false;
      cx.notify();
    });
  }

  label(actor) {
    if (!actor) return "?";
    const base = actor.terminal ? `${actor.machine ?? "?"}/${actor.terminal}${actor.name ? `(${actor.name})` : ""}` : actor.id;
    return actor.verified ? base : `${base} · 未验证`;
  }

  jumpTarget(actor) {
    const addr = actor && this.ids[actor.id];
    return addr && agents().some(a => a.address === addr) ? addr : null;
  }

  // 点击时再解析一次目标 terminal 的身份，只有仍与 actor.id 一致才跳转（防止刷新后 terminal 复用）。
  jump(cx, actor, addr) {
    this.act(cx, async () => {
      if (!agents().some(a => a.address === addr)) throw new Error(`${addr} 已不在 live agents 中，未跳转`);
      const r = await exec(this.bin, ["identity", "--terminal", addr], { timeout: 15000 });
      let id = null;
      try { id = JSON.parse(r.stdout)?.actor?.id ?? null; } catch { /* 视为无法核验 */ }
      if (r.code !== 0 || id !== actor.id) {
        delete this.ids[actor.id];
        throw new Error(`${addr} 当前身份与任务记录不一致（${id ?? "无法核验"}），未跳转`);
      }
      run("agent.focus", { terminal: addr });
      this.close();
    });
  }

  chip(id, text, active, onClick, t, disabled = false) {
    return div().id(id).px(8).py(3).rounded(4).text_size(12).flex_none()
      .bg(active ? t.selected : t.raised).text_color(disabled ? t.dim : t.foreground)
      .when(!disabled, el => el.cursor_pointer().hover(s => s.bg(t.hover)).on_click((_e, cx) => onClick(cx)))
      .child(text);
  }

  close() {
    if (props()?.overlay) closeOverlay(props().overlay);
  }

  render() {
    const t = theme();
    const live = agents();
    if (this.view !== "tasks") return this.extraView(t);
    return v_flex().id("handoff-root").track_focus(this.handle).size_full().p(14).gap(8).text_size(13)
      .bg(t.popover).text_color(t.foreground)
      .on_key_down((event, cx) => { if (event.key === "escape") { this.close(); cx.stop_propagation(); } })
      .child(h_flex().items_center().gap(8)
        .child(div().font_semibold().flex_none().child("Herdr 协作"))
        .child(h_flex().gap(4).flex_1().min_w(0).children(this.machineOptions().map((m, i) =>
          this.chip(`machine-${i}`, `${m.name ?? "本机"}${m.layout === "ready" ? "" : `（${m.layout === "loading" ? "连接中" : "离线"}）`}`,
            m.name === this.machine, (cx) => { this.machine = m.name; this.projectId = null; this.refresh(cx); }, t, m.layout !== "ready"))))
        .child(div().id("handoff-refresh").flex_none().cursor_pointer().text_color(t.accent).on_click((_e, cx) => this.refresh(cx))
          .child(this.loading ? "读取中…" : "刷新"))
        .when(!!props()?.overlay, el => el.child(div().id("handoff-close").flex_none().cursor_pointer().text_color(t.muted).on_click(() => this.close()).child("Esc"))))
      .child(this.viewNav(t))
      .child(h_flex().gap(4).items_center().overflow_x_scroll().id("handoff-projects")
        .child(div().text_color(t.muted).text_size(12).flex_none().child("项目"))
        .children(this.projects.map(p => this.chip(`project-${p.project_id}`, p.name, p.project_id === this.projectId,
          (cx) => { this.projectId = p.project_id; this.act(cx, () => this.loadTasks()); }, t)))
        .when(this.projects.length === 0, el => el.child(div().text_color(t.dim).text_size(12).child("没有已注册项目（handoff project resolve）"))))
      .child(h_flex().gap(4).items_center()
        .child(this.chip("box-all", "全部", this.box === "all", (cx) => { this.box = "all"; this.act(cx, () => this.loadTasks()); }, t))
        .child(this.chip("box-inbox", "收件", this.box === "inbox", (cx) => { this.box = "inbox"; this.act(cx, () => this.loadTasks()); }, t))
        .child(this.chip("box-outbox", "发件", this.box === "outbox", (cx) => { this.box = "outbox"; this.act(cx, () => this.loadTasks()); }, t))
        .child(div().w(12))
        .child(this.chip("open-only", this.openOnly ? "仅未结" : "含已结", true, (cx) => { this.openOnly = !this.openOnly; this.act(cx, () => this.loadTasks()); }, t))
        .when(this.box !== "all", el => el.child(div().w(12)).child(h_flex().gap(4).flex_1().min_w(0).overflow_x_scroll().id("handoff-agents")
          .children(live.map(a => this.chip(`agent-${a.address}`, `${a.address} ${a.title || a.app || ""}`.slice(0, 32), a.address === this.agentAddr,
            (cx) => { this.agentAddr = a.address; this.act(cx, () => this.loadTasks()); }, t, !this.actorIdFor(a.address)))))))
      .child(h_flex().flex_1().min_h(0).gap(10)
        .child(div().w(420).flex_none().h_full().relative()
          .child(v_flex().id("handoff-list").absolute().inset_0().overflow_y_scroll().gap(2)
            .children(this.tasks.map(task => this.row(task, t)))
            .when(this.tasks.length === 0, el => el.child(div().py(16).text_color(t.dim).child(this.loading ? "读取中…" : "没有任务")))))
        .child(div().flex_1().min_w(0).h_full().relative()
          .child(v_flex().id("handoff-detail").absolute().inset_0().overflow_y_scroll().gap(6)
            .child(div().flex_none().child(this.detailView(t))))))
      .children(this.errors.map((message, i) => div().id(`handoff-error-${i}`).text_size(12).text_color(t.blocked).child(message)));
  }

  viewNav(t) {
    return h_flex().gap(5).children([["tasks","任务"],["messages","消息"],["approvals","审批"]].map(([id,label]) =>
      this.chip(`view-${id}`,label,this.view===id,(cx)=>{if(this.loading)return;this.view=id;this.refresh(cx);},t)));
  }

  async serviceCLI(args) {
    const bin = this.serviceBins[this.machine] || this.serviceBin;
    const r = await exec(bin,args,{on:this.machine,timeout:30000});
    let data;
    try {data=JSON.parse(r.stdout);} catch {throw new Error(`服务输出无法解析（退出码 ${r.code}）`);}
    if (r.code !== 0 || data.status === "error") throw new Error(data.error || `服务退出码 ${r.code}`);
    return data;
  }

  extraView(t) {
    const hint = this.view === "approvals" ? "批准只授权申请范围，不代表操作已执行或任务已验收。" : "消息回报完成不代表业务任务已验收。";
    return v_flex().id("helper-extra").size_full().p(14).gap(10).text_size(13).bg(t.popover).text_color(t.foreground)
      .child(h_flex().gap(8).items_center().child(div().font_semibold().child("Herdr 协作"))
        .children(this.machineOptions().map((m,i)=>this.chip(`extra-machine-${i}`,m.name||"本机",m.name===this.machine,(cx)=>{this.machine=m.name;this.projectId=null;this.refresh(cx);},t,m.layout!=="ready")))
        .child(div().flex_1())
        .child(this.chip("extra-refresh",this.loading?"读取中…":"刷新",false,(cx)=>this.refresh(cx),t,this.loading)))
      .child(this.viewNav(t))
      .child(div().text_size(12).text_color(t.muted).child(hint))
      .child(div().flex_1().min_h(0).relative().child(v_flex().id("helper-extra-rows").absolute().inset_0().overflow_y_scroll().gap(8)
        .children(this.extraRows.map((row,i)=>v_flex().id(`extra-row-${i}`).flex_none().p(10).gap(4).rounded(5).bg(t.raised)
          .child(div().font_semibold().child(`${row.status || "未知"} · ${row.title || row.text || row.id || "记录"}`))
          .child(div().text_size(11).text_color(t.muted).child(row.request_id || row.id || ""))
          .when(!!row.detail,el=>el.child(div().child(row.detail)))
          .when(!!row.reply,el=>el.child(div().child(`回复：${row.reply}`)))))
        .when(this.extraRows.length===0,el=>el.child(div().text_color(t.muted).child(this.loading?"读取中…":"没有记录")))))
      .children(this.errors.map((message,i)=>div().id(`extra-error-${i}`).text_color(t.blocked).child(message)));
  }

  row(task, t) {
    const e = task.latest_event;
    return v_flex().id(`task-${task.task_id}`).flex_none().px(8).py(5).rounded(5).gap(2).cursor_pointer()
      .when(task.task_id === this.selected, el => el.bg(t.selected)).hover(el => el.bg(t.hover))
      .on_click((_e, cx) => this.act(cx, () => this.loadDetail(task.task_id)))
      .child(h_flex().gap(6).items_center()
        .child(div().flex_none().text_size(11).text_color(task.open ? t.working : t.dim).child(STATUS_TEXT[task.status] ?? task.status))
        .when(task.needs_review, el => el.child(div().flex_none().text_size(11).text_color(t.blocked).child("待验收")))
        .child(div().flex_1().min_w(0).truncate().child(task.title)))
      .child(div().text_size(11).text_color(t.muted).truncate().child(`${this.label(task.owner)} → ${this.label(task.recipient)} · 送达 ${task.delivery}`))
      .when(!!e, el => el.child(div().text_size(11).text_color(t.dim).truncate().child(`#${e.seq} ${e.kind} · ${this.label(e.actor)} · ${e.created_at}`)));
  }

  detailView(t) {
    const d = this.detail;
    if (!d) return div().text_color(t.dim).child("选择左侧任务查看详情与事件");
    const person = (role, actor) => {
      const target = this.jumpTarget(actor);
      return h_flex().gap(6).items_center()
        .child(div().w(54).flex_none().text_color(t.muted).child(role))
        .child(div().flex_1().min_w(0).truncate().child(this.label(actor)))
        .child(target
          ? div().id(`jump-${role}`).flex_none().cursor_pointer().text_color(t.accent).on_click((_e, cx) => this.jump(cx, actor, target)).child("跳转")
          : div().flex_none().text_size(11).text_color(t.dim).child("无法确认 live 对象"));
    };
    return v_flex().gap(6)
      .child(div().font_semibold().child(`${d.title}`))
      .child(div().text_size(12).text_color(t.muted).child(`${d.task_id} · ${d.kind} · ${STATUS_TEXT[d.status] ?? d.status}${d.needs_review ? " · 待 owner 验收" : ""} · 来源 ${d.source_kind}`))
      .child(person("owner", d.owner))
      .child(person("接收方", d.recipient))
      .child(div().p(8).rounded(4).bg(t.raised).text_size(12).child(d.request))
      .children((d.events ?? []).map(e => v_flex().id(`event-${e.seq}`).gap(1)
        .child(div().text_size(11).text_color(t.muted).child(`#${e.seq} ${e.kind} · ${this.label(e.actor)} · ${e.created_at}${e.source_kind ? ` · ${e.source_kind}` : ""}`))
        .when(!!e.body, el => el.child(div().text_size(12).child(e.body)))));
  }
}
