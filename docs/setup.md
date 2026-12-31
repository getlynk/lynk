# Set up

You need one computer that stays on. More can join at any time. Setup is a checklist on the screen: it looks at what is there, offers to run what is missing, and waits where only you can do something, such as signing in. Stop at any time and go on with `lynk machine setup`.

## The first computer

Take one that stays on. It becomes the **hub**: it has the page, the settings and the artifacts. You can move that to another computer later.

```sh
curl -fsSL https://github.com/getlynk/lynk/releases/latest/download/install | sh
```

| Step | Why | You |
|---|---|---|
| Tailscale | A private network between your computers, wherever they are | Sign in. In [its DNS settings](https://login.tailscale.com/admin/dns) turn on MagicDNS and HTTPS |
| Git and GitHub | Projects, and the history of your settings | Sign in |
| T3 Code | Runs your agents | Open its welcome page and sign in to at least one agent |
| Docker | Only where sites or databases will run | Allow your account to use it |
| Staying on | A sleeping computer runs no crons and shows no sites | Turn off sleep. On a laptop also what happens when the lid closes |

A laptop may count as always on, if you leave it on: `lynk machine set NAME --always-on yes`.

At the end the page opens. Its address is `https://YOUR-COMPUTER.YOUR-TAILNET.ts.net:8445`, and it works on every device in your Tailscale network, also your phone. `lynk admin open` opens it again.

## More computers

The page shows the line to run there, under **Add a machine**. It is the same line with the name of your hub:

```sh
curl -fsSL https://github.com/getlynk/lynk/releases/latest/download/install | sh -s -- join YOUR-HUB
```

Sites and crons work with one computer, as long as it stays on. A second one gives them more room and keeps a copy of what the hub has.

**With one computer there is no such copy.** If its disk dies, your settings, shared keys and artifacts are gone. Your projects are safe as far as they are pushed. After the second computer has joined, run `lynk admin backup` once.

## What each computer does

LYNK looks at every computer and works this out by itself. You can overrule it on the page or here:

```sh
lynk machine show studio                      # what it is, what it is used for, and why
lynk machine set studio --group sites=deny    # auto, allow, prefer or deny
lynk machine set studio --about "Use it for iOS builds. Sam works on it too"
```

| Group | By itself on |
|---|---|
| `sites`, `databases`, `runners` | always-on computers with Docker |
| `crons`, `heavy`, `backup` | always-on computers |
| `ios` | Macs with Xcode |
| `android` | computers with the Android tools, for builds and [simulators](simulators.md#android) |

Work goes to a computer in the group that has the most room. `prefer` wins when it is close. `--on NAME` in a command always wins.

## Something is wrong

`lynk machine doctor` checks everything that setup did and says what to do. `--fix` repairs what is safe to repair.

| It says | Do |
|---|---|
| a computer does not answer | Is it on, and connected in Tailscale? `lynk machine doctor` there says more |
| no certificate | Turn on HTTPS in Tailscale's DNS settings, then wait a minute |
| Docker is not available | Start Docker. After your account got access on Linux, restart the computer once |
| T3 Code is not running | `t3 service install` |

## Leaving a network

A computer removed from this network can run `lynk machine join HUB` again. To switch networks, use `lynk machine join HUB --replace`. LYNK keeps the previous identity, data and settings together in `~/.local/share/old-hub-DATE-…`. Move a hub that has other computers first.

An always-on Mac needs automatic login after a restart. With FileVault on, someone must unlock the Mac before its user services can start.

LYNK runs safe cleanup each night. Use `lynk disk` to see the commands and `lynk disk set NAME --auto off` to stop automatic cleanup. See [operations](operations.md) for what stays.
