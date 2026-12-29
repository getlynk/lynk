# Ask an agent from an app

Give the agent a specific job. This one drafts a reply and leaves sending it to a person.

```sh
lynk task add draft --site shop --prompt - <<'END'
Draft a short reply to a customer about their order.
Use only the supplied facts. Point out anything the seller must check.
END
```

Publish the container again. The web service and other services using the site's env file get `LYNK_URL` and `LYNK_KEY`. For an app on a port, use `EnvironmentFile=%h/.local/share/lynk/sites/shop/app.env` in the systemd user service. With launchd, have the program load that file, for example with Node's `--env-file` and its absolute path. Restart the app. The file is private to your account.

## A Draft a reply button

In your Node server, put these routes behind the app's sign-in and CSRF checks. Here `app` uses Express with JSON bodies. Read the order from the signed-in person's account. Give each draft a stable key, unique across the site. Check that the person owns it on every request.

```js
async function ask(path, body) {
  const r = await fetch(process.env.LYNK_URL + path, {
    method: body ? 'POST' : 'GET',
    headers: { authorization: 'Bearer ' + process.env.LYNK_KEY, 'content-type': 'application/json' },
    body: body && JSON.stringify(body),
    redirect: 'error',
    signal: AbortSignal.timeout(60000)
  })
  if (!r.ok) throw Error('Could not check the draft. Try the same draft again.')
  return r.json()
}

app.post('/draft', async (req, res) => {
  const order = await req.user.order(req.body.id)
  if (!order) return res.sendStatus(404)
  const key = 'draft-' + order.id + '-' + order.version
  const start = await ask('/ask', {
    task: 'draft', key, say: 'Use a friendly tone.',
    data: { question: order.question, delivery: order.delivery }
  })
  const turn = start.status === 'failed' ? start :
    await ask('/ask/' + encodeURIComponent(key) + '?wait=45')
  res.set('Cache-Control', 'no-store').json(turn)
})
```

In the order page, call your own server. Repeating the POST with the same key is safe. Display the answer as plain text in an editable draft.

```html
<button type="button" id="draft" data-order="17">Draft a reply</button>
<a id="thread" hidden>Open thread</a>
<p id="state"></p>
<textarea id="reply" aria-label="Review the reply"></textarea>
<script type="module">
const button = document.querySelector('#draft')
const state = document.querySelector('#state')
const thread = document.querySelector('#thread')
button.onclick = async () => {
  button.disabled = true
  try {
    for (;;) {
      const r = await fetch('/draft', {
        method: 'POST', headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ id: button.dataset.order })
      })
      if (!r.ok) throw Error()
      const turn = await r.json()
      state.textContent = turn.problem || turn.status
      if (turn.link?.startsWith('t3-thread://')) {
        thread.href = turn.link
        thread.hidden = false
      }
      if (['waiting', 'running'].includes(turn.status)) continue
      if (turn.status === 'done' && turn.answer) {
        document.querySelector('#reply').value = turn.answer.text
        state.textContent = 'Read and edit the draft before sending.'
      }
      break
    }
  } catch {
    state.textContent = 'Could not check the draft. Try again.'
  } finally {
    button.disabled = false
  }
}
</script>
```

Keep the site key on the server. Never expose a general proxy to LYNK. The site key identifies the whole app. Never put personal details in the key or thread title. Limit who can use the button. Keep a separate, deliberate Send action.

## Continue or check

- `POST /ask` returns 202 with a key and status. `GET /ask/KEY?wait=50` waits up to 50 seconds. Each site can hold eight requests at once, including waits. Wrong credentials, sites, tasks and keys all give 404.
- To revise a draft, send `{task:'draft', key:'draft-17-b', after:'draft-17-a', say:'Make it shorter.'}` with the last key as `after`. The new key gets a new answer in the same thread. For `question`, open the thread, then reply the same way. Only one reply may continue each turn.
- `failed` gives a reason. A timeout stops LYNK accepting answers. The thread can still be working. `unconfirmed` means it may have started. Check T3 before using another key.
- The default shape is `{"text":"..."}`. Use `--shape FILE` for a self-contained JSON Schema. LYNK checks the shape when you save it and checks the submitted answer before accepting it. A valid shape does not guarantee accurate facts.
- Allow 200 KB each for data and answer, 10 KB for `say`, and 256 KB for a whole POST. Keys use up to 128 letters, digits or `._/-`. The hub forgets messages and answers 14 days after the turn ends and keys after 90 days. T3, the provider and existing backups have their own histories.
- Text tasks use Claude in a locked folder with only tool search and answer submission. Your own Claude instructions stay out of it. Claude Code can still add details such as the address of your account, so for a public site ask for a narrow shape, such as a category or a number, or read the answer before a visitor does. A full agent (`--kind agent --project shop`) can use tools and change files in a new worktree. Only private sites can ask for one. Keep untrusted material in `data`. A full agent takes `say` as an instruction.
- The default is 50 starts per task in 24 hours. Set `--a-day` and `--timeout` to change it. Text gets 20 minutes, an agent four hours. Repeat `--site` to give the entire list. Clear it with `lynk task set draft --site ''`. Use `lynk task stop draft` to pause new requests.

## From a cron or hook

Run the same task from a script. Use a new key for a new request and the same key on retries. Command keys are separate from every site's. Keep the answer out of cron and hook logs.

```sh
# draft.sh reads a private file prepared by the app.
set -eu
umask 077
lynk task run draft --key "morning-$(date +%F)" --data - --wait --json \
  < "$HOME/order.json" > "$HOME/draft.json"
```

```sh
lynk cron add morning-draft --when '0 8 * * *' --readme - -- sh draft.sh <<'END'
Prepare a draft from the day's order file. Save the reply for review.
If it fails, check the task and input file before running again.
END
```

Without `--wait` the command returns the key immediately. Use `lynk task show draft --key KEY --json` to read the result under `answer`. Without `--key`, `run` makes a key. Use `--after KEY --say 'Make it shorter'` to continue.
