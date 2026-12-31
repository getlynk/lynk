# LYNK

T3 Code runs your coding agents. LYNK gives them the same projects, keys and databases on every computer you own, and a place to put what they build.

It is one command, `lynk`, that you and your agents share, and one private page that shows and controls the same things.

- **Projects** are on every machine, with their `.env` keys, packages and a database for each worktree.
- **Sites** get an https address: a folder, a container, a whole Compose stack or a dev server. Private by default, public on your own domain if you say so. You see every step from the address to the container.
- **Crons** run on a machine that can do it, with a readme each, their output kept, and an agent that looks when one fails.
- **Hooks** run a command when something arrives, such as a push at GitHub or a crash in PostHog. No domain needed.
- **Work** goes to an agent once, from a script, however many times the same problem is found.
- **GitHub Actions** jobs of the repositories you choose run on whichever machine has room, each in a fresh container, or on a Mac.
- **Artifacts** are what agents make for you, such as reports and documents, at a private link that keeps every version.
- **Machines** say what they are used for and how busy they are. Work goes where there is room.

Everything runs on your own computers. There is no LYNK account and no LYNK server.

## You need

- A computer that stays on, Linux or macOS: a server, a Mac mini, or a laptop that you leave on. Add more whenever you like. Until there are two, nothing keeps a second copy of your settings, keys and artifacts.
- [Tailscale](https://tailscale.com) on each, in one network. A free plan is enough.
- [T3 Code](https://t3.codes) on each. LYNK starts agents through it, and it notifies your phone.
- A GitHub account. Docker is needed only on machines that host containers or databases.

## Install

On the computer that stays on:

```sh
curl -fsSL https://github.com/getlynk/lynk/releases/latest/download/install | sh
```

It starts a checklist. You can leave it and go on later with `lynk machine setup`. At the end it opens the page, which shows the line for the next computer:

```sh
curl -fsSL https://github.com/getlynk/lynk/releases/latest/download/install | sh -s -- join YOUR-FIRST-COMPUTER
```

`lynk machine doctor` checks all of it again whenever something seems wrong.

## Use

Every command is `lynk NOUN VERB [NAME]`. `lynk` lists the nouns, `lynk cron` what crons can do, and `--help` works everywhere. Your agents learn about it by themselves: setup gives them short instructions and skills.

```sh
lynk project add you/shop                      # on every machine, ready to work in
lynk site publish shop ~/code/shop             # an https address for a week
lynk site domain example.com                   # guided: public sites on your domain
lynk cron add report --when "0 8 * * 1-5" --readme docs/report.md -- npm run report
lynk hook add deploy --public --verify github --readme docs/deploy.md -- ./deploy
lynk work add fix-login --project shop --prompt task.md   # an agent, in a worktree of its own
lynk runner add shop --repo you/shop           # its GitHub Actions jobs run on your machines
lynk disk list                                # free space on each machine
lynk artifact publish summary.html             # a private link that keeps every version
```

More: [set up](docs/setup.md), [sites](docs/sites.md), [crons](docs/crons.md), [hooks](docs/hooks.md), [work for agents](docs/work.md), [PostHog](docs/posthog.md), [GitHub Actions](docs/runners.md), [iOS and Android simulators](docs/simulators.md), [projects, keys and databases](docs/projects.md), [artifacts](docs/store.md), [running LYNK](docs/operations.md).

## Who can do what

Every device in your Tailscale network can use the page and every command, without signing in. Use a network of your own, and share only what you make public. Public sites, containers and published files are kept away from the controls. [How LYNK is built](docs/design.md) says how.

LYNK counts how it is used, such as the number of machines and sites, never names, paths, addresses or content. [Every event is listed](docs/telemetry.md), and `lynk admin telemetry off` stops it.

## Update and remove

`lynk admin update --all` updates every machine, `--back` returns to the version before. `lynk admin uninstall` removes LYNK from a machine and says what stays.

## Help build it

[AGENTS.md](AGENTS.md) has the rules for changes and [docs/design.md](docs/design.md) the design. Report a security problem privately through GitHub's "Report a vulnerability". LYNK is free software under the [MIT licence](LICENSE), and its page builds on [others' work](NOTICE.md).
