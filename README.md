> [!IMPORTANT]
> **This is a fork of [rednafi/rexdiff](https://github.com/rednafi/rexdiff). The original author is [Redowan Delowar](https://github.com/rednafi).**
> Releases, updates and the Homebrew cask of this fork come from this repository.

<div align="center">
  <img src=".asset/logo.svg" alt="rexdiff logo" width="160">
  <h1>rexdiff</h1>
  <p>
    <i>Review what your coding agent changed, without leaving <a href="https://www.superlogical.com/rex">Rex</a>.</i><br>
    Think <a href="https://github.com/persiyanov/herdr-reviewr">herdr-reviewr</a>, but for Rex.
  </p>
  <p>
    <a href="https://github.com/mykhaliuk/rexdiff/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/mykhaliuk/rexdiff?style=flat-square&color=e8409a"></a>
    <a href="https://github.com/mykhaliuk/rexdiff/actions/workflows/ci.yml"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/mykhaliuk/rexdiff/ci.yml?branch=master&style=flat-square&label=ci"></a>
    <img alt="macOS" src="https://img.shields.io/badge/macOS-arm64%20%7C%20amd64-8b4cf7?style=flat-square">
    <a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/license-MIT-ff5a3c?style=flat-square"></a>
  </p>
  <br>
  <p>
    <b>
      <a href=".doc/user.md">User guide</a>
      &nbsp;·&nbsp;
      <a href=".doc/arch.md">Architecture</a>
      &nbsp;·&nbsp;
      <a href=".doc/dev.md">Development</a>
      &nbsp;·&nbsp;
      <a href=".doc/test.md">Tests</a>
    </b>
  </p>
</div>

<p align="center">
  <a href="https://github.com/user-attachments/assets/d56af0f9-e1ff-422d-b0e7-0e5afe3320ae">
    <img src=".asset/hero.png" alt="rexdiff beside a coding agent, with two review comments in the diff">
  </a>
  <br>
  <sub><a href="https://github.com/user-attachments/assets/d56af0f9-e1ff-422d-b0e7-0e5afe3320ae">Watch the demo</a></sub>
</p>

## Why

- The diff opens in a Rex pane beside the agent, so you don't switch apps.
- The last-turn scope shows only what the agent changed in its most recent turn.
- Press `s` and rexdiff pastes your comments into the agent's input, each with its file
  and line.

## Install

```sh
brew tap mykhaliuk/rexdiff https://github.com/mykhaliuk/rexdiff
brew trust mykhaliuk/rexdiff
brew install --cask rexdiff
rexdiff install
```

Then press <kbd>Shift</kbd>+<kbd>Cmd</kbd>+<kbd>R</kbd> next to an agent.

## Comments from an agent

A coding agent can comment in a running rexdiff, as you do, with
`rexdiff ctl`. The comments stay in that rexdiff only: you see them in the
diff, and you or the agent can change, remove or send them.

```sh
rexdiff ctl info                          # the repository and the changed files
rexdiff ctl add a.go:3-4 "Merge these lines."
rexdiff ctl add -old a.go:7 "Why remove this?"
rexdiff ctl list                          # the comments and their IDs
rexdiff ctl edit 1 "Merge these two lines."
rexdiff ctl edit -lines 5-6 1
rexdiff ctl rm 2
rexdiff ctl send -to agent                # as the send key
```

An agent can also open rexdiff itself, in a pane beside its own, and
comment at once: ctl waits up to `-wait` (10s) for rexdiff to start.

```sh
rex split -b "$REX_BLOCK" --focus=false --label rexdiff --cwd "$PWD" -- rexdiff --agent "$REX_BLOCK"
rexdiff ctl add a.go:3 "Check this."
```

Each command prints JSON. A text of `-` reads stdin. ctl selects the
rexdiff of the repository of the current directory; `-block` selects
another one. Run `rexdiff ctl -h` for all commands.
