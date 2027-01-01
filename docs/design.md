# How LYNK is built

One Go program, `lynk`, on every machine.

## Rules

- **Complete.** Everything here is part of the product. Nothing is left "for later", no stubs, no half features.
- **Linux and macOS alike.** Hub, crons and sites work on both. Use the standard library before a per-system tool. Put what differs in `_linux.go` and `_darwin.go`.
- **Every device on the tailnet may do everything.** No roles, approvals or locks between machines. What we do keep out is the internet:
  a published page, a public site and its containers must not reach the controls (see Network).
- **One pool.** No machine has a fixed job. Work goes to a machine that can do it and has the most room. No fixed orders.
- **Every button runs a command.** The page calls the same command an agent would, through `POST /api/run`. There is no second API for actions.
- **Nothing hidden.** What LYNK detects, decides and generates can be shown: why this machine, which route, which container, which file.
- `lynk NOUN VERB [NAME]`, no aliases. Nouns: project, env, db, server, simulator, site, artifact, cron, hook, work, task, posthog, runner, machine, disk, phone, admin. Exit codes 0 fine, 1 failed, 2 wrong usage, 3 needs attention.
- **T3's list of projects is the person's.** LYNK puts two things there: the owner's checkouts from `projects/`, and one project of its own, `Automations`, for all that it starts elsewhere. Its folder has the same Git origin on every machine, an address that leads nowhere, so T3 shows one row for all of them. Only `internal/t3` can register one. Any other folder that T3 needs is archived, so that the list does not show it.
- No Python. The page is plain JavaScript without a build step. No owner names, addresses or projects in the code; tests use made-up ones.
- Simple code. Few packages, few dependencies, comments only for what is surprising. Plain English in every message, and say what to do next.

## Processes

| Process | Where | Does |
|---|---|---|
| Daemon (`serve`) | every machine | the daemon: peers, reports, crons, upkeep, keys, projects, watching. On the hub also the page, the artifact store and the settings |
| Gateway (`gateway`) | every machine that shows something | Caddy, built in: HTTPS for the page and for sites. Separate, so that an update of the daemon does not cut traffic |

Both are user services: systemd user units with lingering, LaunchAgents on macOS. Cron jobs and GitHub jobs outlive a restart of the daemon.

## Network

- **Peers.** The daemon listens on the machine's tailnet address and on loopback, port 8940, plain HTTP inside Tailscale's encryption.
  Every request carries the **network key**, which a machine gets when it joins. There is no SSH between machines.
  `POST /run` runs a command there and streams what it prints. `GET /look?follow` streams what the machine looks like, `GET /settings?after=REV` waits for newer settings. Modules add their own paths to `Daemon.Mux`.
- **The page** is on the hub at `https://HOST:8445`, published content on `:8444`, another origin. Any device on the tailnet may use it, without signing in.
  One exception keeps containers out: a request that comes from a machine which hosts sites or runs GitHub jobs needs the network key or the cookie that `lynk admin open` sets.
  Writes need the header `X-Lynk: 1` and an Origin of the page itself.
- **While a simulator starts** its machine says so (`starting` in `Held`, and as the answer to `simulator pass`). Its card and its page then show a phone with a dark screen, and the page opens the simulator by itself once it can be used. It is one card from the moment it has a machine.
- **The small picture** of a simulator on its card is a JPEG through the hub, `GET /api/simulator/MACHINE/NAME`, a new one two seconds after the last while somebody looks. The hub takes only names of its machines there, because it sends the network key.
- **A simulator's picture** goes from the Mac, or from the Linux machine with an Android, to the browser itself, by WebTransport on a random UDP port of its tailnet address. The page asks for a pass with `simulator pass`: a token for one
  connection within 30 seconds, and the hash of the certificate the Mac made for it. The listener takes only requests with the Origin of the page, and is gone with the connection. For x86Sim on Linux the pass is only a link: its own server shows one iPhone, behind the site `simulators` of that machine. For Android the daemon itself translates between the messages of the Mac's engine and scrcpy's server, which it copies into the Android (`scrcpy.go`, `android_linux.go`). Only `/simulator/` may connect to other machines (its `connect-src`).
