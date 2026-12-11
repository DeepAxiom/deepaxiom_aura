# Quick start

From nothing to a running node with an Expertise connected, in three terminals.
Every command here has been run end to end on a clean machine.

[Versión en español](QUICKSTART-ES.md) · [Full guide](GUIDE.md) · [README](README.md)

**Only want to see it run?** `aura demo` needs nothing but the binary — a node, its
standby and hundreds of sessions under attack, measured on your machine. See
[the README](README.md#run-both-yourself).

**You need:** Python 3.11+ for the Expertises, and Go 1.26+ only if you build the
kernel instead of downloading it. No CGO, no Docker, no database, no account.

---

## 1 · Get the node and start it

Either install the signed binary of the
[v0.5.0 release](https://github.com/DeepAxiom/deepaxiom_aura/releases/tag/v0.5.0) for your platform.
The installer checks it against the release's checksums, and
[Verifying a release](SECURITY.md#verifying-a-release) is how to check the rest
by hand. From the root of a clone, this puts it where the rest of this page
expects it:

```bash
curl -fsSL https://raw.githubusercontent.com/DeepAxiom/deepaxiom_aura/main/scripts/install.sh | AURA_INSTALL_DIR=kernel sh
./kernel/aura up
```

Or build it, which is what the rest of this page assumes for paths:

```bash
cd kernel
go build -o aura ./cmd/aura
./aura up
```

It prints a banner. Two lines from it matter:

```
  ui        http://localhost:9080
  open      http://localhost:9080/#token=FM-cEnU-zwwENsS0iBb3Xy2SeQ...
```

**Open the `open` URL in a browser.** That is the control plane. It opens on
**Studio**, which is where you build a graph, run one, and talk to it — the
canvas, the conversation panel and the live activity are one screen. Expertises,
projections, graphs, sessions and the full reference are beside it. The token rides in the fragment because browsers
never send a fragment to a server, so it stays out of access logs; the page
stores it and strips it from the address bar.

The node binds `127.0.0.1` and writes its token to `~/.aura/node.token`. Leave
this terminal running.

---

## 2 · Connect an Expertise

**A fresh node has an empty catalogue.** `aura up` is the kernel and no Expertises:
Expertises are separate processes that connect *to* it. Nothing will run until one
does.

It does ship four graphs — `echo`, `chat`, `plan` and `voice` — so there is
something to point an Expertise at on the first run. That is why Studio's live rail
has rows in it before you have drawn anything, and why the command in step 3
names `echo` without registering it first. Graphs are seeded; the catalogue of
Expertises is not.

```bash
cd expertise/echo
PYTHONPATH=../../sdk/python/src python main.py
```

You should see `registered:` in the output. No token setup — the SDK reads
`~/.aura/node.token` the same way the CLI does.

> Run it from the Expertise's own directory. The SDK loads `expertise.yaml` from the
> working directory, so starting it from the repo root cannot find the manifest.

Leave this terminal running too.

---

## 3 · Talk to it

```bash
./kernel/aura status
```

```
{"ir":"1","ledger":{"entries":0,"checkpoints":0,"node_pubkey":"WbdYKmKq..."},
 "mode":"local","node":"node-7756537dd0bc60ef","ok":true,"protocol":"1"}
skills connected: 1
  · example/logical/echo                     logical    logical.echo
```

The JSON line is `/healthz` verbatim; the list under it needs your token, which
is why `status` prints one and then the other. For "is it up" alone — a probe, a
CI step, a shell loop — use `aura ready`, which needs no credential and answers
with an exit code:

```bash
./kernel/aura ready        # exit 0 once the store, ledger and registry are usable
```

```bash
./kernel/aura chat --graph echo "hello aura"
```

```
hello aura
```

That round trip went client → kernel → graph executor → Expertise → back, over a
WebSocket, with every envelope durably logged before it was acknowledged.

---

## What to do next

| | |
|---|---|
| **Draw a graph** | Open the **Canvas** view. Drag an Expertise from the palette, wire `client.text_out` to its input, and register it. |
| **Read the reference** | The **Reference** view has every command, all five contracts, every schema — offline, no network. |
| **Put your own app behind it** | [`examples/expose-app/`](examples/expose-app/) is six lines: expose two existing functions, mark one `write: true`, and the kernel gates and seals it. |
| **Guard an agent you already run** | `aura guard --config claude_desktop_config.json` puts your MCP servers behind a checkpoint. No runtime to stand up. |
| **See what was sealed** | `aura verify` recomputes the ledger's hash chain and signatures from the database file alone, with no kernel running. |
| **Publish an Expertise** | `aura add <org/cat/name> --registry https://registry.deepaxiom.com` installs from the public registry after verifying hash and signature. Publishing needs a publisher credential in the URL (`https://publisher:PASS@registry.deepaxiom.com`), issued on request — see [the README](README.md#a-registry-you-host-and-expertise-you-own). Studio, the web front for it, is at `studio.deepaxiom.com`. |

---

## Things that will bite you

**Flags go before the message.**

```bash
./kernel/aura chat --graph echo "hello"    # yes
./kernel/aura chat "hello" --graph echo    # the flag is ignored
```

**`aura chat` without `--graph` uses the `chat` graph, which needs an LLM.**
Without one it fails with `no connected Expertise provides capability
"cognitive.llm.chat"`. Start [`Expertises/llm-chat/`](expertise/llm-chat/) for that —
it downloads a model. The `echo` graph is the one that works cold.

**Windows PowerShell** uses different syntax for environment variables:

```powershell
$env:PYTHONPATH = "../../sdk/python/src"; python main.py
```

**Nothing happens / `skills connected: 0`.** Check the Expertise's terminal. If it
says `401`, it could not find a credential — see below. If it says
`ConnectionRefused`, the node is not up.

---

## Credentials, in one paragraph

A node mints a bearer token and every route is behind it, `/ws/skill`
included. The CLI and both SDKs look in the same two places, in order:
`AURA_TOKEN`, then `~/.aura/node.token`. Same user, same machine, default data
directory — nothing to configure.

You only need to think about it when one of those is not true:

```bash
# the node keeps its data elsewhere
./aura up --data /srv/aura
export AURA_TOKEN=$(cat /srv/aura/node.token)

# or, for a single-user machine you do not want to think about at all
./aura up --no-auth
```

`--no-auth` is loopback-only and prints a warning. It is fine for local
development and wrong for anything else — see
[Security model](GUIDE.md#security-model).

---

## Running it as a service

```bash
docker compose up
```

One kernel, a persistent named volume, and the strict policy in
[`deploy/aura.policy.yaml`](deploy/aura.policy.yaml) — deny-by-default for
anything acting on the world, no graph-level waivers, and an effect the ledger
cannot seal is refused rather than delivered. `aura up` prints the policy's hash
at startup so the one in force can be compared against the one in git.

The example app that exposes its own functions is behind a profile, because it
needs a credential minted from a running node:

```bash
docker compose up -d aura
docker compose logs aura | grep -o '#token=[^ ]*'
AURA_SKILL_TOKEN=<that token> docker compose --profile demo up app
```

The container is distroless, non-root and CGO-free. Two endpoints an
orchestrator wants: `GET /readyz` (open, answers only once the store and ledger
are usable) and `GET /metrics` (Prometheus, authenticated). The image's
healthcheck is `aura ready`, which turns the first into an exit code — there is
no shell or curl inside to probe with.

**The data directory is not a cache.** It holds the node identity, the effect
ledger and the broker's encrypted secrets — and the broker's key is *derived*
from the identity, so a restore without `identity/` yields ciphertext nobody can
open. Back it up like a database.

**This is pre-1.0.** One process, no failover: if the node dies, live routing
state dies with it while the event log survives. Answer that before you deploy —
if your app degrades, this is deployable today; if it stops, read
[the roadmap](ROADMAP.md) first.
