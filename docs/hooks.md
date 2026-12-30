# Hooks

A hook is a command that runs when something arrives: a push at GitHub, a crash in PostHog, a payment at Stripe, an alert from a device in your network. For what runs by the clock there are [crons](crons.md).

```sh
lynk hook add redeploy-shop --public --verify github --only ref=refs/heads/main --readme redeploy.md -- ./deploy
```

LYNK prints the address and the secret, once. Give both to the sender. Or **Create a hook** on the page.

- **The readme is required,** as for crons: what arrives, what the command does with it, what a failure means and how to fix it.
- **Where.** In the project folder you are in, on the machine with the most room, unless you say `--project`, `--dir` or `--on`.
- **One after the other.** What arrives during a run waits its turn. With `--queue latest` only the newest waits, which fits a deploy.

## Who can reach it

| | Address | |
|---|---|---|
| Normally | `https://MACHINE.TAILNET.ts.net:8446/NAME` | Only the devices in your Tailscale network, such as Gitea or Grafana |
| `--public`, with a domain | `https://hooks.example.com/NAME` | The domain of your [public sites](sites.md) |
| `--public`, without one | `https://MACHINE.TAILNET.ts.net/NAME` | Tailscale Funnel. No domain and no open port |

`lynk hook public NAME` and `lynk hook private NAME` change it later. A domain that you set up later changes no address: run `lynk hook public NAME` again when you want the hook there, and tell the sender.

**Funnel** needs your yes once. LYNK shows the link to Tailscale and saves nothing. Approve it and run the same command again. LYNK uses port 443, or 10000 if something else has 443 on that machine, and tells you: not every sender accepts another port. Only hooks are behind it. It never opens a port that something else uses, and the port closes when LYNK stops.

## Who may call it

| `--verify` | The sender | |
|---|---|---|
| `standard` | Signs by [Standard Webhooks](https://www.standardwebhooks.com), such as PostHog | Normal |
| `github` | Signs like GitHub, with `X-Hub-Signature-256` | At GitHub choose the content type `application/json` |
| `url` | Can't do either, such as Stripe, Sentry or Grafana | The address ends in a long random part. Treat it like a password |

Everything else gets the same "not found", whether the hook exists or not. `lynk hook show NAME` says how many were refused, and why the last one was.

With `url` your command can check the sender's own signature: it gets the body as it came, and that header. Keep the sender's key in the project's `.env`.

`--secret-file FILE` takes a secret that the sender made. `lynk hook set NAME --new-secret` makes a new one, and each earlier one stays good for a day.

## Only some of it

`--only FIELD=VALUE`, as often as you like. All must fit. A field is a path in the JSON body or `header.NAME`, and `*` stands for any text:

```sh
--only header.x-github-event=push --only "ref=refs/tags/*"
```

The sender hears yes, nothing runs, and `lynk hook show` counts what was left out and says why. For "ten times in five minutes" use the alerts of the sender, or let the command look and decide.

## What the command gets

- The body on its standard input.
- `LYNK_HOOK_ID`, and each header as a variable: `X-GitHub-Event` is `HOOK_X_GITHUB_EVENT`.

```sh
#!/bin/sh
branch=$(jq -r .ref)
```

**All of it comes from outside.** Quote variables, never put them into a command line, and don't hand the text to an agent as if you had written it. A valid signature proves who sent it, not that it is true.

**It can run twice** for one event, after a power cut or when a sender repeats without saying so. If only the runner of LYNK was killed, the first run can even still be going. Write the command so that this does no harm.

## When it goes wrong

You get a message, one an hour at most, with the name, the run and the exit code. Only `lynk hook fix NAME` sends an agent. It gets the command to read the log and treats the output as outside information. Follow the link to T3 Code. A failed command is not repeated by itself:

```sh
lynk hook show redeploy-shop             # state, refusals, the last 30 runs
lynk hook show redeploy-shop --id ID     # what arrived
lynk hook logs redeploy-shop --id ID     # what the command wrote
lynk hook run redeploy-shop --id ID      # once more
lynk hook run redeploy-shop --data push.json --header X-GitHub-Event:push
```

If the machine is off, or the hook is stopped, the sender hears "later". PostHog and Stripe try again, GitHub does not: there you press **Redeliver**. When nothing may be missed, let a cron look as well.

`lynk hook stop NAME` takes nothing more and runs nothing more. What waits stays, and `start` runs it. `lynk hook move NAME MACHINE` lets what waits finish first, `lynk hook rm NAME` does not run it, says how many there were and deletes what arrived. The list of runs and their output stay on the machine.

A body can have 5 MB. A hook keeps 1,000 waiting deliveries or 200 MB, and removes its oldest finished runs to make room. At most four hooks run at once on a machine, and they take turns.

## PostHog

New, returning or suddenly frequent errors:

1. `lynk hook add shop-errors --public --readme errors.md -- ./on-error`
2. In PostHog open the alerts of **Error tracking** and add one of the kind **HTTP Webhook**. If the guide only offers chat programs, switch to the traditional form.
3. Paste the address, and the secret under **Signing secret** with the format **Standard Webhooks**. Send a test.

For other events: **Data pipelines**, **Destinations**, **HTTP Webhook**, with the filters you want. The command can [ask PostHog](posthog.md) for more and [give the matter to an agent](work.md).