- **T3 Code** of each machine is on `https://HOST:8443`, tailnet only, with its own pairing. Browsers send cookies to every port of a machine, so the gateway keeps
  the sign-ins of the page and of T3 away from sites.
- **Hooks** are answered by the gateway process and by nothing else. The listener says which way in it is, never the request: port 8446 on the hook's machine for the tailnet,
  `hooks.BASE` on the gateway machine, and `127.0.0.1:8944` behind Tailscale Funnel on the machine and port that `network.yaml` names. A hook that is public answers on its own way in and the private one.
  Funnel runs as a foreground session, a child of the gateway: Tailscale refuses that on a port in use, and it ends with the gateway. LYNK never uses `--bg`, `reset` or `off`.
  The gateway checks the proof and passes the delivery on with a token that opens `POST /hook/deliver` and nothing else. The network key does not open that path.
- **Private sites** get `https://HOST:PORT` with the certificate Tailscale gives. **Public sites** get `https://NAME.BASE` through the one gateway machine,
  by an open port (Caddy gets the certificate) or a Cloudflare tunnel. The gateway passes on to the machine that has the site.

## Settings

A Git repository on the hub without a working folder, `~/.local/share/lynk/settings`: read from its newest commit, changed by one new commit. Every machine keeps a copy and works from it when the hub is away.
All writes go through `PUT /settings` with the revision they started from; an outdated one is refused with the difference.

```
network.yaml          name, hub, term, backup, owner, public domain, gateway, notifications, agents, telemetry, extensions
machines/NAME.yaml    address, always on, groups, disk settings, watched services, backup checks, process labels, note for agents
projects/NAME.yaml    repositories, install, services, database
sites/NAME.yaml       a permanent or temporary site and where it runs
crons/NAME.yaml       and crons/NAME.md, its readme
hooks/NAME.yaml       and hooks/NAME.md, its readme. Its secret is in the vault
tasks/NAME.yaml       and tasks/NAME.md, what an agent is told. What apps may ask for
posthog/NAME.yaml     a project at PostHog. Its key is in the vault
runners/NAME.yaml     whose GitHub jobs run here, and runners/NAME.Dockerfile, its own tools
agents/AGENTS.md      the owner's own rules for agents, added after the short part LYNK writes
agents/MACHINE.md     more of them, for one machine
skills/  bin/         the owner's own skills and scripts
```

In `machines/NAME.yaml`, the `disk:` block holds `auto`, `floor_gb`, `warn_gb`, `warm_days`, `freeze` and `mounts`. The machine's `keep` and `all_images` stay at the top level. Set them with `lynk disk set NAME`.

The owner's scripts, skills and the files beside a project (such as `projects/NAME.sql`) are also written to `~/.local/share/lynk/own/` on every machine.

Secrets never go there. Shared `.env` keys are in the **vault** on the hub, encrypted with the network's age key, which every machine has. So losing the hub loses no key.
Secrets of hooks and keys of PostHog are sealed records of their own there, `KIND/ID`, with a version. Removing one leaves an empty record. They are part of no `.env` file.

Whatever changes something that only the hub has (settings, vault, artifacts) is wrapped in `Daemon.BeginWrite`, so that the hub can stop changes while it moves to another machine.

Every machine reports its hub, term and settings revision. Moving or recovering raises the term. Machines with the network key follow the highest term they see. Two different hubs at the same term stop writes and report the conflict. A retiring hub archives its data for 30 days.

