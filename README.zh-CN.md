<p align="center">
  <img src="assets/hero.zh-CN.svg" alt="reviewer 在最近一次提交中发现崩溃，dev 修复，reviewer 再次检查" width="880">
</p>

<p align="center">
  <a href="https://github.com/ljh740/outrider/actions/workflows/ci.yml"><img src="https://github.com/ljh740/outrider/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/ljh740/outrider/releases/latest"><img src="https://img.shields.io/github/v/release/ljh740/outrider" alt="最新版本"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/ljh740/outrider" alt="MIT 许可"></a>
</p>

<p align="center">
  <a href="README.md">English</a> · 简体中文 &nbsp;|&nbsp;
  <a href="#安装">安装</a> ·
  <a href="#你可以这样说">你可以这样说</a> ·
  <a href="docs/README.md">文档</a>
</p>

agent 说它做完了。谁检查过？

Outrider 把你在 [Herdr](https://github.com/herdrdev/herdr-app) 里用的 agent 组成一个小团队：一个写，一个查，还可以有一个带队。你用平常的话跟它们说就行。每个成员都是真实的标签页，随时能点进去看，也能随时打断。

## 安装

打开 Claude Code、Codex 或其他 agent，把这句话发给它：

```text
读 https://raw.githubusercontent.com/ljh740/outrider/main/SETUP.md 帮我配置好
```

它会先看你的电脑，问清你需要什么，再列出要改的每个配置文件。你同意后才会写入。写进 agent 的规则和设置，以后随时可以撤掉。

<details>
<summary>我想自己装</summary>

```sh
curl -fsSL https://raw.githubusercontent.com/ljh740/outrider/main/install.sh | sh
hr setup
```

`hr setup` 会打开菜单，一步步带你选。只装其中一个、装指定版本或卸载，见[安装说明](docs/install.md)。

</details>

需要 macOS 或 Linux，并已安装 Herdr。

## 先花两分钟试试

配置时选上 reviewer 和 dev。然后在 Herdr 里随便找个有提交记录的项目，新开一个 agent，说：

> **你来当 reviewer，看一下最近一次提交。**

它会读代码、动手试，告诉你哪里真的会出问题，但不会改你的代码。如果找到了值得改的地方，接着说：

> **让 dev 改掉最重要的那条，改完你再检查一遍。**

空闲的 dev 会接手去改，没有 dev 就新开一个标签页。dev 正忙时会告诉你。改完后 reviewer 再查一遍，告诉你能不能用。改动不会自动提交，由你决定。

## 你可以这样说

**“你来当 lead，把登录流程重做一遍。”**<br>
lead 会安排分工，把活交出去，自己试过确实能用，才告诉你做好了。内置五张角色卡：lead、dev、reviewer、designer、advisor。每张都是一小段文字，可以[改成你自己的](guides/cards/README.md)。

**“把这个交给 dev，做完告诉我。”**<br>
每次交接都有记录：谁在做、做到哪、结果如何。关掉窗口、重启电脑，记录都还在。

**“看一下 lab 还剩多少磁盘空间。”**<br>
添加过的电脑和服务器，agent 可以直接上去干活。用的时候自动连上，连接会重复使用，闲下来自动断开。

**“发布之前，先让我在手机上点同意。”**<br>
消息会发到你自己的 Telegram Bot。你点了同意，才算批准。

## 放心用

- **做主的是你。** 角色只告诉 agent 该怎么做事，不会给它提交、发布或删除的权限。命令能不能执行，仍由你的客户端设置决定。
- **用多少装多少。** 可以只用其中一个工具。Claude Code 和 Codex 可以混着用，让不同的模型来检查，往往更容易发现问题。
- **数据在你自己手里。** 记录都保存在你自己的电脑上，没有 Outrider 账号，也没有我们的服务器。手机审批会经过 Telegram，你启用了才会用到。

## 了解更多

[全部文档](docs/README.md) · [反馈问题](https://github.com/ljh740/outrider/issues) · [参与开发](AGENTS.md)

---

<sub>Outrider 是赶牧群时骑马走在外围的人：探路、传话、照看走散的牲口。本项目独立开发，与 Herdr 官方没有关联，采用 [MIT 许可](LICENSE)。</sub>
