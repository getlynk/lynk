# Let agents look things up in an app

An app can offer a read-only lookup to every agent on the network. Only offer data you want all of them to see. Keep descriptions, schemas and examples free of secrets. They go in the settings and agents see them. For the other direction, see [asking an agent from an app](tasks.md).

## Try it on a port

Save this as `books.mjs`. It uses Node 22 or later, with no dependencies. It works before a key exists so you can publish it. Until it has a key it serves only the list and a greeting. It never accepts an unauthenticated lookup.

```js
import { createServer } from 'node:http'
import { createHmac, timingSafeEqual } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { homedir } from 'node:os'
import { parseEnv } from 'node:util'

const tools = [{
  name: 'stock',
  about: 'How many copies of a book are on the shelf?',
  input: {
    type: 'object',
    properties: { title: { type: 'string', maxLength: 100 } },
    required: ['title'],
    additionalProperties: false
  }
}]
const books = new Map([['Sailing', 3]])

function appKey() {
  if (process.env.LYNK_KEY) return process.env.LYNK_KEY
  try {
    const file = homedir() + '/.local/share/lynk/sites/books/app.env'
    return parseEnv(readFileSync(file, 'utf8')).LYNK_KEY
  } catch {
    return ''
  }
}

function same(value, expected) {
  const a = Buffer.from(value || '')
  const b = Buffer.from(expected)
  return a.length === b.length && timingSafeEqual(a, b)
}

function visitor(req, key) {
  const h = req.headers
  const user = h['x-lynk-user']
  const device = h['x-lynk-device']
  const time = h['x-lynk-time']
  if (!key || !user || !device || !/^\d+$/.test(time)) return
  if (Math.abs(Date.now() / 1000 - Number(time)) > 30) return
  const signed = [time, user, device, req.method, h.host, req.url].join('\n')
  const sign = createHmac('sha256', key).update(signed).digest('hex')
  if (same(h['x-lynk-sign'], sign)) return { user, device }
}

createServer(async (req, res) => {
  const key = appKey()
  res.setHeader('Content-Type', 'application/json')
  res.setHeader('Cache-Control', 'no-store')
  const send = (status, body) => res.writeHead(status).end(JSON.stringify(body))
  if (req.url === '/') return send(200, visitor(req, key) || { guest: true })

  const list = req.method === 'GET' && req.url === '/.lynk/tools'
  if (list && !key) return send(200, tools)
  if (!key || !same(req.headers.authorization, 'Bearer ' + key)) return send(401, {})
  if (list) return send(200, tools)
  if (req.method !== 'POST' || req.url !== '/.lynk/tools/stock') return send(404, {})
  try {
    let body = ''
    req.setEncoding('utf8')
    for await (const chunk of req) {
      body += chunk
      if (body.length > 4096) return send(413, {})
    }
    const { title } = JSON.parse(body)
    if (typeof title !== 'string' || title.length > 100) return send(400, {})
    send(200, { copies: books.get(title) || 0 })
  } catch {
    send(400, {})
  }
}).listen(3000, '127.0.0.1')
```

Start it with `node books.mjs`. In another terminal on that machine, run

```sh
lynk site publish books 3000
lynk site tools books
lynk site tools books --allow stock
printf '%s' '{"title":"Sailing"}' | lynk site call books stock --data -
lynk site set books --who on
```

The lookup returns `{"copies":3}`. Visit the private link from a personal device to see the signed identity. To remove access, use `lynk site tools books --deny stock` and `lynk site set books --who off`.

## The first request

LYNK contacts the app directly on its own machine. The site gateway hides `/.lynk/` from every visitor. Keep the port on loopback. Inside a container listen on all interfaces and let LYNK publish the port.

1. If the site has no key yet, let `GET /.lynk/tools` return the list alone without one. Never put private data there.
2. Allowing the first tool or turning on visitor identity gives the site a key. Containers get `LYNK_KEY` in their environment. A program on a port can read it from `~/.local/share/lynk/sites/NAME/app.env` on each request as above. If your app reads that file only at startup, restart it before the first call.
3. Once there is a key, check `Authorization: Bearer KEY` on both the list and the call. Always refuse a call without a key. Never log the header, key, input or answer.

Offer up to 30 lookups. Use ASCII letters, digits and underscores for names. Keep `SITE_TOOL` within 64 characters. A description can have 500 printable characters. Use a self-contained JSON Schema with `type: "object"` and printable strings, up to 8 KB. LYNK checks the input and posts the object to `/.lynk/tools/NAME`. Return JSON or text directly. Redirects fail. The whole lookup has 20 seconds. LYNK cuts answers at 100 KB.

## Visitor identity

On a private site, `--who on` signs ordinary requests and WebSocket upgrades. Check the signature even on loopback because another local program can reach the port. Use the key as text. Sign Unix seconds, account, device, method, host including port, and the exact request path with query, separated by a single newline with none at the end. Check the time too. The signature covers neither the body nor the uniqueness of a request.

The account belongs to the device. A tagged device, a slow or unavailable Tailscale, or a visit from a machine hosting sites or running GitHub jobs gives no identity. That includes a browser on the host itself. Decide what a guest may see. Turn identity off before making the site public.