The old daemon owns the move and its write pause. Before it records a commit it may undo the move. After that it retries the same target and move ID. Explicit recovery on the waiting hub skips the term promised to the lost target. The target installs the checked folders on restart. See [recovery](store.md#losing-the-hub).
The vault repository is `~/.local/share/lynk/vault`, the artifact store `~/.local/share/lynk/artifacts`.

## Packages

| Package | Has |
|---|---|
| `cmd/lynk` | main: puts the modules together |
| `internal/cli` | the command table, parser, help, `--json`, `--on` |
| `internal/status` | fixes and suggestions from settings and machine reports, shared by the page and `admin status` |
| `internal/settings` | the files above as Go types, the repository on the hub, the copy elsewhere |
| `internal/node` | who this machine is, paths, peers, the daemon and what modules hook into |
| `internal/machine` | facts, groups, placement, join, doctor, services, update, watching |
| `internal/disk` | disk accounting, growth, guarded cleanup, sleep-safe schedule |
| `internal/cron` | schedules, runs, history, notifications |
| `internal/hook` | who may call, the ways in, Funnel, the queue and runs of hooks. Shares only the executor of a command with `cron` |
| `internal/work` | tasks for agents, each once: the ledger in the hub's database, receipts on the machine that starts the thread, isolated repositories |
| `internal/task` | what apps, crons and scripts may ask an agent for: the ledger with the answers, the locked desk, the door for sites |
| `internal/posthog` | questions to PostHog, without an opinion about the answer |
| `internal/simulator` | iOS and Android simulators: the queue on the hub, the ones LYNK made on each Mac, with x86Sim on Linux (`mac_linux.go`) or as Google's emulator on Linux (`android_linux.go`), the picture and touches for the page. `engine/` is Swift, compiled on the Mac |
| `internal/runner` | GitHub jobs: listening for them on the hub, one runner per job on a machine |
| `internal/site` | detection, plan, deploy, versions, gateway, domain setup, site data and its backup |
| `internal/project` | projects, vault and `.env` files, databases, dev servers |
| `internal/artifact` | store, viewers, converter, commands, MCP, delivery of asks, backup and recovery |
| `internal/page` | the page's HTTP side; `web/` is embedded |
| `internal/t3` | the only place that knows T3 Code |
| `internal/service` | background services on systemd and launchd |
| `internal/docker` | the one way to Docker |
| `internal/notify` | messages and failure agents, with T3 links and reasons in the local history and the `agents` report |
| `internal/telemetry` | counting use, unless switched off |
| `internal/testnet` | a network of several daemons on one computer, for tests |

A module exports `Commands() []cli.Command` and `Start(*node.Daemon)`; `cmd/lynk` puts them together. Modules use each other only through exported functions.
What a machine tells the others is one typed part per module: `machine.Facts`, `disk.Told`, `cron.Told`, `runner.Told`, `site.Told`, `project.Projects/Servers/Env/Databases`. The page reads those and the settings, and the small pictures of simulators, nothing else.

## The look of the page

One scale, as variables at the top of `web/style.css`. A new part uses these and brings no size, corner or colour of its own.

- **Text:** page title 24/32, section 15/22, row and text 14/20, secondary 13/18, small 12/16. Fields are 16/22 on touch, or Safari zooms in.
- **Controls:** `--h` for buttons, fields and menus, `--hs` for small buttons in rows. Both are larger on touch, at least 40 px. Icons are 16 in text and 18 in controls.
- **Space:** 4, 8, 12, 16, 24, 32.
- **A list** (`opens` and `row` in `network.js`): the whole row opens, with a name, one line of facts, the state in words and an arrow.
- **Cards** (`grid`) are for what one knows by its look: artifacts and simulators. A simulator has no detail page. Pressing its card opens the simulator itself, and `⋯` has the rest.
- **Servers** shows what somebody started, by kind. Apps, databases and parts of sites are folded away below (`beside`).
- **A detail page** (`detail`): the way back, the name, at most two actions and `⋯` for the rest, with removing last. Then the state with its reason, the facts, the runs, the settings.
- **States:** Running, Ready, Live, Waiting, Paused, Stopped, Done, Failed, Away, Needs a look.
- **On or off** is a switch that acts at once. **A dialog** (`editor`) has × at the top, and Cancel and a button with its verb at the bottom.
- **A problem** (`issues.js`) says what happened, since when, what it means, whether an agent is working or has looked, and what can be done, in words and not as a command. A new code in `internal/status` gets its story there.
- **Touch** (`pointer: coarse`): from 721 px on, a rail of sections (`.rail` in `pages.js`) takes the place of the sidebar, which opens from More. On the Home Screen of an open iPhone Duo iOS keeps a strip on the right for the clock, and the rail stands in it, below the clock (`.beside-clock`). From 900 px on, `PAIRED` lists in `network.js` stand beside the item that is open, each scrolling by itself, and a section shows its first problem or its first item at once. Narrower is one column. A mouse keeps the sidebar and one page. Rules for a narrow column ask the width of the column (`@container`), not of the window.
- **Nothing at the edge is a solid bar** on a touch screen. The rail is a dock of glass that floats, with search by itself below it. Its mark (`rail.js`) glides to the next section and follows a finger that slides along; letting go opens the section. The name of a page has no background: what scrolls under it blurs away, and the name gets smaller. That runs on the scrolling itself (`animation-timeline: scroll()`), without script.
- **A finger** gets an answer at once: one pressed look for everything, without a delay. `:hover` stands only inside `@media (hover: hover)`, or it sticks after a tap. What is often pressed doesn't move.
- **The tick:** Safari has no vibration for pages. Only its own `switch` field ticks, and only under a real finger, so `TICK` in `dom.js` lays a hidden one over buttons that do something. Rows and links have none.
- **Places** (`places.js`): going back, forward, folding and reloading keep how far down one was. An open dialog is one step of the history, so going back closes it.
- `index.html` lists every module as a script, not as `modulepreload`: Safari keeps preloaded files after an update and mixes old with new.

## Deliveries and work

A hook runs **at least once** for what it accepted, a work starts **at most once** by itself.

- The daemon of the hook's machine stores a delivery and the sender's id in one transaction of `Data/hooks/hooks.db` before the sender hears yes. A run is counted before it starts. One that was cut off runs a second time, then never again.
- What comes from outside is data: on standard input and in variables, never in a command line, a notice or a prompt. A hook failure sends no agent by itself. An agent sent by hand gets the command to read the log and treats it as outside information.
- The hub reserves key and daily allowance of a work in one transaction. The machine writes a receipt before it asks T3. If nobody can tell whether the thread started, the work is `unconfirmed`, and only a person or a script that says `retry` starts another.

## Apps

A site can ask LYNK for things, and LYNK can ask the site. Both use the **site key** (`site.Key`), worked out from the network key, the name and a salt in `sites/NAME.yaml`. It opens nothing else.

- The MCP tool `look` reads `status`, `site`, `cron`, `hook`, `server`, `work` or `disk`.
- **A site asks** at `https://HOST:8447`, on its own machine, answered by the gateway process: `Authorization: Bearer KEY`. The gateway checks that the key belongs to a live site on this machine and passes on with a token that opens `POST /task/site` and nothing else. The network key does not open that path, and the site key opens no other.
  `POST /ask` `{task, key, title, say, data, after}` answers 202 with `{key, status}`. `GET /ask/KEY?wait=SECONDS` answers `{key, status, thread, link, answer, problem}`. `status` is `waiting`, `running`, `question`, `done`, `failed` or `unconfirmed`. The same key never starts a second agent.
- **What it may ask** is a task: `tasks/NAME.yaml` names the sites. `kind: text` is a locked agent: no tools, no files, only an answer in the task's shape. `kind: agent` is a full agent in a project, and only a private site may ask for one. `data` is always marked as text from outside. `say` is what a person typed in the app; it counts as an instruction only for `kind: agent`.
- **A site learns its address and key** from `LYNK_URL` and `LYNK_KEY`: containers get them, and an app on a port reads them from `~/.local/share/lynk/sites/NAME/app.env`, mode 600.
- **LYNK asks a site** only on the host, at the site's own target: `GET /.lynk/tools` names lookups as `[{name, about, input}]`, `POST /.lynk/tools/NAME` answers one. Both carry the site key. The gateway answers `/.lynk/` with 404 to everyone else. A tool works after the owner allowed it, and only while the app still describes it the same way.
  Before a site has a key, only discovery may go without one. The first approval gives it a key. Tools only read. Agents see them in LYNK's MCP server (next to `publish`, `show` and `look`) as `SITE_TOOL` (site dashes stay, up to 64 characters total). Listing reads saved settings. Calls check the current declaration. What comes back is text from outside.
- **Who is asking.** A private site with `who: true` gets `X-Lynk-User`, `X-Lynk-Device`, `X-Lynk-Time` and `X-Lynk-Sign`, the hex HMAC-SHA256 with the site key over `time\nuser\ndevice\nMETHOD\nhost\npath-with-query`. The gateway always removes what a visitor sent under these names.
  It proves the device's Tailscale account, not who sits there. Requests from machines that run sites or GitHub jobs get none, because a container could have sent them. Never on a public site.

## Errors in JSON

`cli.Problem` adds `code`, `later` and `next` to `error`. `next` is a list of `{command, why, ask}`. `ask: true` means the command can destroy or take over something, so an agent asks the person first. See [the codes](../internal/cli/codes.go). Commands that worked can set `next` too. The CLI and daemon share these types through aliases. A peer sends the details in `X-Lynk-Problem` alongside a plain error body so older machines can still read it. `/run` streams the command’s own JSON.

## Machine groups

`sites crons databases runners heavy ios android backup`, each `auto`, `allow`, `prefer` or `deny` per machine. Facts are detected and never edited.
Eligible = the tools are there, and (`allow` or `prefer`, or `auto` and the default says yes). Defaults: sites, crons, databases, runners, heavy, backup on always-on machines; ios and android where the tools are.
Among eligible and reachable machines the one with the most free room wins; `prefer` breaks near ties. Placed work stays.

## Commands

Every one has `--json`. (on) means `--on MACHINE` runs it there. Reading commands work while other machines are away and say so.

| Noun | Verbs |
|---|---|
| project (on) | `ready [--fresh]` `list [--here]` `show [NAME]` `add REPO [--name] [--dir]` `set NAME …` `sync [--dry-run]` `rm NAME` (only from LYNK, never the files) |
| env (on) | `list` `set KEY` `share KEY…` `take KEY…` `keep KEY…` `local KEY…` `rm KEY…` `pull`, all with `--file` |
| db (on) | `list` `add [NAME] [--days]` `reset [NAME]` `start` `rm [NAME]` `refresh [--from] [--to]` |
| server (on) | `list` `show` `logs` `stop` `start` `move NAME MACHINE [--copy]` `rm` |
| simulator | `add NAME [--android] [--device] [--system] [--hours] [--on] [--mac] [--share] [--wait MINUTES]` `list` `keep NAME --hours N` `rm NAME [--force]` `open NAME` (on); hidden: `pass` |
| site | `publish NAME [FOLDER\|PORT\|OWNER/REPO[#REF]] [--dir PATH] [--trust] [--drop-data NAME] [--no-backup] [--on] [--dry-run] … [-- COMMAND]` `list` `show` `fix NAME` `logs` `env NAME [FILE\|-] [--ask] [--rm KEY]` `tools NAME [--allow TOOL] [--deny TOOL]` `call NAME TOOL [--data FILE\|-]` `public` `private` `keep` `set NAME [--who on\|off] [--drop-data NAME] [--no-backup] …` `rollback NAME [VERSION] [--drop-data NAME] [--no-backup]` `move NAME MACHINE [--gone] [--copy ID] [--skip-damaged] [--data HOST:INSIDE] [--wait-for MOUNT]` `stop` `start NAME [--drop-data NAME]` `backup NAME [--rm COPY]` `restore NAME [--copy ID] [--undo] [--on MACHINE] [--skip-damaged]` `clean NAME [--on MACHINE]` `rm NAME [--gone]` `domain [BASE] [--route port\|tunnel] [--gateway MACHINE]` |
| artifact | `publish list show read diff get rollback rename keep asks answer rm restore` |
| cron | `add NAME --when T --readme FILE [--on] [--zone] [--timeout] [--on-fail] [--missed] -- COMMAND` `set NAME …` `list` `show` `fix NAME` `logs` `run` `stop` `start` `move NAME MACHINE` `rm` |
| hook | `add NAME --readme FILE [--public] [--verify standard\|github\|url] [--only FIELD=VALUE] [--queue all\|latest] [--on] [--timeout] [--on-fail] [--secret-file] -- COMMAND` `set NAME … [--new-secret]` `public` `private` `list` `show NAME [--id]` `fix NAME` `logs NAME [--id]` `run NAME [--id \| --data FILE --header K:V]` `stop` `start` `move NAME MACHINE [--gone]` `rm` |
| work | `add KEY --project NAME --prompt FILE [--base REF \| --from KEY] [--model] [--on] [--isolated] [--then HOOK]` `list` `show KEY` `retry KEY` `rm KEY` |
| task | `add NAME --prompt FILE [--kind text\|agent] [--project NAME] [--shape FILE] [--model] [--site NAME]… [--a-day N] [--timeout]` `set NAME …` `list` `show NAME [--key]` `run NAME [--key KEY] [--say TEXT] [--data FILE\|-] [--after KEY] [--wait]` `stop` `start` `rm` |
| posthog | `add NAME --id N --key-file FILE [--region us\|eu \| --host URL]` `set` `list` `show` `query NAME [ENDPOINT] [--var K=V] [--sql FILE] [--fresh]` `rm` |
| runner | `add NAME [--repo OWNER/NAME\|ORGANISATION] [--label] [--on] [--system linux\|mac] [--arch] [--most] [--cores] [--memory] [--dockerfile FILE] [--docker on\|off] [--public yes\|no]` `set NAME …` `list` `show` `fix NAME` `logs NAME [--id]` `stop` `start` `rm NAME [--now]` |
| machine | `setup` `join HUB` `list` `show [NAME]` `set NAME …` `watch logs|run|fix|hide|unhide NAME` `doctor [NAME] [--fix]` `rm NAME` |
| disk | `list` `show [NAME] [--scan]` `clean (on) [--dry-run] [--tier safe\|moderate] [--only CATEGORY] [--yes]` `set NAME [--auto safe\|off] [--floor-gb N] [--warn-gb N] [--warm-days N] [--freeze SPEC] [--keep ITEM] [--all-images yes\|no] [--mount PATH]` `fix NAME` |
| phone | `send` `list` |
| admin | `status` (machines, fixes in order of severity and up to three suggestions, exit 3 for fixes) `open` `update [--back]` `agents` `settings [FILE] [--write\|--rm]` `history` `undo REV` `notify` `telemetry [on\|off]` `hub MACHINE` `backup` `recover` `uninstall` `mcp`; hidden: `serve` `gateway` and what modules need |

## Releases

`cmd/release VERSION` builds a release into `dist/`, and `.github/workflows/release.yml` runs it for a tag `vX.Y.Z`. Assets, all at `https://github.com/getlynk/lynk/releases/download/vX.Y.Z/`:

- `lynk-linux-amd64.gz`, `lynk-linux-arm64.gz`, `lynk-darwin-arm64.gz`, `lynk-darwin-amd64.gz`: the program alone. The page, skills and instructions are inside.
- `checksums.txt`: the first line `lynk vX.Y.Z`, then `SHA256  NAME` of each unpacked program and of each `.gz`.
- `checksums.txt.sig`: ed25519 signature of `checksums.txt`, base64. `node.PublicKey` checks it. An update refuses an older version unless a person asks to go back.
- `licenses.txt`: [NOTICE.md](../NOTICE.md) and the licence texts of all Go modules in the program.
- `install`: the install script. It checks the checksum, puts the program at `~/.local/bin/lynk` and runs `lynk machine setup`, or `lynk machine join HUB`.

The workflow builds the programs side by side, then waits for a person, signs and publishes. It needs the secret `LYNK_SIGNING_KEY` in the repository's `release` environment
and the repository variable `LYNK_PUBLIC_KEY`, both from `go run ./cmd/release key`, and for usage counts the repository variable `LYNK_POSTHOG_KEY`. Keep a copy of the signing key outside GitHub: without it, installed programs can't be updated any more.

The document converter is the image `ghcr.io/getlynk/lynk-convert:vX.Y.Z`, built from the same programs by `convert/build`, each half on a machine of its kind. GitHub makes a new package private: after the very first release, set it to public once.

## Working on it

- One owner per package. Types and function signatures in the first commit are the contract: add to them, don't rename or remove. A change that others must follow goes in the commit message under "Contract:".
- Tests: GitHub runs `gofmt`, `go vet` on Linux and macOS, cross-builds for `darwin/arm64` and `linux/arm64`, `go test -short ./...`, and `go test -race -short` on concurrent packages for both pull requests and `main` (under 90 seconds, with a duration limit). Use `internal/testnet` for more than one machine. Before a release, once, on a Linux machine with Docker: `go test -count=1 ./...`, then `LYNK_MACHINES=1 go test ./test/machines -count=1 -v -timeout 5m`, which walks install, join, a site, update and rollback, and uninstall on two Debian containers in under a minute (all release checks together under 3 minutes). Never touch the real `~/.config/lynk`, the running LYNK, or services and containers you did not start.
- A build with `GOOS=darwin GOARCH=arm64` and one with `GOOS=linux GOARCH=arm64` must pass, both with `CGO_ENABLED=0`.

## Setup

First machine: `curl -fsSL https://github.com/getlynk/lynk/releases/latest/download/install | sh` puts the program in place and runs `lynk machine setup`, a checklist that can stop and resume.
Next machine: the same line with `join HUB`, as shown on the page. The hub gives the network key and the vault to any device of the tailnet that asks
(not to containers, see Network), so there is no code to type and nothing to approve. Sites and crons need one always-on machine; until then they say so. With a single machine nothing backs up the hub: status says it under Next, not as a fault.
`lynk machine doctor` checks everything setup did, repairs what it can and names the rest.

Site settings record the source machine and folder or a Git repository, ref and folder. The site machine fetches the repository on each publish. Resolve ~/ on the machine that owns the path. Site show returns masked generated files and a list of backups. Env merges a file or stdin and removes keys with --rm. Domain prompts for missing choices in a terminal and returns DNS records and ports in JSON. Tokens can come from stdin. Removal reports what it kept.

Site backups save the version, settings and data. Seal keys with the vault when available. Reuse complete and interrupted copies, check a share of records each day and name damaged files on restore. A lost host can be replaced from the backup. Leave the site stopped if it needs missing keys.

One journal per site records staged, swapping, swapped or live. Reverse an interrupted swap. Finish a committed switch. Keep displaced files on each disk until site clean. Only show, logs and undo are available during recovery. Respect Compose stop_grace_period, defaulting to 60 seconds. Sites with host folders or backups keep data after expiry. A returning machine stops a site assigned elsewhere.

List backups from small summaries. Check the manifest checksum before using it. Check records during transfer. Copy to the destination disks while serving, then stop for the changes. Save a recovered site as stopped before starting it. Retained copies belong to the machine and survive removal of site settings. A local update cannot interrupt a transfer.

Site show JSON includes copies (machine, path, size, at, why) and state.progress (action, files, total_files, bytes, total_bytes, resumed). Sizes are in bytes.
