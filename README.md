<p align="center">
  <img src="assets/hero.svg" alt="A reviewer finds a crash in the latest commit, dev fixes it, and the reviewer checks the fix" width="880">
</p>

<p align="center">
  <a href="https://github.com/ljh740/outrider/actions/workflows/ci.yml"><img src="https://github.com/ljh740/outrider/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/ljh740/outrider/releases/latest"><img src="https://img.shields.io/github/v/release/ljh740/outrider" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/ljh740/outrider" alt="MIT license"></a>
</p>

<p align="center">
  English · <a href="README.zh-CN.md">简体中文</a> &nbsp;|&nbsp;
  <a href="#install">Install</a> ·
  <a href="#what-you-can-say">What you can say</a> ·
  <a href="docs/README.md">Docs</a>
</p>

Your coding agent says it's done. Who checked?

Outrider turns the agents you already run in [Herdr](https://github.com/herdrdev/herdr-app) into a small team. One writes, another reviews, and a third can run the whole job. You talk to them in plain sentences, and every teammate is a real tab you can open, read and interrupt.

## Install

Open Claude Code, Codex or another agent and paste this:

```text
Read https://raw.githubusercontent.com/ljh740/outrider/main/SETUP.md and set it up for me
```

It looks at your machine, asks what you need and shows every config file it wants to change. Nothing is written until you say yes, and the rules and settings it adds to your agents can be removed at any time.

<details>
<summary>Install it yourself</summary>

```sh
curl -fsSL https://raw.githubusercontent.com/ljh740/outrider/main/install.sh | sh
hr setup
```

`hr setup` opens a menu and walks you through it. See [Install](docs/install.md) for single tools, other versions and uninstalling.

</details>

Needs macOS or Linux with Herdr installed.

## Your first two minutes

Pick the reviewer and dev roles during setup. Then, in Herdr, open a new agent in any project with a commit in it:

> **You are the reviewer. Take a look at the latest commit.**

It reads, runs what it can and tells you what would actually break. It does not touch your code. If it finds something worth fixing:

> **Have dev fix the most important one, then check it again.**

An idle dev tab picks up the work, or a new one opens if there isn't one. If dev is busy, you'll be told. The reviewer checks the fix and comes back with a verdict. Your changes stay uncommitted until you decide.

## What you can say

**"You are the lead. Rework the login flow."**<br>
The lead plans the work, hands it out, and tries the result itself before telling you it's ready. Five role cards are included: lead, dev, reviewer, designer and advisor. They are short text files you can [make your own](guides/cards/README.md).

**"Give this to dev and tell me when it's done."**<br>
Every handoff is recorded: who has it, how far it got, what came back. Close the window or restart your computer, and the record is still there.

**"How much disk is left on lab?"**<br>
Your agent can work on your other computers and servers once you have added them. It connects when needed, reuses the connection, and closes it when it goes quiet.

**"Ask me on my phone before you publish."**<br>
The question goes to your own Telegram bot. Until you tap yes, it isn't approved.

## Good to know

- **You stay in charge.** Roles tell agents how to work. They never grant permission to commit, publish or delete. What an agent may run is still up to your client settings.
- **No lock-in.** Use one tool or all of them. Mix Claude Code and Codex in the same team; a reviewer on a different model often catches more.
- **Your data stays with you.** Records are kept on your own machines. There is no Outrider account or server. Phone approvals go through Telegram, and only if you turn them on.
- **Chinese first, for now.** Menus and detailed docs are in Chinese. Agents can read them and explain them in your language.

## Learn more

[All docs](docs/README.md) · [Report a problem](https://github.com/ljh740/outrider/issues) · [Contribute](AGENTS.md)

---

<sub>An outrider rides at the edge of the herd, scouting ahead, carrying messages and looking after strays. Outrider is an independent project, not affiliated with Herdr. [MIT license](LICENSE).</sub>
