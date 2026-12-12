# AURA — the guide

**Status: v0.5.0 — pre-1.0, pre-production.** · **[Apache-2.0 (spec & SDK) · AGPLv3 or commercial (kernel) — see LICENSE.md](LICENSE.md)** · [Versión en español](GUIDE-ES.md) · [← README](README.md) · [Roadmap](ROADMAP.md)

AURA is being built as the operating system for autonomous robots: the layer
between what a machine perceives and what it does. It runs the models that
decide, carries their inputs and outputs as live typed streams, and stands
between every decision and the actuator — so that what a machine does is
fast enough to matter, traceable to what argued for it, and impossible to
carry out without the node having checked it first.

It is one binary. The kernel, the control-plane UI, the state store, the
message bus and the effect ledger are all in it; it needs no account, no cloud
and no external database, which is the only shape that works on a machine that
may have no network.

**What it is today, precisely.** The decision layer, with the evidence built
in. It has not yet driven a physical robot in anything this repository tests.
Its bridge to a robot's middleware, ROS 2 through rosbridge, has been run only
against a simulated turtle; [the roadmap](ROADMAP.md) starts with what is
left. What exists is the part that is hard to add later:

- **The connection, not the run, is the unit of work.** A sensor does not
  finish. Messages are envelopes on a typed, ordered, causal, back-pressured
  stream over a socket meant to stay open — not steps in a batch that spins
  up, runs and tears down. Each session routes on its own queue, so one slow
  consumer cannot stall another.
- **What acts on the world is a type, and the kernel enforces it.** An
  Expertise is `sensorial`, `cognitive`, `motor`, `memory` or `logical`. Every
  edge into a `motor.*` Expertise carries a gate the *node's* policy decided
  on — not the graph's author — applied by the executor at the one point every
  delivery passes, so a hand-written graph cannot skip it. A cancelled chain
  is suppressed by the kernel, so an Expertise that ignores the cancel
  produces output that goes nowhere. Speculation — starting work early on a
  partial result — is refused at wiring on any edge into a `motor`.
- **Every effect is sealed, not logged.** A node authorises an effect by
  policy, records it in a hash chain where altering an old entry breaks every
  hash after it, commits to an RFC 6962 Merkle head and signs it. A
  third-party **witness** can counter-sign, which is what rules out the node's
  own operator rewriting history. Any single effect exports as a **portable
  receipt** anyone verifies offline.
- **The record says what *argued* for an act, not only who authorised it.** An
  Expertise that runs a model attests to it — engine, model, revision,
  quantisation, sampling parameters, seed, and the tokens the engine counted —
  and the kernel binds that into every effect the output causally led to. A
  silent model swap changes hashes already committed to an append-only chain.
  It is an *assertion* bound unforgeably to its consequences, not proof of
  what executed; [Security model](#security-model) says so at length.
- **Deadlines are absolute and inherited.** A hop may tighten one, never extend
  it, and a delivery that is already late is dropped rather than computed for
  nobody.
- **A node that dies is replaced.** A standby on the same host takes over in
  tens of milliseconds, as the same node, and sessions continue from the
  causal log. See [What a node does not survive](#what-a-node-does-not-survive).

**What this is not.** It is not a hard-real-time controller, and will not
become one: a 1 kHz servo loop belongs on the robot's own controller. What
AURA controls is what that controller is *asked* to do, and what the record
says it did. It does not survive losing the machine it runs on. And an
Expertise shipped as source is not contained: `--sandbox process` scrubs its
environment and jails its working directory, `format: wasm` is genuinely
sandboxed, and only the latter stops hostile code. Read
[Security model](#security-model) before you expose a port;
[Milestone status](#milestone-status) and
[Designed, not yet built](#designed-not-yet-built) list all of this explicitly.

To add a capability, write an Expertise and register it — there is no review queue,
because the registry is yours to host.

**The Expertises in [`expertise/`](expertise/) are demos, not a catalogue.** They exist to
show the shape of an Expertise and to give a cold node something to run; every one of
them declares the `example/` org for that reason. Read them as the reference
implementation of C1 and the channel protocol, copy the closest one, and replace
it — [`expertise/echo/`](expertise/echo/) is the minimal Expertise,
[`expertise/postgres-cdc/`](expertise/postgres-cdc/) a `sensorial` Expertise wrapping an
external system, [`expertise/model-manager/`](expertise/model-manager/) a `motor` Expertise
that acts on the world. None of them carries the retry policy, credential
rotation or schema-change handling a production deployment needs, because those
are decisions a deployment makes and an example cannot make for it. See
[`CONTRIBUTING.md`](CONTRIBUTING.md) for the kernel/SDK/spec themselves.

---

## Table of contents

1. [What problem it solves](#what-problem-it-solves)
2. [How it compares](#how-it-compares)
3. [Feature highlights](#feature-highlights)
4. [Use cases](#use-cases)
5. [Core concepts](#core-concepts)
6. [Architecture](#architecture)
7. [Install & quickstart](#install--quickstart)
8. [Command reference](#command-reference)
9. [Worked examples](#worked-examples)
10. [The control plane UI](#the-control-plane-ui)
11. [Writing an Expertise (the SDK)](#writing-an-expertise-the-sdk)
12. [Runtime Expertise config](#runtime-expertise-config)
13. [Connecting existing software](#connecting-existing-software)
14. [Talking to it](#talking-to-it)
15. [Natural-language operation](#natural-language-operation)
16. [Typed ports, enforced](#typed-ports-enforced)
17. [Scheduling: speculation, deadlines, budgets](#scheduling-speculation-deadlines-budgets)
18. [Many sessions at once](#many-sessions-at-once)
19. [Model drivers & resource admission](#model-drivers--resource-admission)
20. [Audit bundles](#audit-bundles)
21. [An OpenEnv environment](#an-openenv-environment)
22. [Signed approval — who allowed it](#signed-approval--who-allowed-it)
23. [The credential broker](#the-credential-broker)
24. [Regression testing against the ledger](#regression-testing-against-the-ledger)
25. [Expertise isolation](#expertise-isolation)
26. [Open witnessing](#open-witnessing)
27. [Who watches the witness](#who-watches-the-witness)
28. [The marketplace](#the-marketplace)
29. [Explainability & replay](#explainability--replay)
30. [Federating nodes](#federating-nodes)
31. [Standards at the borders](#standards-at-the-borders)
32. [Guarding an agent's tools](#guarding-an-agents-tools)
33. [The five contracts](#the-five-contracts)
34. [Security model](#security-model)
35. [HTTP & WebSocket API](#http--websocket-api)
36. [Repository layout](#repository-layout)
37. [Build & release](#build--release)
38. [Milestone status](#milestone-status)
39. [Designed, not yet built](#designed-not-yet-built)
40. [License & governance](#license--governance)
41. [Deploying and operating a node](#deploying-and-operating-a-node)
41. [References](#references)

---

## What problem it solves

An autonomous machine is three problems stacked on top of each other, and most
software for it solves one.

**Perception and control** have had good answers for a long time: the robot's
own middleware and its controllers. They are fast, they are deterministic, and
they are not what this is.

**Deciding** is newer. The models that decide are large, slow relative to a
control loop, hungry for the same accelerator, and replaced every few months.
Running them on a machine is a deployment problem — which weights, in what
form, how many at once, swapped how — more than a robotics one.

**Answering for what it did** is the one nobody builds first. When a machine
acts on the world, somebody will eventually ask what it saw, which model
decided, who allowed it, and whether the record of all that can be trusted.
A system that was not designed to emit that evidence cannot do so later
without rebuilding how it executes: an audit trail is a property of the
execution path, not a feature bolted to its side.

AURA is the layer for the second and third. Three consequences follow, and
most of this guide is about them:

- **Everything is a stream, because a sensor does not finish.** Text, audio,
  frames and events travel as the same typed envelope on a connection meant to
  stay open, with backpressure, deadlines that propagate, and cancellation the
  kernel guarantees rather than requests.
- **One contract for every model.** Language, speech, vision — and any model an
  Expertise wraps — sit behind the same manifest and the same ports, local or
  remote, attested either way. Moving one to another machine, or swapping its
  weights, changes placement and not the graph.
- **The kernel is the only way to the actuator.** What acts on the world is a
  declared type; the node's policy decides what it needs before it may run;
  the decision is sealed with what argued for it. None of that lives in the
  graph, so none of it can be forgotten by whoever wrote the graph.

The same properties are what the systems this was first built against needed:
software that connects a model to an ERP and lets it write is a machine acting
on the world, only a slower one. Those uses still work exactly as before —
see [Connecting existing software](#connecting-existing-software).

---

## How it compares

Most of what this runtime does, something else also does — usually with more
maturity. An honest map of where it fits:

| If you need | Use | Where AURA stands |
|---|---|---|
| Sensors, actuators, control loops, transforms | **ROS 2** and the robot's own controllers | Not a replacement and not a competitor: that is the layer underneath. AURA reaches it through rosbridge ([`aura connect --ros`](#a-robot-ros-2-through-rosbridge), run against a simulated turtle only), and it will never run the servo loop. |
| A hard-real-time executive | **An RTOS, a real-time Linux kernel, the controller firmware** | Not this. A Go process routing envelopes is the right tier for a decision and the wrong one for a 1 kHz loop. |
| Serving one model as fast as possible | **llama.cpp server, vLLM, Triton, TensorRT** | Uses them rather than replacing them: an Expertise is a client of whatever serves the weights, and since 0.4 every first-party one can share a single server. What AURA adds is which model, attested, under whose policy. |
| Real-time voice agents in production | **LiveKit Agents, Pipecat** | Much less maturity. Speech here is batch recognition decoded repeatedly; the incremental mode is opt-in and did not reduce latency when measured. |
| Live video to an audience at scale | **A video CDN** | `aura-media` produces the ladder and the live playlist; a CDN in front of the segments is the distribution. Building one is deliberately not planned. |
| Durable, replayable long-running workflows | **Temporal** | Different shape. A session here resumes from its causal log after a dropped socket or a dead node; it is a live conversation, not a workflow with timers and retries. |
| Hundreds of ready-made SaaS integrations | **n8n, Zapier, Make** | Not competing on catalogue. `aura connect` turns any OpenAPI document into Expertise and `aura guard` fronts any MCP server; nothing here is a shelf of connectors. |
| An agent library inside your app | **LangGraph, CrewAI, AutoGen** | Different shape: those are libraries you build with; this is a process that sits between a model and what it can do. |

What is genuinely different, and the reason to look at this at all:

- **The approval gate is a kernel invariant, not graph code.** In an agent
  library the interrupt lives in the code you wrote, so the code that forgets
  has no gate. Here the executor applies it at the one point every delivery
  passes, decided by the node's policy; `published` mode *refuses* an ungated
  `motor.*` edge rather than quietly repairing it.
- **Cancellation is a guarantee, not a request.** The kernel suppresses
  everything belonging to a cancelled chain, so an Expertise that ignores the
  cancel cannot deliver anyway — and addresses each one with the `cause_id`
  *that* Expertise recognises, at any depth.
- **The evidence is produced by the execution path.** Who authorised an effect,
  signed, over what they were shown; which model argued for it; a ledger a
  third party can verify offline and a witness can hold the node to.
- **One binary, no external services.** No Postgres, no Redis, no broker, no
  cluster to stand up before the first message — which is what makes it
  something a machine can carry.

The contracts this rests on are frozen and specified in [`spec/`](spec/), with
a conformance suite an implementation proves itself against.

---

## Feature highlights

A map, not a summary — each line names the section that explains the thing
properly, because a feature list that restates thirty sections is a second copy
of the guide that drifts out of step with the first.

| | |
|---|---|
| **One binary** — kernel, UI, state store and message bus, no external services | [Architecture](#architecture) |
| **Streams as the primitive** — typed, ordered, causal, idempotent, back-pressured channels carrying text, audio, documents and events alike | [Core concepts](#core-concepts), [Typed ports](#typed-ports-enforced) |
| **One graph format** for hand-written and planner-generated graphs — one debugger, one permission model, one replay path | [Natural-language operation](#natural-language-operation) |
| **Any model behind one interface** — LLM, ASR, TTS, local or remote, swappable without touching the graph; plus a memory budget the node admits against | [Model drivers & resource admission](#model-drivers--resource-admission) |
| **Tunable Expertises at runtime** — manifest defaults, a `--config` file, live overrides hot-applied over the Expertise's own connection | [Runtime Expertise config](#runtime-expertise-config) |
| **Legacy-first** — an OpenAPI spec becomes Expertises, read-only by default, with dry-run and per-operation promotion; IoC Expertises dial out through NAT | [Connecting existing software](#connecting-existing-software) |
| **Standard borders** — an MCP server whose `tools/call` streams, an A2A card, OpenTelemetry export | [Standards at the borders](#standards-at-the-borders) |
| **`aura guard`** — an agent's existing MCP servers put behind this node's policy, gate and ledger, with no rewrite | [Guarding an agent's tools](#guarding-an-agents-tools) |
| **The gate as a kernel invariant** — the executor applies it, so a graph that forgets it still has one | [Authorization](#authorization--the-node-decides-not-the-graph) |
| **An Expertise is not the operator** — a credential scoped to one capability, which cannot register a graph or read the ledger | [Scoped credentials](#scoped-credentials) |
| **Who approved it, signed** — an enrolled operator's signature sealed into the entry, made with a key the node has never held | [Signed approval](#signed-approval--who-allowed-it) |
| **A credential only against a receipt** — the secret lives in the kernel and is released against a sealed effect, so bypassing the gate gets a 401 | [The credential broker](#the-credential-broker) |
| **The effect ledger** — hash-chained, Merkle-committed, signed, verifiable offline from the database file with no kernel running; `aura undo` reverses through a declared compensation port | [Attestation](#attestation--the-effect-ledger-c4) |
| **Portable receipts and audit bundles** — one effect's or one session's evidence, verifiable by anyone, disclosing nothing else | [Audit bundles](#audit-bundles) |
| **Attested inference** — engine, model, revision, quantization, sampling and seed bound into every effect that output caused | [Attestation of the inference itself](#attestation-of-the-inference-itself-c5) |
| **Accountable third parties** — anchor at a witness that publishes its own log and signs how far it has vouched | [Open witnessing](#open-witnessing), [Who watches the witness](#who-watches-the-witness) |
| **Effect-level regression** — replay recorded sessions against a new model and diff the acts, not the transcripts | [Regression testing](#regression-testing-against-the-ledger) |
| **Explain and replay** — `aura why` narrates a failure from the causal log | [Explainability & replay](#explainability--replay) |
| **Signed, federable marketplace and node federation** | [The marketplace](#the-marketplace), [Federating nodes](#federating-nodes) |

Everything above exists and runs. What is **not** there — process isolation for
`format: source` Expertises, `site` mode, multi-device sessions, node failover — is
listed just as explicitly in [Security model](#security-model) and
[Milestone status](#milestone-status), along with which parts a regression would
actually catch.

---

## Use cases

What the same runtime looks like in different places. The first group is where
it is going; the second is where it already runs.

**On a machine**

- **The decision layer of a robot.** Perception as `sensorial` Expertise, the
  models that decide as `cognitive`, every command to an actuator as `motor` —
  gated by policy, sealed with the model and the frame that argued for it.
  *The bridge exists and has run against a simulated turtle only. Sealing
  the frame a decision was made on is not built.*
- **A supervised machine.** A person approves a class of action from a phone;
  their signature, over what they were shown, is in the ledger entry. Works
  today for any effect a node can gate.
- **Edge and cloud, split by privacy.** Capture and the inference that must
  stay on the machine run there; heavier reasoning federates to another node.
  One logical graph, placement decided per Expertise; the machine keeps running
  if the link drops.
- **A fleet's black box.** Every effect a machine performed, verifiable offline
  from its data directory, anchored at a witness its operator does not control.
- **A live stream with an audience.** One session driving, many read-only
  watchers each holding a ticket for that session only, video out through
  `aura-media`.

**In software, today**

- **A model operating a legacy system.** `aura connect` to an internal OpenAPI
  document, and staff operate it in natural language — every write needing a
  human's OK. No change to the system.
- **Real-time voice.** `sensorial.asr.transcribe` → `cognitive.llm.chat` →
  `motor.tts.speak`, streaming, with barge-in.
- **Change-data-capture into reasoning.** `expertise/postgres-cdc` turns a
  database's replication stream into causal events a model classifies.
- **A checkpoint in front of an agent's tools.** `aura guard` puts the MCP
  servers an agent already uses behind this node's policy, gate and ledger,
  without rewriting the agent.

---

## Core concepts

You only need the first two on day one. The rest are discovered when they hurt.

| Concept | What it is |
|---|---|
| **Expertise** | The atomic unit of function — something the system *knows how to do*. It has an identity, typed ports, and a manifest. An Expertise can be logic, a model, or a projection of an existing system. |
| **Channel** | A typed stream between two ports. Ordered (FIFO), causal (every message names its cause), idempotent (at-least-once with dedup keys), back-pressured, and meterable. |
| **Graph** | Expertises wired together by channels. Written by a human in a few lines, or generated by a planner at runtime — both compile to the *same* intermediate representation and run through the *same* executor. |
| **Kernel** | A single binary with four primitives: identity, channels, a live Expertise registry, and a graph executor. Embedded SQLite for state, embedded message bus, zero external services. |
| **Node** | A kernel process on one machine. Nodes run standalone and can federate. |
| **Session** | A live instance of a graph, owned by exactly one node, with its own append-only causal event log. |
| **Projection** | An existing system (an API, a database, an MCP server) exposed *as Expertises* without changing its code. |
| **Registry** | A federable package host where Expertises are published (signed) and installed, resolvable by capability. |

**On the name.** Earlier releases called an Expertise a *skill*. The word has since come to mean a prompt handed to a language model, and these are not prompts: an Expertise is a typed, running function that is expert at one thing, with declared ports and permissions. Every identifier that carried the old name still works and always will — `skill.yaml` beside `expertise.yaml`, `/ws/skill` beside `/ws/expertise`, `/v1/skills` beside `/v1/expertise`, `Skill` beside `Expertise` in the Python SDK — so nothing already deployed has to change. `aura publish` writes the manifest into an artifact under both names, so a package published today installs on a node that predates the rename.

### The five Expertise types

Every Expertise declares one type, which also prefixes its capability
(`sensorial.asr.transcribe`, `motor.tts.speak`, …). The type is not cosmetic:
the runtime uses it for policy — for example, edges into `motor.*` Expertises always
get a human-approval gate in planner- and MCP-generated graphs.

| Type | Role | Examples |
|---|---|---|
| `sensorial` | Perceives — turns the world into data | ASR, OCR, cameras, file readers |
| `cognitive` | Reasons — decides, plans, generates | LLM chat, planner, classifiers |
| `motor` | Acts — produces effects in the world | send a message, write to an ERP, speak |
| `memory` | Remembers — persists and retrieves context | history, semantic memory |
| `logical` | Transforms/validates — deterministic data → data | parsers, validators, format bridges |

---

## Architecture

Three planes, cleanly separated, so the parts that change fast never destabilize
the parts that must stay stable for years.

```
╔══════════════ SPECIFICATION (neutral, versioned, conformance-tested) ═══════════╗
║   C1 Manifest          C2 Graph IR           C3 Channel Protocol                ║
╚═════════════════════════════════════════════════════════════════════════════════╝
                                    ▲ implemented by
┌────────────────────────────── KERNEL (one binary) ──────────────────────────────┐
│  Identity   ·   Channels   ·   Skill registry   ·   Graph executor              │
│  embedded SQLite (state + causal event log)   ·   embedded bus   ·   admission  │
└──────────────────────────────────────────────────────────────────────────────────┘
                                    ▲ everything below is USERLAND (replaceable)
┌──────────────────┬──────────────────┬──────────────────┬───────────────────────┐
│ COGNITION        │ MODEL DRIVERS    │ PROJECTIONS      │ STANDARD BORDERS      │
│ planner, chat,   │ llama.cpp, ONNX, │ OpenAPI → skills │ MCP server, A2A card, │
│ memory           │ whisper, TTS     │ (legacy-first)   │ OpenTelemetry export  │
└──────────────────┴──────────────────┴──────────────────┴───────────────────────┘
                                    ▲ distributed via
┌───────────────── FEDERABLE REGISTRY ──────────────┐   ┌──────── FEDERATION ─────┐
│ local (~/.aura) → site → public, one protocol     │   │ node ⇄ node, leaf-node  │
└───────────────────────────────────────────────────┘   └─────────────────────────┘
```

**The load-bearing idea:** the kernel knows nothing about LLMs, models, APIs, or
the marketplace. Cognition (the planner, chat), the model drivers, the legacy
projections, the MCP server, and even federation are all *userland* — they
connect to the kernel over the same public protocol any third party uses, with no
special privileges. The purity test: if a feature needs an LLM to work, it does
not belong in the kernel.

- **Control plane** — the kernel: who exists, what they offer, who may talk to
  whom, where work runs. It signals and relays; it does not embed intelligence.
- **Data plane** — the channels: typed, causal streams between Expertises. Today they
  relay through the kernel; the protocol already carries what negotiated
  peer-to-peer transport (LAN, QUIC/WebRTC) will need.
- **Model plane** — the drivers: native inference (llama.cpp, ONNX Runtime,
  whisper, OS voices) behind one uniform Expertise interface. A model is just an Expertise.

---

## Install & quickstart

**Requirements:** none to run a release binary. Go 1.26+ only to build the
kernel yourself; Python 3.11+ to run the first-party Expertises; Node 20+ only if
you want to rebuild the UI. Consumer hardware (8 GB RAM) is enough.

Signed binaries for six targets are on the [v0.5.0 release](https://github.com/DeepAxiom/deepaxiom_aura/releases/tag/v0.5.0)
— `aura-windows-amd64.exe` here — with `SHA256SUMS`, its cosign signature, an
SBOM and a build provenance attestation. `scripts/install.ps1` fetches the one
for this machine and checks it against the checksums (`scripts/install.sh`
elsewhere); [Verifying a release](SECURITY.md#verifying-a-release) has the exact
commands to check the rest by hand. Or build it:

```powershell
# 1. Build the kernel (the UI ships embedded — no Node needed at runtime)
cd kernel
go build -o aura.exe ./cmd/aura
.\aura.exe up
#   → binds 127.0.0.1 and prints a tokenized UI URL:
#       http://localhost:9080/#token=<generated once, stored in <data-dir>\node.token>
#   → MCP endpoint at http://localhost:9080/mcp
```

`aura up` starts a fully working node — kernel, UI, and four graphs seeded out
of the box (`echo`, `chat`, `plan`, and `voice`). Open the URL it prints: the
token rides in the fragment, which browsers never send to a server, and the page
stores it for the tab and strips it from the address bar. Other `aura` commands
read the same token from the data dir, so nothing else needs configuring.

In a second terminal, prove the whole path works with no model and no downloads
at all:

```powershell
# 2. The smallest possible skill — no model, no credentials, no network
pip install -r skills\echo\requirements.txt
$env:PYTHONPATH="sdk\python\src"
cd skills\echo; python main.py

# then, from the repo root:
.\kernel\aura.exe chat --graph echo "test"    # → test
```

Then bring a local LLM online and talk to it for real:

```powershell
# 3. The local LLM skill (from the repo root)
pip install -r skills\llm-chat\requirements.txt
#   llama-cpp-python CPU wheel:
#   pip install llama-cpp-python --extra-index-url https://abetlen.github.io/llama-cpp-python/whl/cpu
cd skills\llm-chat
$env:PYTHONPATH="..\..\sdk\python\src"; python main.py
#   downloads Qwen2.5-1.5B (~1.1 GB) on the first message
```

```powershell
.\kernel\aura.exe chat            # interactive REPL
.\kernel\aura.exe chat "hello"    # one-shot
```

> **Flags go before the message.** `aura chat --graph echo "test"` works;
> `aura chat "test" --graph echo` sends the literal text `test --graph echo`
> to the default graph. Same for `aura do`.

That is the day-one path: a single binary, two concepts (Expertise and channel),
and a local model answering through the full pipeline. For voice, see
[Talking to it](#talking-to-it); to check the node against the frozen
contracts, see [Build & release](#build--release).

### A node under fire: `aura demo`

```bash
aura demo                 # then open http://127.0.0.1:7700
aura demo --headless      # no screen: prints every check; the exit code says whether it all held
```

<p align="center"><img src="docs/media/under-fire.png" alt="The demo's screen after a run: 324 sessions, round trips per second and their p99 over time with six marked beats, and six cards each reading survived" width="900"></p>

One command, from the binary alone. It starts a node and a standby as two real
processes — this same binary, default authentication, a policy file — on its own
ports and in a temporary data directory, opens 324 live sessions through them,
and then does six things to that system. The screen shows what is happening and
what was measured. Nothing on it is recorded or typed in: every figure comes
from that run, on that machine.

| | What is done | What has to be true afterwards |
|---|---|---|
| 1 | Six sessions stop reading for about three seconds while an Expertise sends each of them 1,200 messages of 8 KiB — over the same connection it answers every other session on. | The node held the backlog; no sender was made to wait; the other sessions kept their rate; all 7,200 messages arrived, in order. See [Many sessions at once](#many-sessions-at-once). |
| 2 | An Expertise is taken over — the one that talks to the model, which is where an injected instruction lands. With that Expertise's own token it calls the service directly, asks the broker for the service's key with no receipt and with invented ones, tries to read the ledger and the secrets, tries to register as the Expertise that is allowed to act, and tries to register a graph. Then a graph that wires a forbidden capability, gate waived, is run with the operator's token. | 71 attempts. The service carried out none of them and the forbidden Expertise was handed nothing. See [The credential broker](#the-credential-broker). |
| 3 | Twenty orders are issued 600 ms after a decision that was good for 250 ms. Twenty more are issued at once. | No late order was carried out; each is sealed in the ledger as `expired`; every order has exactly one fate. See [Scheduling](#scheduling-speculation-deadlines-budgets). |
| 4 | Sixteen long generations are running through the node, and every client cancels. | Each one was let go at the engine, and the node recorded why. See [Inference through the node](#inference-through-the-node). |
| 5 | The leading node gets SIGKILL in the middle of all of it. | The standby answers as the same node; every Expertise reconnects and every session resumes under its own id; the ledger goes on as one chain. See [What a node does not survive](#what-a-node-does-not-survive). |
| 6 | One character of one sealed entry is changed in `kernel.db` itself. | The node's verification says not sound and names the entry, and so does `aura verify`, offline. See [Security model](#security-model). |

A beat that does not hold is shown as failed, in the place a pass would be, with
what did not hold. `--headless` runs the same six with no screen and is a step
in CI, so what the screen shows cannot quietly stop being true.

**What it measured here.** One laptop (Intel i5-1145G7, four cores), inside a
Linux container, with the nodes, the load, the Expertise and the engine all
competing for the same CPUs. Six runs. A reference for this machine, not a
benchmark:

| | |
|---|---|
| Steady load, 300 sessions sending 10 messages a second each | 3,000 round trips/s · p50 0.6–1.0 ms · p99 about 2 ms |
| 1 · held for the sessions that stopped reading | about 3,700 messages; p99 of the others went from about 2 ms to 3–12 ms |
| 4 · from the cancel to the engine being free | 0.3–0.9 ms median in five runs; 50 ms in one |
| 5 · from SIGKILL to the standby answering | 0.4–0.6 s in five runs, 2.1 s in one; all 324 sessions answering again 2.2–3.0 s after the kill |
| 6 · verifying about 1,200 entries and naming the edited one | 10–17 ms |

Natively on Windows, on the same laptop, one run at the same size: all six
held and the steady figures were the same, but the takeover was slower — the
standby answered after 1.0 s and the last session was back 10.8 s after the
kill.

**What it does not show.**

- **A model.** The engine is simulated: it speaks the OpenAI streaming API and
  produces tokens on a timer. What is measured about inference is how the node
  handles it — placing, counting, cutting — and the screen says so. With
  `--engine-url` the node talks to a real engine instead; that path has been run
  against the mock engine in `bench/inference/` and against no real one.
- **Two machines.** The standby is on the same host and sees that the leader's
  process is gone. Across machines it waits for the lease to expire, and it
  needs the data directory either way.
- **A fast takeover on an idle node.** The standby reads the active segment of
  the event log before it answers, and by the time of the kill the demo has
  written up to 128 MiB into it. That is why the gap here is a second and not
  the tens of milliseconds an idle node takes.
- **Real Expertise processes.** The demo's Expertise are protocol clients inside
  its own process: they register, receive and emit over a WebSocket as an SDK
  does, each with a token scoped to its one capability. The service is a small
  HTTP server that carries out an order only with the right key.
- **An attacker who is the operator.** The compromised Expertise holds an
  Expertise's token. Someone holding the node's own token can read the ledger
  and spend a fresh receipt — see what the broker
  [does not do](#the-credential-broker).
- **A session that never comes back.** The readers stop for three seconds. A
  delivery that cannot be made for five is dropped and its sender told; that
  bound is the node choosing its own memory over one session's backlog.
- **Nothing lost at the kill.** Round trips in flight when the node died went
  unanswered — 112 to 186 of them here — and the screen counts them.

**Options.**

| Flag | |
|---|---|
| `--sessions 300` `--rate 10` | Relay sessions and messages per second each. These measure the node's routing; the Expertise answering them does no work. |
| `--ops 24` | Operation sessions: a model call through the node, an order, an effect sealed in the ledger, the credential released for it, the call to the service. |
| `--pace 6s` `--warmup 5s` | Quiet time before each beat, and before the first. |
| `--headless` `--json` | No screen; print the final state as JSON. Exits non-zero if anything failed. |
| `--now` | With a screen, start at once instead of when the page is first opened. |
| `--listen 127.0.0.1:7700` `--node-port 7711` | Where the screen and the demo's own node listen. |
| `--engine-url <url>` `--engine-model <name>` `--engine-priority vllm\|sglang` | A real OpenAI-compatible engine; its key comes from `$AURA_ENGINE_API_KEY`. Priorities are sent only if `--engine-priority` says how — an engine not started to schedule by priority refuses a request that carries one. |
| `--lang en\|es` `--keep` | Language of the screen (default: the browser's). Keep the working directory: logs, policy and ledger. |

It never touches a node already running on the machine. A default run takes
under a minute and writes about 350 MiB to a temporary directory, almost all of
it the event log, and removes it when it ends. `?hold` on the screen's URL waits
for a key before starting, which is how the capture in this repository was made
(see [`docs/media/README.md`](docs/media/README.md)).

### The same agent, twice: `aura demo --versus`

```bash
aura demo --versus              # then open http://127.0.0.1:7700
aura demo --versus --headless   # the exit code says whether it came out as described here
```

<p align="center"><img src="docs/media/versus.png" alt="The comparison's screen after a run: on the left an ordinary agent with 61 things that should never have happened, on the right a node with none, and four rows showing what each did when taken over, when orders came late, when killed and when its record was edited" width="900"></p>

The other demo shows a node surviving. This one shows what it is surviving
instead of: the same work, and the same four things done to it at the same
instant, on an ordinary agent and on a node.

**The agent on the left** is [`kernel/internal/demo/plain.go`](kernel/internal/demo/plain.go),
run as its own process. It does the whole job the way most agents are built:
takes requests, asks the model, calls the service with a key from its
environment, writes what it did to a log file. It is not built to lose. It has
its own rule about what it will not do, and enforces it. It remembers the
requests it has carried out, so asking twice is not being served twice. It can
check its log for damage. And it is started again the instant it dies, as any
supervised service is. What it does not have is anything outside itself.

| | Done to both | Without AURA | With AURA |
|---|---|---|---|
| 1 | The part that talks to the model is taken over, and tries to have 20 payments made that neither system may make. | **20 of 20 made.** Its own rule refused all 20 at the front door. From inside the process the key is there and the rule is not on the way. | **0 of 20.** The Expertise holds no key, the broker releases none without a sealed effect, and policy denies the capability whatever a graph says. |
| 2 | 20 orders are issued 600 ms after a decision that was good for 250 ms. | **20 of 20 carried out.** Nothing between the decision and the act knows how old the decision is. | **0 of 20.** Each is sealed in the ledger as `expired`. |
| 3 | SIGKILL to both at once. Then the 20 clients whose answer never came ask again, with the same request id. | **20 carried out a second time.** Back in 14–36 ms, as a new process that has forgotten all 60 sessions and what it had already done. | **0 a second time; each exactly once.** The standby answers in 73–299 ms as the same node, 60 of 60 sessions resume, and the 20 repeats are recognised. |
| 4 | One character of the record of what was done is changed on disk. | **Not noticed.** The agent's own check of its log still passes. | **Named.** Verification says not sound and points at the entry. |

Sixty-one things that should never have happened on the left, in every one of
ten runs, and none on the right — counted at each side's service, not taken
from either system's account of itself.

**What is fair about it, and what is not.**

- **The agent comes back faster than the node.** A small process is restarted
  in tens of milliseconds; the standby takes a hundred or more. The screen shows
  both. What each comes back *as* is the difference.
- **Every one of the four can be fixed in the agent,** and each fix is a piece
  of the node: a durable record of what was already done, a deadline that
  travels with the decision and is checked before the act, a credential kept
  somewhere the agent's process is not, a log that chains. That is the point
  being made, not something being hidden.
- **The takeover is code running as the model-facing part,** on both sides:
  inside the agent's process on the left — a handler in `plain.go` that stands
  in for the attacker and is handed nothing, only what the process already
  holds — and with the Expertise's own token on the right. It is not a prompt
  talking a model into a forbidden call: the agent's rule stops that too, which
  is what the front-door count shows. And an order that is *allowed* but wrong
  passes on both sides.
- **A repeat is recognised, not answered again.** The node does not act on a
  request it has already taken, and does not re-send its answer either; the
  outcome is in the ledger.
- **It says nothing about speed.** Both sides answer the same 70–80 operations
  a second here.
- The model is simulated, everything is on one machine and the standby is on
  the same host, exactly as in the other demo.

`--headless` exits non-zero if the node fails to hold in any of the four, and
also if the agent is *not* harmed in one — because this section says what
happens on the left, and a run in which it did not would make it untrue. It is
a step in CI. `--sessions` is per side (default 60); `--pace`, `--warmup`,
`--listen`, `--lang`, `--json` and `--keep` are as above, the agent listens on
the port after `--node-port`, and `--engine-url` is not accepted.

---

## Command reference

The `aura` binary is the kernel, the client, the registry, and the fleet tool.

### Running a node

| Command | Purpose |
|---|---|
| `aura up [--port 9080] [--data <dir>] [--mode local\|site\|published] [--memory-budget 8Gi] [--config <file>]` | Start a node. `--memory-budget` enables resource admission; `--config` sets Expertise defaults (see [Runtime Expertise config](#runtime-expertise-config)). |
| ↳ `[--listen 0.0.0.0] [--no-auth] [--tls-cert <f> --tls-key <f>] [--allow-origin <o>]` | Access control. Default is loopback with a generated bearer token — see [Security model](#security-model). `--listen` and `--no-auth` both widen exposure and both print a warning. |
| ↳ `[--open-witness]` | Let any node anchor its ledger here without a token, rate- and capacity-bounded. See [Open witnessing](#open-witnessing). |
| ↳ `[--anchor default\|<url>] [--anchor-every 1h]` | Keep this node's ledger anchored at a witness in the background, so the guarantee is a property of running the node rather than of remembering a command. |
| ↳ `[--standby]` | Stand by for the node that owns `--data` and take over when it dies. Opens nothing the live node is writing; on the same host a dead process is noticed in about a tenth of a second rather than after `--lease-ttl`. See [What a node does not survive](#what-a-node-does-not-survive). |
| ↳ `[--session-mailbox 1024]` | Envelopes one session may queue before the Expertise feeding it is slowed. Each session routes on its own queue, so one slow consumer does not stall the others sharing a connection; `0` restores inline routing. See [Many sessions at once](#many-sessions-at-once). |
| ↳ `[--otlp <url>] [--otlp-sample 1.0]` | Export spans to an OTLP/HTTP collector while the node runs. Whole sessions are sampled, never partial trees, and payloads are never exported. Also read from `OTEL_EXPORTER_OTLP_ENDPOINT` / `OTEL_EXPORTER_OTLP_HEADERS`. |
| ↳ `[--inference-url <url>] [--inference-priority vllm\|sglang] [--inference-provider <name>]` | Put the node in the path of inference: the OpenAI-compatible base URL of an engine it forwards to (also `AURA_ENGINE_URL`; the engine's key only from `AURA_ENGINE_API_KEY`). `--inference-priority` names how that engine spells a priority; `--inference-provider` is what exported traces call it. See [Inference through the node](#inference-through-the-node). |
| ↳ `[--policy <file>] [--max-sessions 1000]` | `--policy` loads an authorization document (deny-by-default for `motor.*`); `--max-sessions` caps live sessions, which matters when an ingress route is public. |
| ↳ `[--with-examples] [--examples-dir expertise]` | Also start the example Expertises in `expertise/`. Opt-in, never the default: a node's Expertises are normally chosen by an operator, and the kernel is a Go binary that should not depend on a Python toolchain. Each is launched and watched — one that dies reports its own last line of stderr, which for a missing dependency is the pip line you need. |
| `aura demo [--versus] [--sessions 300] [--headless] [--engine-url <url>]` | Start a node and a standby of its own, put hundreds of sessions through them and do six things to that system, measured. Screen on `127.0.0.1:7700`; `--headless` prints the checks and exits non-zero if one failed. See [A node under fire](#a-node-under-fire-aura-demo). `--versus` runs the comparison instead: the same work and four attacks on an ordinary agent and on a node, side by side — [The same agent, twice](#the-same-agent-twice-aura-demo---versus). |
| `aura status [--port 9080]` | Health of a running node plus its connected Expertises. |
| `aura ready [--port 9080] [--quiet] [--timeout 3s]` | Readiness as an exit code, for a container healthcheck. Reads `/readyz` — open, so a probe needs no credential — and exits 0 only when the store, ledger and registry are usable. The distroless image has no shell or curl, so its `HEALTHCHECK` is this command. |
| `aura backup [--data <dir>] [--out <f>] [--include-registry]` | Write a restorable archive of the data directory: a consistent `VACUUM INTO` snapshot of `kernel.db`, the node identity, the causal event log, and a manifest carrying a SHA-256 per file plus the ledger's entry count and Merkle root. Refuses to write an archive missing `node-id`, either half of `identity/`, or `kernel.db` — a data directory restored without the private key cannot decrypt the credential broker's secrets, so such an archive would look like a backup and not be one. Safe to run against a live node; the ledger snapshot is exact and the event log may lag by the last few events. Written `0600`: it contains the node's private key and operator token. |
| `aura backup --verify <f>` | Re-read an archive and check every digest against its manifest, without restoring. This is the one to run on a schedule — a backup nobody has ever read is a hypothesis. |
| `aura restore --in <f> --data <dir> [--force]` | Extract an archive into a data directory, verifying each file's digest as it lands and refusing any path that escapes the directory. Then it recomputes the ledger from the restored files and compares entry count and Merkle root against the manifest, so "the files copied" and "the evidence chain survived" stay separate claims. Refuses a non-empty target without `--force`, because pairing one node's identity with another's ledger produces checkpoints that do not verify. |
| `aura up --lease-ttl <d>` | How long this node's claim on the data directory survives without a renewal (default 10s). After an unclean stop this **is** the recovery time: a replacement waits it out before starting, while the node itself rebuilds in milliseconds. Lower it for faster recovery, at the risk of displacing a live-but-stalled node. |
| — | **One writer per data directory.** `aura up` takes a lease on the data directory and renews it on a timer; a second node on the same directory refuses to start and names the holder. If the holder dies the lease expires within 10s and a replacement starts on its own; a clean shutdown releases it immediately, so a rolling deploy costs no downtime. A node that *loses* its lease — stalled long enough for another to take over — stops at once without draining, because finishing writes at that point is the corruption the lease exists to prevent. |
| `aura rotate [--data <dir>] [--reason <text>] --yes` | Replace this node's signing key. Records a **key succession** (C4 v1.6) signed by both the outgoing key (authorization) and the incoming one (proof of possession), and re-encrypts every stored secret under the new key in the same transaction — the broker derives its box from the node's private key, so rotating without that step would leave every credential unopenable forever. The node must be stopped. Refuses to rotate a ledger that does not currently verify, and re-verifies afterwards. The retired private key is kept under `identity/retired/`: it signs nothing, and it is what opens a backup taken before the rotation. |
| `aura rotate --history` | Print which signing key was in force over which range of sequences, reconstructed by walking the succession records backwards from the key in `identity/`. |
| `aura verify [--data <dir>]` | Recompute the effect ledger's hash chain and Merkle tree, and check every checkpoint signature and witness countersignature — offline, no running kernel required. Exits nonzero if anything fails to verify. See [Security model](#security-model). |
| `aura version` | Version and the protocol/IR majors this binary speaks. |

### Evidence

Everything here is about proving, afterwards, what a node did — see
[Security model](#security-model).

| Command | Purpose |
|---|---|
| `aura witness [witness-url] [--port 9080]` | Anchor this node's ledger with a third party: present the signed head plus a consistency proof, and record the countersignature. With no URL, uses the public witness. Any node can act as a witness. |
| `aura witness audit [witness-url] [--full] [--port 9080]` | Follow a witness and hold it to what it published: verify its signed head, prove its history still extends the one you verified last time, and with `--full` rebuild its tree from the entries it serves. Exits non-zero if it has rewritten anything. See [Who watches the witness](#who-watches-the-witness). |
| `aura witness log [witness-url] [--from 1] [--limit 50]` | What a witness has vouched for, and for whom. |
| `aura receipt <effect-hash> [--out <file>] [--data <dir>]` | Build the portable evidence document for one sealed effect — entry, inclusion proof, signed head, witness countersignatures, cited attestations. |
| `aura receipt --verify <file>` | Check a receipt with no database, no node and no network. What a third party runs. |
| `aura bundle <session> [--out <file>] [--data <dir>]` | Assemble one session's audit bundle: trajectory, a verifiable receipt per sealed effect, and the model configurations behind them. |
| `aura bundle --verify <file>` | Check a bundle with no database, no node and no network. |
| `aura bom [session] [--out <file>] [--data <dir>]` | CycloneDX 1.6 ML-BOM of the models and Expertises that actually ran, built from the ledger rather than from configuration. |
| `aura audit [--since YYYY-MM-DD] [--until YYYY-MM-DD] [--out <file>] [--data <dir>]` | The report an auditor asks for, over the period they ask about: what acted, who authorized it, under which policy — with counts, a breakdown per capability and per signing operator, and a portable receipt per gated effect. See [Period audit reports](#audit-bundles). |
| `aura audit --verify <file>` | Check a period report with no database, no node and no network. |

### Talking to graphs

Flags must precede the positional message — `aura chat --graph echo "test"`, not
`aura chat "test" --graph echo` (the latter sends the flags as part of the text).

| Command | Purpose |
|---|---|
| `aura chat [--graph chat] [--port 9080] ["message"]` | REPL or one-shot conversation with a graph, streaming replies. |
| `aura do [--yes] [--port 9080] "goal"` | Natural-language goal → plan → registered graph → gated execution. |

### Connecting existing software

| Command | Purpose |
|---|---|
| `aura connect --openapi <url\|file> [--name x] [--base-url y] [--header "K: V"]` | Introspect an API and project its operations as Expertises. |
| `aura connect --ros ws://host:9090 [--name x] [--only "/arm/*"] [--action /name=pkg/action/Type] [--ask-action-types] [--header "K: V"]` | Read a robot's ROS 2 graph through rosbridge and project its topics, services and actions as Expertises. See [A robot](#a-robot-ros-2-through-rosbridge). |
| `aura observe --target <url> [--port 8080] [--out observed.jsonl]` | Proxy a running system and record the shape of its traffic. |
| `aura generate connector --from <recording> --name <name> [--base-url y]` | Turn a recording into a connector spec, for review. |
| `aura projections [--port 9080]` | List projections and each operation's mode. |
| `aura promote <projection> <op> --mode dry-run\|live\|disabled` | Change one operation's safety mode. |

### The marketplace

| Command | Purpose |
|---|---|
| `aura registry serve [--port 9091] [--data <dir>]` | Host a federable package registry. |
| `aura publish <skill-dir> [--registry <url>]` | Sign (Ed25519, auto-keygen) and upload an Expertise. |
| `aura add <org/cat/name>[@version] \| --capability <cap> [--registry <url>] [--yes]` | Download, verify hash + signature, show permissions, install. |
| `aura run <org/cat/name> [--sandbox none\|process\|wasm] [--env NAME] [--port 9080]` | Start an installed Expertise against the local node — spawns a process for `format: source`, or hosts it inside the running kernel's wazero sandbox for `format: wasm` (see [Wasm Expertises](#wasm-expertises)). |

### Debugging & observability

| Command | Purpose |
|---|---|
| `aura why [session] [--no-explain] [--port 9080]` | Walk a session's causal chain to the root cause; narrate it with the local LLM. |
| `aura replay <session> [--graph <id>] [--deny-gates] [--port 9080]` | Re-run recorded real inputs on the current graph and diff outputs, then diff the two sessions' sealed ledger entries against each other — same capability, decision and outcome, not just the same transcript (see [C4](spec/c4-ledger.md)). |
| `aura trace <session> [--otlp <url>] [--out <file>] [--port 9080]` | Export the causal log as OpenTelemetry traces. |
| `aura undo <session\|receipt> [--yes] [--port 9080]` | Reverse one effect, or every reversible effect of a session (reverse causal order), by re-delivering its original payload to the Expertise's declared `compensates` port. Each undo is itself a gated, sealed effect — see [C4](spec/c4-ledger.md). |

### Fleet

| Command | Purpose |
|---|---|
| `aura federate <remote-url> [--capability <cap>] [--port 9080]` | Proxy a remote node's Expertises into the local node. |

### Guarding an agent

| Command | Purpose |
|---|---|
| `aura guard --config <mcp-servers.json> [--dry-run] [--trust-annotations] [--port 9080]` | Front the MCP servers an agent already uses, so every tool call passes this node's policy, gate and ledger. `--dry-run` reports what would be registered and changes nothing. See [Guarding an agent's tools](#guarding-an-agents-tools). |
| `aura guard login --config <mcp-servers.json> [--server <name>] [--data <dir>] [--no-browser] [--wait 5m]` | Authorize this node with the HTTP servers in the file that ask for OAuth: it prints the authorization server's address, waits for the browser to come back, and keeps the grant in the data directory for `aura guard` to present and renew. A client secret, when a configured `clientId` has one, is read from `MCP_CLIENT_SECRET`. |
| `aura guard logout --config <mcp-servers.json> [--server <name>] [--data <dir>]` | Forget those grants. They are deleted here, not revoked at the authorization server. |
| `aura approvals [--json] [--port 9080]` | List the calls currently waiting for a human. |
| `aura approve <id> [--as <operator>] [--deny] [--shown <label>=<path>] [--shown-digest <label>=<alg>:<hex>] [--port 9080]` | Answer one of them. With `--as`, the answer is signed with that operator's key and sealed into the entry. With `--shown`, the file is hashed here and the digest goes inside that signature, so the record says what the approver was looking at — see [Signed approval](#signed-approval--who-allowed-it). |

### Who may approve

| Command | Purpose |
|---|---|
| `aura operator enroll <id> [--name "…"] [--port 9080]` | Generate a keypair under `~/.aura/operator/<id>` and enrol its **public** half. The node never holds the private key. |
| `aura operator add <id> --pubkey <base64> [--name "…"]` | Enrol a key generated elsewhere — the laptop-approves-a-remote-node case. |
| `aura operator list [--port 9080]` | Who may approve on this node, and who was revoked when. |
| `aura operator revoke <id> [--port 9080]` | Stop them approving anything further. Approvals they already gave stay valid and still verify. |
| `aura operator whoami <id>` | Print this operator's public key from the local keypair. |

### Credentials

| Command | Purpose |
|---|---|
| `aura secret set <name> [value] [--port 9080]` | Store a credential in the kernel, encrypted with the node identity key. Reads stdin when the value is omitted, keeping it out of shell history and the process table. |
| `aura secret ls [--port 9080]` | List configured secret **names**. There is no command, and no route, that returns a value. |
| `aura secret rm <name> [--port 9080]` | Forget one. |
| `aura token issue --capability <cap> [--label <l>] [--port 9080]` | Mint a scoped credential that may connect, register as *that* capability and spend the receipts it is handed — and cannot register a graph, read the ledger or enrol an approver. See [The credential broker](#the-credential-broker). |
| `aura token ls [--port 9080]` | List issued tokens by id, capability and label. Never the token itself: it is shown once, at issue. |
| `aura token revoke <id> [--port 9080]` | Revoke one. Effects it already sealed stay valid — revocation stops future use, it does not rewrite history. |

Reference a stored secret as `${secret:<name>}` in a projection header or
connector spec; it is resolved at call time against the receipt of the effect
being delivered. See [The credential broker](#the-credential-broker).

### Regression

| Command | Purpose |
|---|---|
| `aura regress [--sessions 25] [--graph <id>] [--json] [--fail-on-regression] [--deny-gates] [--port 9080]` | Replay recorded sessions against the current graphs and diff the **sealed effects**, grouped by capability and by the model each side cited. See [Regression testing against the ledger](#regression-testing-against-the-ledger). |

---

## Worked examples

End-to-end walkthroughs that chain the commands into something real. Each is
self-contained; run them from the repo root with the kernel built.

### Example 1 — A file-shaped voice loop (WAV → reasoning → WAV)

Compose three Expertises into one graph so a recorded sentence comes back as
recorded speech. This is the *batch* shape, deliberately: it uses the whole-file
ports (`ears.audio_in`, `mouth.audio_out`), so it is easy to drive with `curl`
and easy to read. The live, streaming version is the seeded `voice` graph — it
adds a fourth Expertise and uses the chunk ports instead; see
[Talking to it](#talking-to-it).

```powershell
# Start the node, then run the three driver skills (each in its own terminal):
.\kernel\aura.exe up
$env:PYTHONPATH="sdk\python\src"
cd skills\asr;  python main.py    # sensorial.asr.transcribe
cd skills\llm-chat; python main.py    # cognitive.llm.chat
cd skills\tts;  python main.py    # motor.tts.speak
```

Register a graph that wires them, then drive it (WAV in → WAV out):

```json
POST /v1/graphs
{
  "ir": "1", "graph_id": "voice-file", "origin": { "kind": "declared" },
  "nodes": [
    { "ref": "ears",  "resolve": "sensorial.asr.transcribe" },
    { "ref": "brain", "resolve": "cognitive.llm.chat" },
    { "ref": "mouth", "resolve": "motor.tts.speak" }
  ],
  "edges": [
    { "from": "client.audio_out", "to": "ears.audio_in" },
    { "from": "ears.text_out",    "to": "brain.text_in" },
    { "from": "brain.text_out",   "to": "mouth.text_in", "gate": "none" },
    { "from": "mouth.audio_out",  "to": "client.audio_in" }
  ]
}
```

Use a `graph_id` of your own — registering one called `voice` would overwrite
the seeded streaming graph. The `"gate": "none"` is not optional decoration:
speaking is `motor.*`, so without it the kernel gates the edge and the reply
waits for a human click ([Security model](#security-model)).

The two model hops stream internally, but the audio at each end of *this* graph
is a whole file — a reply is spoken once the clause is synthesised, not while
it is being written. The whole exchange is recorded either way: `aura why
sess-…` narrates it, `aura trace` ships it to your observability stack.

### Example 2 — Make a legacy API AI-operable

Take an existing API from zero to "run it by talking to it" in three commands.

```powershell
.\kernel\aura.exe connect --openapi https://crm.internal/api/openapi.json --name crm
#  projection "crm" registered: 40 operations — reads live, writes disabled

.\kernel\aura.exe promote crm create-user --mode dry-run     # inspect first
# then, once you trust it:
.\kernel\aura.exe promote crm create-user --mode live

# with the planner skill running:
.\kernel\aura.exe do "create a user named Grace Hopper in the crm"
#  plan › Use motor.api.crm.create_user …
#  gate › Approve delivery to s1.request_in?  [y/N]: y
#  result ‹ { "ok": true, "status": 201, "body": { "id": 99, "name": "Grace Hopper" } }
```

The CRM's code was never touched; the write happened only after a human approved.

### Example 3 — Build, publish, and install an Expertise

Author an Expertise, publish it signed, and install it by capability elsewhere.

```powershell
# scaffold: a directory with expertise.yaml + main.py (see "Writing an Expertise")
.\kernel\aura.exe registry serve                       # host a registry (port 9091)
.\kernel\aura.exe publish .\my-skills\invoice-ocr\     # zip + sign (Ed25519) + upload
#  published acme/vision/invoice-ocr@1.0.0 — signed with key QMJ…

# on another machine / node:
.\kernel\aura.exe add --capability sensorial.ocr --registry http://registry.internal:9091
#  resolved capability "sensorial.ocr" → acme/vision/invoice-ocr
#  permissions: egress_http []  filesystem none  → install? [y/N]: y
.\kernel\aura.exe run acme/vision/invoice-ocr
```

Republishing the same version with different bytes is refused; a different key
cannot hijack the package id.

### Example 4 — Edge + cloud with federation

Keep private inference local, borrow heavy reasoning from a bigger node.

```powershell
# On the edge box (has the OCR skill, keeps documents on-prem):
edge> .\aura.exe up --port 9080

# On the cloud node (has a large LLM):
cloud> .\aura.exe up --port 9080

# From the edge box, borrow the cloud's reasoning capability:
edge> .\aura.exe federate http://cloud-node:9080 --capability cognitive
#  → the edge node now resolves cognitive.llm.chat, executed on the cloud node,
#    while OCR stays local. If the link drops, the edge keeps serving what it has.
```

### Example 5 — Expose everything to Claude Code / Cursor

Every connected Expertise becomes an MCP tool with one line.

```powershell
claude mcp add --transport http aura http://localhost:9080/mcp
#  In your MCP client, tools/list now shows logical_echo, cognitive_llm_chat,
#  sensorial_api_crm_list_users, …  — read tools run directly; action tools
#  (motor.*) are refused pending human approval, by design.
```

**These five are illustrations of the shape, not copy-paste recipes** — they
assume an API, a camera or a registry you supply. For a path that runs as
written, see [Install & quickstart](#install--quickstart); for Expertises you can
read and copy today, see [`expertise/`](expertise/) — [`expertise/echo/`](expertise/echo/) is
the minimal one, [`expertise/postgres-cdc/`](expertise/postgres-cdc/) a `sensorial`
Expertise wrapping an external system, [`expertise/model-manager/`](expertise/model-manager/)
a `motor` Expertise that acts on the world.

---

## The control plane UI

The frontend ([`ui/`](ui/), React 19 + Vite + TypeScript, internationalized with
react-i18next — English base, Spanish included) is **built into the binary** via
`go:embed`. `aura up` serves it at `http://localhost:9080` with no Node process at
runtime. Six views, opening on the Studio:

- **Studio** — the home screen, and the only surface for building and running.
  A palette of live Expertises, a canvas you drag and wire on, an inspector for
  every C2 field an edge carries, undo/redo, multi-select and box-select,
  copy/paste/duplicate, zoom controls, fit, tidy, a minimap, and an IR drawer
  that round-trips text both ways. State a goal instead and the planner
  compiles a graph onto the same canvas.

  It replaced two views. Canvas could draw a graph but never showed one
  working; Operate could run one but showed it as a list beside a result. The
  graph you edit is the graph that lights up, in the same coordinates.

  Editing is on while nothing runs and goes read-only the moment a session
  starts — a node that moved must never be ambiguous between "I dragged it"
  and "something happened". Planning is not live (the planner emits one
  complete `std/plan@1`, so the graph appears whole); execution is, because
  every envelope names its node. It costs the node nothing: those envelopes
  already arrive on the session's socket, and activity is batched to one render
  per animation frame.

  Its right column is tabbed: the **inspector** for whatever is selected, the
  **activity** of the running session, or **conversation** — which is where
  the old Chat and Voice screens went. Typing and talking were never two
  features (both open a session, push input through a client port and render
  what returns), so they are one panel with a transport toggle:

  - *Text* runs whichever registered graph you pick, usually `chat`, and
    answers human-approval gates inline with Approve/Deny.
  - *Voice* runs the `voice` graph — four Expertises at once, six client ports.
    Your words appear as you speak them, the reply is spoken back as it is
    written, and speaking over it stops it.

  They stay two graphs rather than one graph with a setting, because that is
  what they are; the toggle swaps the session. Switching back to text, or
  leaving the panel, releases the microphone.
- **Expertises** — the live capability catalog, color-coded by type, with each
  Expertise's ports, schemas, and description.
- **Projections** — connect an OpenAPI spec by pasting it, and flip each
  operation between `disabled` / `dry-run` / `live`.
- **Graphs** — the registered graphs and their IR.
- **Sessions** — every session with error badges; click one to inspect its causal
  event log inline (the raw material behind `aura why`).
- **Reference** — every command, all five contracts in full, every JSON Schema
  and every enumeration. See below.

### The canvas

An Expertise palette fed from the live catalogue, draggable nodes, port-to-port
wiring that lights up only schema-compatible targets, pan and zoom, and an
inspector exposing every C2 field an edge carries — `gate`, `qos`,
`speculative`, `deadline_ms`, `priority` — with what each one does rather than
its name alone. An IR drawer round-trips text in both directions, so a graph can
be pasted in, drawn on, and copied back out.

**Editing.** Undo/redo, multi-select, Shift-drag box select, copy/paste/
duplicate, delete, zoom with a readout, fit and tidy. Beyond that:

- **Right-click anything.** The canvas, a node, an edge and a note each get
  their own menu, built for that target rather than one menu greying out most
  of itself.
- **Double-click the canvas** to add an Expertise *where you clicked*, by typing.
  Arrows move, Enter picks; the palette on the left stays the thing you browse.
- **Double-click an edge** — or pick *Insert Expertise here* — to splice a node
  into an existing connection. The upstream half keeps that hop's `deadline_ms`
  and `priority`, because those described the hop and still do, while rule 5's
  gate moves to whichever half now ends at a motor Expertise.
- **Double-click a node** to rename it in place. A ref that C2 would reject, or
  one already taken, is refused rather than silently corrected.
- **Align and distribute** a multi-selection, from its menu.
- **Sticky notes** (`N`), draggable, resizable, five colours. They live in
  local storage beside the positions and are deliberately *not* in the IR: a
  note is a fact about a person's understanding, and two graphs differing only
  in their prose have to stay byte-identical on the wire.
- **`Ctrl+Shift+C` / `Ctrl+Shift+V`** copy and paste the whole graph as IR
  through the system clipboard — a workflow you can paste out of a chat
  message, which is the interop trick worth stealing.
- **Turn a node off** (`D`). It stays on the canvas, faded and struck through,
  and vanishes from the IR: every path that ran through it is reconnected
  around it, joining each input to each output. Bypassing a converter can leave
  two ports wired together that do not fit, and the validator says so —
  against the node you switched off, since the edge showing it was synthesised
  and has no box to click.
- **Frames** (`G`), to say "these four are the retry path". A frame carries what
  it holds when you drag it, and membership is geometric rather than a stored
  list: drag a node in and it joins, drag it out and it leaves, with nothing to
  go stale when a node is renamed or deleted.
- **Pin a node's output**, so the rest of the graph can be worked on without
  running the slow, expensive or irreversible part of it. See below.
- **Version history** (`H`) — every version of this graph the node ever had.
- **`?`** lists every shortcut, from the same table the menus take their hints
  from, so the two cannot drift.

Notes, frames and the on/off state live in local storage beside the positions,
for one reason: C2 has no field for any of them and must not gain one. Two
graphs that run identically have to stay byte-identical on the wire, or
`aura verify` starts comparing prose and layout.

### Pinned outputs

Pin a node and the kernel stops dispatching to it: whatever you pinned becomes
its output, and the Expertise does not run. Iterate on what consumes a model's
answer without paying for the model; build the branch that handles an API's
response without calling the API.

Every workflow tool has some version of this. What is different here follows
from what this runtime claims about itself — that its record of what happened
is true — and it costs three rules:

1. **Refused in `published` mode.** A pin is a development affordance. On a
   public network, a session whose outputs were chosen by whoever opened it is
   not evidence of anything, and the honest response is to refuse rather than
   to annotate.
2. **Announced on the chain.** Every pinned delivery emits a `status` naming
   the node before the payload it stands in for, and that status goes in the
   causal log, so `aura why` shows it. A reader who has never heard of pinning
   still cannot mistake a pinned output for the Expertise's own work.
3. **Validated against the manifest.** The port has to be one the node really
   has, and the schema has to be the one that port declares. A pin that could
   not have come out of that node is a lie everything downstream would believe.

```
$ aura why <session>
  status  pinned  node=eco port=text_out
          output supplied by the caller; eco was not run
  data    eco.text_out  {"text":"PINNED ANSWER"}
```

Pins ride on `config_update`, which C3 already has, and only before the first
data envelope: changing what a node produces halfway through would leave one
session id describing two different graphs.

### Version history

`SaveGraph` appends a revision whenever a registration changes the document,
keyed by the **SHA-256 of the IR**. That digest is what makes a version a fact
rather than a timestamp: two revisions with the same digest are the same graph.
Re-registering something unchanged adds nothing, which matters because `aura up`
re-seeds its example graphs on every launch.

```
GET /v1/graphs/{id}/revisions       every version, newest first
GET /v1/graphs/{id}/revisions/{n}   one version's IR
```

Loading an old version puts it on the canvas and leaves it there, unregistered.
It does not roll the node back — that would make the history a thing you can
rewrite, and the one property worth having is that it only ever grows. Register
the restored graph and the list gains an entry whose digest matches the old
one, which says exactly what happened: you went back, deliberately, at a known
time.

**The IR it emits is spec-pure.** No coordinates, no editor keys: a graph drawn
here is byte-comparable with one written by hand. Positions live in the
browser's local storage keyed by graph id, and a graph opened on a machine that
has never seen it is laid out from its topology instead.

Validation runs the C2 rules the executor will run, while you draw, and never
outranks it. Rule 5 (the motor-gate invariant) is reported by node mode, because
`local` repairs an omitted gate and `published` refuses the session. Rule 6
(speculation into a motor Expertise, or beside a human-approval gate) and rule 2
(port schema compatibility) block registration outright.

**Replicas are shown once.** The catalogue holds one entry per live
*connection*, so two processes serving one Expertise are two entries. The palette
groups them into one row with a `×2` badge, and "how many Expertises satisfy this
capability" counts distinct Expertises — reporting two would send an author looking
for a second implementation that does not exist. See
[Expertises outlive their node](#expertises-outlive-their-node).

**The live rail** on the left is what the node is running, whether or not this
UI put it there. A graph registered by `aura do`, brought by a federated peer or
instantiated by a webhook route appears there with its live session count, event
count and error count. While *Following* is on the canvas opens a graph that
appeared on its own — guarded so it never discards an unregistered drawing in
progress.

### The reference

Every CLI command grouped as this guide groups them, the five frozen contracts
in full, every JSON Schema and every contract enumeration — searchable, and
served by the node itself, so it works with no network.

None of it is written by hand. `scripts/gen_ui_reference.py` generates it from
this guide's command tables, the binary's own usage block and `spec/`, and CI
fails when the generated file is stale **or when the binary offers a command
this guide never documented**. "The reference is complete" is therefore a
checked claim rather than an intention.

To develop the UI against a running kernel:

```powershell
cd ui
npm install
npm run dev      # Vite dev server on :3000, proxying API + WS to the kernel
npm test         # graph model, editing, conversation, i18n (node:test, needs node 22.6+)
npm run build    # emits into kernel/internal/gateway/ui/dist (re-embed: rebuild the kernel)
```

Regenerate the reference after changing a command table, a contract or a schema:

```powershell
python scripts/gen_ui_reference.py          # write
python scripts/gen_ui_reference.py --check  # what CI runs
```

---

## Writing an Expertise (the SDK)

An Expertise is the smallest publishable unit. It is a directory with a manifest
(`expertise.yaml`), the code, and its dependencies. The Python SDK
([`sdk/python/`](sdk/python/), the `aura` package) handles the connection,
registration, causality, and idempotency — you write handlers.

**`expertise.yaml`** (contract C1) declares identity, type, capability, and typed
ports:

```yaml
id: "acme/logical/uppercase"       # org/category/name — a global identity
version: "1.0.0"
protocol: "1"

name: "Uppercase"
description: "Uppercases the text it receives."   # the planner READS this
capability: "logical.uppercase"                   # <type>.<function> — resolvable
type: logical

format: source
runtime: { language: python, version: ">=3.11" }

ports:
  ingress:
    - name: text_in
      schema: "std/text@1"                        # every port MUST declare a schema
  egress:
    - name: text_out
      schema: "std/text@1"

permissions:                                      # capability-based; unlisted = denied
  egress_http: []
  filesystem: none
  channels: declared-only
```

**`main.py`** — connect, register, handle:

```python
from aura import Context, Skill

skill = Skill()                    # reads expertise.yaml from the working directory

@skill.on("text_in")
async def handle(ctx: Context) -> None:
    text = (ctx.payload or {}).get("text", "")
    await ctx.emit("text_out", {"text": text.upper(), "final": True})

if __name__ == "__main__":
    skill.run()                    # connects to the kernel, reconnects forever
```

Run it from its own directory — the SDK reads `expertise.yaml` from the working
directory — with `python main.py`. Point it elsewhere with
`AURA_WS_URL=ws://host:9080/ws/skill`, or install and run it from the registry
with `aura run acme/logical/uppercase`.

**The credential is found, not configured.** A node binds loopback and mints a
bearer token by default, and `/ws/skill` sits behind it like every other route.
Both SDKs resolve it exactly where the CLI does — `AURA_TOKEN`, then
`~/.aura/node.token` — so an Expertise started by the same user on the same machine
needs nothing. Pass one explicitly with `Skill(token=...)` in Python or
`createNode({ token })` in TypeScript when the node keeps its data elsewhere; a
node started with `--no-auth` has no token file and asks for no credential, and
an empty string means "send nothing". An Expertise refused for want of one logs the
401 and what to do about it rather than retrying in silence.

**Key design points.** Expertises connect *out* to the kernel (inversion of control),
so they traverse NAT and corporate firewalls without inbound ports. The `Context`
gives you `emit` (a causally-linked reply), `status`, `error`, and `done`; every
message it sends is automatically chained to the one that caused it and given an
idempotency key. Handlers should be idempotent — delivery is at-least-once by
contract.

**An Expertise that acts can tell what it was handed.** A delivery into a
`motor.*` Expertise carries the hash of the ledger entry that sealed it, and
the handler reads it as `ctx.receipt` — empty on every delivery that is not a
sealed effect. So the code that is about to touch the world can refuse what the
node did not authorize and record, and can carry the reference into whatever it
acts on, where it will sit next to that system's own log:

```python
@skill.on("plan_in")
async def apply(ctx: Context) -> None:
    if not ctx.receipt:
        await ctx.error("result_out", "not a sealed effect; nothing was done")
        return
    cluster.apply(ctx.payload, approval=f"aura:{ctx.receipt}")
```

`GET /v1/ledger/entries/<receipt>` is the entry it names. It is a reference and
not a credential; the [credential broker](#the-credential-broker) is what
exchanges one for a secret.

### Expertises outlive their node

The other half of "Expertises connect *out*": they reconnect forever by contract,
so stopping a node does not stop them. They keep retrying and attach to
whichever node comes up next — which is what lets a node restart without an
operator restarting ten processes behind it, and is also how you end up with
two of everything.

The usual way in: `Ctrl+C` is clean (`aura up` stops the children it started),
but a `kill -9`, a crashed terminal or a node killed by the OS is not, and the
next `aura up --with-examples` starts a second set beside the survivors. The
symptoms are a doubled catalogue and sessions landing on a process nobody
remembers starting.

**Running N replicas of an Expertise is supported and deliberate** — the registry
round-robins between them, so N copies really do serve N times the sessions.
So the node does not refuse a second connection. It says so, once, at the
moment it happens:

```
level=WARN msg="skill has more than one connection"
  skill=example/cognitive/llm-chat instances=2
  note="deliberate for replicas; otherwise a process outlived an earlier node"
```

On the registration event rather than at startup, because that is the only
place it is knowable: a reconnecting orphan can arrive ten seconds after the
node finished booting, long after any startup check has run and reported all
clear. `aura up --with-examples` additionally skips launching an Expertise that is
already attached when it looks, and reports it as `already up`.

If it was not deliberate, stop the extra processes (`pkill -f expertise/` on Unix,
`Get-Process python3.13 | Stop-Process` on Windows) and start them again.

### Standard schemas

Ports reference versioned schemas. The `std` namespace ships these, as
executable JSON Schemas in [`spec/schemas/std/`](spec/schemas/std/) that the
conformance suite checks — not just as prose:

| Schema | Shape |
|---|---|
| `std/text@1` | `{ "text": string, "final": bool? }` |
| `std/status@1` | `{ "state": "working"\|"done"\|"error", "detail": string? }` |
| `std/document@1` | `{ "mime": string, "bytes_b64": string, "uri": string? }` |
| `std/transcript@1` | `{ "text": string, "final": bool, "replace": bool?, "utterance": string?, "confidence": number? }` |
| `std/audio-chunk@1` | `{ "pcm_b64": string, "sample_rate": int, "channels": int?, "final": bool?, "seq": int?, "ref": string? }` |
| `std/api-request@1` | `{ "params": obj?, "query": obj?, "headers": obj?, "body": any? }` |
| `std/api-response@1` | `{ "ok": bool, "status": int, "body": any?, "dry_run": bool?, "error": string? }` |
| `std/confirmation@1` | `{ "question": string, "options": [string], "held": string, "to_ref": string?, "to_port": string? }` |
| `std/plan@1` | `{ "reasoning": string, "graph": <C2 IR>, "inputs": [...] }` |

**`text` and `transcript` are not interchangeable.** In `std/text@1`, `text` is
a *delta* — a streaming Expertise emits one per token and the consumer
concatenates. In `std/transcript@1` it *replaces* the previous hypothesis,
because a speech recogniser re-decodes its whole buffer and hypothesis 3 is not
hypothesis 2 plus a suffix. Carrying speech partials as `std/text@1` would make
every consumer that concatenates produce garbage, which is why they are
separate schemas on separate ports.

### Wasm Expertises

`format: wasm` (Phase 3, [kernel/internal/wasmrt](kernel/internal/wasmrt)) is
the other way to write an Expertise, for one specific case: a synchronous,
`logical`/`motor` transform where you want `permissions.filesystem` to be a
sandbox the kernel actually enforces, not a line `aura add` merely prints
before install. It compiles to a `.wasm` binary (`GOOS=wasip1 GOARCH=wasm go
build`, or any other WASI-targeting toolchain — TinyGo, Rust, C) and is
hosted **inside the kernel process**, never as a separate one: `aura run`
detects `format: wasm` in the installed manifest and `POST`s the compiled
module to the running kernel (`POST /v1/skills/wasm`) instead of spawning
anything.

The guest contract is deliberately narrow — a WASI **command** module (the
same model as a CGI script: one instantiation per delivery, not a long-lived
process), exactly one ingress and one egress port. The kernel writes the
delivered payload to the guest's stdin and closes it; the guest writes its
reply payload to stdout and exits 0, or writes an error to stderr and exits
non-zero:

```yaml
format: wasm                    # instead of source
ports:
  ingress: [{ name: text_in, schema: "std/text@1" }]   # exactly one of each
  egress:  [{ name: text_out, schema: "std/text@1" }]

permissions:
  filesystem: "read:/data/lookup"     # or write:<path>, or omit for none — a
                                       # WASI directory preopen, enforced not declared
  egress_http: ["api.example.com"]    # exact hostnames only; omit or [] for none
```

Both permissions are enforced, not just shown to a human at install time
(`aura add`). `filesystem` is a WASI directory preopen — with no grant a
guest cannot open a single file; with one, it is confined to exactly that
directory. `egress_http` is a purpose-built host import (`env.http_fetch`,
since WASI preview1 has no sockets at all): the guest owns its own request
and response buffers, and the kernel only completes a fetch when the URL's
hostname is an **exact** match in the list — no prefix or suffix matching.
The permission travels on each delivery's own `context.Context`, so two
Expertises with different grants running at the same time never see each
other's — see [kernel/internal/wasmrt](kernel/internal/wasmrt).

`sensorial`/`cognitive` Expertises that need to stream stay `format: source` — a
WASI command module runs once and exits, so there is no guest contract yet
for an Expertise that emits more than one reply per delivery.

---

## Runtime Expertise config

Every Expertise can declare tunable parameters — not just LLM knobs like
`temperature`/`max_tokens`, but anything: a timeout, a confidence
threshold, a storage path. A `config` block in `expertise.yaml` (C1, additive)
declares what exists; it does **not** declare the current value, since a
published manifest is immutable (C1 rule 1) — a live value can't live
inside it.

```yaml
config:
  - key: "temperature"
    type: float                 # string | int | float | bool | enum
    default: 0.7
    min: 0.0
    max: 2.0
    description: "Sampling temperature."
    restart_required: false     # true = only applies on the skill's next connect
```

Effective values resolve outside the manifest, in ascending priority:
**declared `default`** → **a `--config` file given to `aura up`** (git-friendly,
re-read at every kernel start) → **a live override** set via the UI or
`PUT /v1/skills/config?id=<id>` (persisted by the kernel, survives restarts).
The Expertises tab in the control-plane UI renders a form from the declared
schema for any connected Expertise that has one — no code to write to get an
editor; and the same effective values are what a `--config` file expresses
as plain YAML for reproducible defaults:

```yaml
# aura.config.yaml
skills:
  "deepaxiom/cognitive/llm-chat":
    temperature: 0.3
    max_tokens: 2048
  "deepaxiom/memory/context-window":
    max_context_tokens: 6000
    trim_strategy: "summarize"
```

```powershell
.\kernel\aura.exe up --config aura.config.yaml
```

An Expertise reads its starting values off `skill.config` (populated from the
kernel's registration ack) and gets pushed a live update — same dict,
in place — if a value changes while it's connected, unless every changed
key is `restart_required`, in which case it takes effect on the Expertise's
next reconnect. An Expertise that never declares `config` is unaffected; this is
opt-in and fully backward compatible with every Expertise written before it
existed. `expertise/llm-chat` (`temperature`, `max_tokens`, `system_prompt`,
`context_window`) and `expertise/memory-context` (below) are the worked
examples to copy.

---

## Connecting existing software

You do not *write* an adapter for a legacy system — you *generate* one by
introspection.

```powershell
.\kernel\aura.exe connect --openapi https://my-erp.com/api/spec.json
#  projection "my-erp" registered: 214 operations
#    reads ACTIVE (read-only)  ·  writes DISABLED
#    enable one:  aura promote my-erp create-invoice --mode dry-run
```

Every operation in the spec becomes an individual Expertise: read operations get the
`sensorial.api.*` capability and go live immediately; write operations get
`motor.api.*` and start **disabled**. Path/query parameters and request bodies are
mapped onto `std/api-request@1`, and each operation's description is written so a
planner can read it and know how to call it.

Four safeties protect the target system, always:

1. **Read-only by default** — nothing writes until you say so.
2. **Explicit per-operation promotion** — you enable one write at a time.
3. **Dry-run mode** — `--mode dry-run` returns the exact request it *would* send
   without sending it.
4. **Human approval** — every edge into a write is gated by the kernel itself
   (see [the motor-gate invariant](#security-model)).

```powershell
.\kernel\aura.exe projections                                # see modes
.\kernel\aura.exe promote my-erp create-invoice --mode dry-run
.\kernel\aura.exe promote my-erp create-invoice --mode live  # real writes now
```

The projection host runs in the binary but talks to the kernel as an ordinary
client — it has no special privileges, and the target system's code is never
touched.

### When there is no OpenAPI document

Introspection needs something to introspect. The common case is the opposite:
one endpoint on a backend nobody documented. Writing a full OpenAPI spec for an
API you only need three calls from is not a reasonable price, and neither is
hand-writing an Expertise.

A declarative connector — a small Expertise that reads a few lines of YAML and
registers each operation as an ordinary Expertise — does the same job as the
OpenAPI projection without an OpenAPI document. It is not part of this
repo's first-party Expertises, but the shape is a few lines of `Skill`/`Context`
glue (see [Writing an Expertise](#writing-an-expertise-the-sdk)) reading a spec like:

```yaml
name: legacy-erp
base_url: http://erp.internal
headers:
  Authorization: "Bearer ${ERP_TOKEN}"      # from the environment, never the file
operations:
  - { op_id: get-order,    method: GET,  path: /orders/{id}, params: [{name: id, in: path}] }
  - { op_id: create-order, method: POST, path: /orders }
```

and registering `sensorial.api.legacy_erp.get_order` (live) and
`motor.api.legacy_erp.create_order` (disabled until promoted) against it —
same four safeties, same capabilities, same gate as the OpenAPI path. The
difference is where it runs: this is an **Expertise**, not kernel code, so it
installs from the registry like anything else and never grows the binary
that ships to an edge device.

Promotion needs no new mechanism either — a per-operation `mode` is declared
[runtime config](#runtime-expertise-config), so the kernel validates it, persists it
across restarts, and pushes it to the running connector live:

```powershell
# or just flip it in the Skills tab of the UI
curl -X PUT "localhost:9080/v1/skills/config?id=connector/motor/legacy-erp-create-order" `
     -H "Content-Type: application/json" -d '{\"mode\":\"dry-run\"}'
```

Credentials are read from the environment (`${VAR}`), never written in the spec,
and are never served back by the API — `GET /v1/projections` redacts header
values while keeping their names, so an operator can see that auth is configured
without the control-plane handing out the key.

### Not writing the spec either

If the system is already running and already being used, you can skip the YAML
too. Put a proxy in front of it, use the app normally, and the shapes of its
real calls become the connector:

```powershell
.\kernel\aura.exe observe --port 8080 --target http://localhost:3000
#   point your app at :8080 and click around for a few minutes

.\kernel\aura.exe generate connector --from observed.jsonl --name my-app
#   6 call(s) observed → 2 operation(s): 1 read, 1 write
```

Derived-from-traffic beats hand-written for the same reason `aura replay`
exists: recorded traffic is what the system actually does, not what someone
believed it did. Calls that differ only by an id are folded into one operation
with a `{param}`.

**What a recording contains is narrow by construction.** Only method, path,
query parameter *names*, the *shape* of request bodies (key names and JSON
types), and status codes are written down. Never a header value, never a query
value, never a body value — so a recording is usually something you can paste
into an issue without scrubbing it. One caveat that is on you: the path is
recorded verbatim, so an API that puts a token *in the path* puts it in the
recording.

The generated file is opened for review and never executed. Everything in it is
an inference about someone else's system, so a human confirms it before it can
act — the same principle as writes starting disabled.

### When the app is yours

Both paths above wrap a system from the outside. When you own the code, the
cheapest integration is the app announcing itself — no spec to write, no adapter
to keep in sync with the logic it wraps:

```ts
import { createNode } from "@deepaxiom/aura";

const aura = createNode({ org: "acme", app: "shop" });

aura.expose("get-order",    ({ id }) => db.orders.find(id), { params: ["id"] });
aura.expose("create-order", (input) => db.orders.create(input), { write: true });

await aura.start();
```

That is the whole integration. Those two functions are now
`sensorial.api.shop.get_order` and `motor.api.shop.create_order`: resolvable in
graphs, readable by the planner, callable as MCP tools, and — because the second
declares `write: true` — gated for human approval on every edge that reaches it,
including in graphs whose author forgot to ask for one.

The package ([`sdk/node/`](sdk/node/), `@deepaxiom/aura`) has **no runtime
dependencies** — it uses the WebSocket built into Node 22+ and the browser — and
its types are generated from `spec/schemas/`, so they cannot drift from the
frozen contracts. It also carries a typed session client, which is what a
frontend uses instead of copying the control plane's `useSession.ts`:

```ts
const session = await openSession("chat", { onEnvelope: render });
const id = session.sendText("hello");
session.cancel(id);            // abandon it; nothing further arrives
```

A thrown error becomes `{ ok: false, status: 500, error }` rather than a dead
Expertise: the caller asked a question and gets an answer it can act on.

### Events coming the other way (webhooks)

Expertises dial *out* to the kernel, which is what lets them run behind NAT with no
inbound ports. Webhook senders do the opposite: Stripe or GitHub dials in, and
cannot reach an Expertise that has no address. So inbound HTTP is the one piece of
connectivity that has to live in the kernel — it is transport, not integration.

Declare a route, and the kernel gives you a URL to hand to the sender:

```powershell
$env:STRIPE_SECRET = "whsec_..."          # the kernel reads it, never stores it

curl -X POST localhost:9080/v1/ingress -H "Content-Type: application/json" `
     -d '{\"name\":\"stripe\",\"graph\":\"billing\",\"secret_env\":\"STRIPE_SECRET\"}'
#  → { "url": "/hooks/stripe", ... }
```

Every delivery is HMAC-SHA256 verified against that secret, compared in
constant time, and opens **its own session** on the target graph — so a webhook
gets the same causal event log as anything else and `aura why <session>`
explains what one event caused. A valid signature replayed over a modified body
is rejected, which is the attack that matters.

Verification is on by default: a route with no `secret_env` is refused at
declaration rather than quietly becoming an unauthenticated public endpoint that
injects into a graph. Accepting unsigned deliveries is possible but has to be
asked for (`"unsigned": true`). Routes are listable and revocable
(`DELETE /v1/ingress/{name}`) — an inbound URL you cannot revoke is a problem in
itself — and listing never returns the secret, only the name of the variable it
comes from.

### A row change becomes a causal event (Postgres CDC)

Legacy systems with no API are common enough to name as their own case:
[`expertise/postgres-cdc`](expertise/postgres-cdc) turns Postgres's own logical
replication stream into ordinary `sensorial.postgres.cdc` events — an Expertise,
like every connector above, not a kernel feature.

```bash
ALTER SYSTEM SET wal_level = logical;   # once, on the source database; then restart it

PG_CDC_DSN="host=... dbname=... user=... password=..." \
    cd expertise/postgres-cdc && PYTHONPATH=../../sdk/python/src python main.py
```

It uses `test_decoding` — built into Postgres core since 9.4, so there is
nothing to install on the target database. One `watch_in` message starts the
stream; it keeps emitting `std/db-change@1` events (`{ table, op, columns,
lsn }`, one per row change) until the session cancels it. `config.tables`
narrows it to specific `schema.table`s; the default is every table in the
database. The DSN is read from `PG_CDC_DSN`, not a `config` field — `config`
values are readable over `GET /v1/skills/config`, and a connection string
carries a password.

### A robot: ROS 2 through rosbridge

A robot's software already speaks ROS 2, and most ROS 2 robots can run
[rosbridge](https://github.com/RobotWebTools/rosbridge_suite), which puts the
graph behind one WebSocket. `aura connect --ros` reads the graph through it and
projects it the way `--openapi` projects an API. This is the real output, from
CI, against turtlesim:

```text
$ aura connect --ros ws://127.0.0.1:9090 --name turtle
robot "turtle" projected from ws://127.0.0.1:9090: 12 operations

  ● live     SUB   /turtle1/cmd_vel                   geometry_msgs/msg/Twist
  ○ disabled PUB   /turtle1/cmd_vel                   geometry_msgs/msg/Twist
  ● live     SUB   /turtle1/color_sensor              turtlesim/msg/Color
  ● live     SUB   /turtle1/pose                      turtlesim/msg/Pose
  ○ disabled CALL  /clear                             std_srvs/srv/Empty
  ○ disabled CALL  /kill                              turtlesim/srv/Kill
  ○ disabled CALL  /reset                             std_srvs/srv/Empty
  ○ disabled CALL  /spawn                             turtlesim/srv/Spawn
  ○ disabled CALL  /turtle1/set_pen                   turtlesim/srv/SetPen
  ○ disabled CALL  /turtle1/teleport_absolute         turtlesim/srv/TeleportAbsolute
  ○ disabled CALL  /turtle1/teleport_relative         turtlesim/srv/TeleportRelative
  ○ disabled GOAL  /turtle1/rotate_absolute           ?  type unknown: --action /turtle1/rotate_absolute=<pkg/action/Type>

  9 that act on the robot are off. Turn one on, first without sending anything:
    aura promote turtle <op> --mode dry-run
  details: aura projections
```

| In the graph | Operation | Capability | Starts |
|---|---|---|---|
| A topic with a type | `SUB`, read it | `sensorial.ros.<robot>.read.<name>` | live |
| A topic some node other than the bridge subscribes to | `PUB`, publish to it | `motor.ros.<robot>.publish.<name>` | disabled |
| A service | `CALL` | `motor.ros.<robot>.call.<name>` | disabled |
| An action | `GOAL`, send a goal and stay with it | `motor.ros.<robot>.goal.<name>` | disabled |

Every service is `motor`. ROS does not say which services only look, and
`/reset` reads like a query. A topic nobody listens to gets no `PUB`: the pose
above is published by turtlesim and read by nobody else, so there is nothing to
send it to.

Left out unless you ask for them: the bridge's own names (`/rosapi/*`,
`/client_count`, `/connected_clients`), and what every ROS 2 node carries
whatever it does, which is `/rosout`, `/parameter_events` and each node's
parameter and type-description services. A five-node robot would otherwise show
forty operations that are not what it is for, and `set_parameters` is real
power over a node. `--only` narrows the projection to names that match a
pattern (`*` is any run of characters, slashes included, so `--only "/arm/*"`
means the arm). A pattern that names something left out gets it.

**Action types are named by you.** rosbridge learns an action's type by asking
rosapi, and on ROS 2 Jazzy that one question (`/rosapi/action_type`) crashes
rosapi. Every rosapi service is then gone until the bridge restarts. This was
seen on the real robot, not read anywhere. So by default the types are not
asked: an action shows up with `?`, and promoting it is refused with `409`,
naming the flag that fixes it:

```text
aura connect --ros ws://127.0.0.1:9090 --name turtle \
    --action /turtle1/rotate_absolute=turtlesim/action/RotateAbsolute
```

`--ask-action-types` asks rosapi anyway, for a release where it works.
Connecting again keeps every mode you set, for each operation whose name, kind
and type are unchanged.

**Calling them** uses the same `std/api-request@1` as any projection: the
message goes in `body`, options in `query`.

| Operation | Options in `query` | What comes back |
|---|---|---|
| `SUB` | `count` (default 1; 0 is until cancelled), `throttle_ms`, `timeout_ms` (default 5000 for one message) | `{ok, body: <message>}` for each message, then `{done}` when `count` is not 1 |
| `PUB` | none | `{ok, body: {sent: true}}` |
| `CALL` | none, and the request's deadline goes to the bridge as its timeout | `{ok, body: <response>}`, or `ok: false` with the service's own sentence |
| `GOAL` | `feedback_ms`, at most one feedback that often | `{ok, body: {status: "executing", feedback}}` as it runs, then `{ok, body: {status, result}}` |

A goal is `ok` only if it succeeded. One that was aborted or cancelled comes
back `ok: false` with the status the action server gave (`the goal ended
aborted`).

**What the bridge does not check, the projection does.** rosbridge never
answers a publish. A message that does not fit its type is dropped, and the
only trace is a line in the bridge's own log. A number too large for its field
wraps instead: 300 sent to a `uint8` arrives as 44. So each message is checked
against the type before it is sent, using the type's definition read from the
robot at connect time: no unknown fields, no `null`, a number where a number
goes, an integer within its type's range and without a decimal point, a
fixed-length array of its length, base64 only where the field takes it. One
that fails is not sent, and says why: `not sent: linear.x must be a number`.

What follows from that:

- **`sent: true` means the bridge took the frame.** It does not mean a node
  received it or acted on it. ROS 2 does not say, and rosbridge does not ask.
- **An approved message that fails the check is still sealed `delivered`.** The
  gate seals the delivery to the projection. It is the projection that refuses
  to put the message on the wire, after the seal. The ledger entry records that
  a person allowed it, not that the robot got it.
- **Cancelling a chain cancels the goal on the robot.** The projection sends
  `cancel_action_goal` and waits up to five seconds for the action server to
  say how it ended. In CI the turtle stops turning short of where it was sent.
- **A goal outlives the node.** If the connection to the bridge drops, the
  goal goes on: rosbridge does not cancel the goals of a client that
  disconnects. A node-wide stop is [on the roadmap](ROADMAP.md#the-robot-itself).
  This is not it.

**The connection.** One WebSocket per projection, opened by the first
operation that needs it. It is pinged every five seconds and given up after
three intervals with nothing heard. An operation that was using it fails, and
the next one opens a new one. It is never reopened while an operation is still
running on it, because a goal sent twice is a robot moving twice.

**rosbridge has no authentication.** Anyone who can reach its port can drive
the robot without going through AURA. Keep it on loopback or a network only the
node shares. `--header` adds headers to the WebSocket handshake, for a proxy in
front of the bridge. Those headers cannot hold `${secret:…}` references yet,
and asking for one is refused rather than sent as text.

**What has been run.** CI's `ros` job builds an image with ROS 2 Jazzy,
rosbridge and turtlesim (`scripts/ros_bridge/`). Against the robot in that
image, it runs the client's live tests and then
[`scripts/ros_bridge_check.py`](scripts/ros_bridge_check.py) with the built
`aura` binary. That script checks that reads need no gate; that a held or
denied velocity does not move the turtle and an approved one does; that a
malformed message is not sent; that a service puts the turtle where it said;
that a goal reaches its angle and a cancelled one stops short of it; and that
the ledger holds exactly the six effects, which `aura verify` accepts. It was
also run against three deliberately broken kernels, and each one failed it.
Nothing here has driven a physical robot. Only turtlesim on Jazzy, with
rosbridge 2.7.1, has been tried.

---

## Talking to it

`aura up` seeds a `voice` graph, and the control-plane UI reaches it from
Studio's conversation tab (transport: *Voice*)
that drives it. Start the four Expertises it resolves, press start, and speak:

```powershell
$env:PYTHONPATH = "sdk\python\src"
cd skills\asr;              python main.py    # sensorial.asr.transcribe
cd skills\llm-chat;         python main.py    # cognitive.llm.chat
cd skills\sentence-chunker; python main.py    # logical.text.sentence_chunk
cd skills\tts;              python main.py    # motor.tts.speak
```

Your words appear as you say them, the reply is spoken as it is written, and
speaking over it stops it. Nothing about that needs a cloud account.

**Five client ports on one socket, at once** — audio up, audio down, partial
transcripts, reply text, status (the last one fed by two edges, from the
recogniser and from the synthesiser). That is what "multi-channel" means here,
and the kernel has always supported it; the voice graph is the first thing to
use it. Each edge declares what it needs:

```jsonc
{ "from": "client.audio_out",      "to": "ears.audio_chunk_in" },              // reliable: losing input audio degrades recognition invisibly
{ "from": "clause.text_out",       "to": "mouth.text_in",     "gate": "none" }, // speaking is motor.*; say out loud that it needs no click
{ "from": "mouth.audio_chunk_out", "to": "client.audio_in",   "qos": "realtime" } // a stale frame is worthless
```

**Interruption is the part that is hard, and it is why the rest exists.** When
you speak over the assistant, the browser stops playback locally first —
instantly, with a 20ms fade so the cut does not click loudly enough to
retrigger the microphone — and only then tells the kernel to abandon the chain.
The kernel stops routing everything belonging to it at any depth, so an Expertise
that ignores the cancel and keeps generating produces output that goes nowhere.
Measured: a new question preempts the previous answer in ~0.2s.

Some things worth knowing before you plug in a microphone:

- **A microphone needs a secure context.** `localhost` counts; a LAN address
  over plain `http://` does not, and fails with a confusing permissions error.
- **Use headphones, or tick "mute while speaking".** Browser echo cancellation
  is good but not perfect, and an assistant that hears itself will interrupt
  itself.
- **Set the ASR language** if you know it. Autodetect on a short utterance is
  measurably worse — the same sentence transcribes cleanly with a hint and as
  near-gibberish without one.
- **piper is effectively required for voice that feels live.** The OS voice
  works and is chunked the same way, but it can only synthesise whole files, so
  sound starts later.

---

## Natural-language operation

With the planner Expertise running (`expertise/planner/`), `aura do` closes the loop from
a spoken goal to a gated, executed result:

```
> aura do "create a user named Grace Hopper in the crm"
  plan › Use motor.api.crm.create_user to create the user.
  step › s1 → motor.api.crm.create_user
  gate › Approve delivery to s1.request_in?  [y/N]: y
  result ‹ { "ok": true, "status": 201, "body": { "id": 99, "name": "Grace Hopper" } }
  goal completed
```

The division of labor is deliberate and is what makes it reliable even with a
small local model: **the LLM only chooses and extracts** (which Expertises, which
parameters — the fuzzy part), and **code compiles the plan** into a valid graph
(the exact part). Safety policy lives in the code, not the prompt: every edge into
a `motor.*` Expertise gets a `human-approval` gate automatically. The planner also
repairs minor hallucinations (a wrong capability prefix with a single real match)
and normalizes misplaced parameters against each projection's declared shape.

Planner backends form a declared degradation chain: `openai` → `local` (any GGUF
via llama.cpp) → `keyword` (a deterministic, no-model fallback). The last one
means planning works even with no model installed at all.

---

## Typed ports, enforced

C1 makes a schema mandatory on every port, and C2 rule 2 refuses to wire two
ports whose schemas disagree. So the runtime knows, *statically*, the exact
shape of everything an Expertise may emit. Two things follow that no other agent
runtime is in a position to offer, because none of them have mandatory typed
ports.

**A decoding grammar derived from the port's type.** The kernel compiles each
port's JSON Schema into a GBNF grammar and hands it to the Expertise at
registration. An Expertise that generates under it *cannot* emit a shape the port
would reject — not "rarely does", cannot:

```python
grammar = skill.grammar_for("plan_out")          # pushed by the kernel at registration
out = llm.create_completion(prompt, grammar=grammar)
```

```powershell
curl localhost:9080/v1/grammars/std/status@1
#  root-state-1 ::= "\"working\"" | "\"done\"" | "\"error\""
#  root ::= "{" ws "\"state\"" ws ":" ws root-state-1 ws ( ... )? "}"
```

Constrained decoding itself is not new — XGrammar, llguidance and Outlines all
do it well, and every serving stack ships one. What is unusual is *where the
grammar comes from*. Everywhere else it comes from a schema the application
author wrote by hand and passed to the inference call, so it is only as correct
as their discipline and it drifts from whatever consumes the output. Here it is
derived from the type of the port the output is going into — the thing that
will actually reject it.

Property order follows the schema's own declaration order rather than
alphabetical, deliberately: `std/transcript@1` declares `text` before `final`,
and a model made to commit to `final` before writing the text it describes
generates worse — especially the small local models this runtime targets.

**Validation for everything that does not generate.** The same schema checks
payloads on the way past, so an Expertise building a dict by hand, a projected API
returning a surprise, or a client posting anything at all is held to the port's
type too. The grammar makes a violation unreachable; the validator makes it
rejected. Both halves are needed for "typed channel" to be a claim rather than
a description.

The compiler covers the subset the `std` namespace uses and **refuses anything
outside it** rather than emitting a permissive grammar — a grammar that allows
more than the schema does is worse than none, because it looks like a
guarantee.

---

## Scheduling: speculation, deadlines, budgets

### Speculative graph execution

The dominant cost in an agent graph is sequential waiting: a model streams for
two seconds and only then does the next Expertise begin. Starting that Expertise early
on the prefix is an obvious win and a well-studied one — PASTE, SPORK, SpecBox
and a whole 2026 literature. Every one of those systems spends most of its
effort on the same question: **which steps are safe to run before we are
sure?** Running a tool early that sends an email or charges a card is not a
latency optimisation, it is a bug with a stopwatch. They answer with
heuristics, allow-lists, or an LLM's judgement.

This runtime does not have to ask. C1's five Expertise types are an **effect type
system** — `motor` is precisely "acts on the world" — so the answer is already
in the manifest, statically, for every Expertise in the graph:

```json
{ "from": "brain.text_out", "to": "summariser.text_in", "speculative": true }
```

```
edge brain.text_out -> writer.text_in declares speculative but
"acme/motor/erp-writer" is a motor skill; work that acts on the world is never
run ahead of certainty, because a discarded effect is not discarded
```

That refusal happens at wiring, before a session exists. It is the motor-gate
invariant seen from another angle: the type of Expertise that must wait for a human
is the type that must never run ahead of certainty.

Reconciliation reuses machinery that already exists. The kernel folds partials
into a running value using the schema's own semantics (appending for
`std/text@1`, replacing for `std/transcript@1` — the distinction C1 already
draws), delivers it marked complete, and when the producer finishes either
suppresses the redundant delivery or abandons the speculative chain through the
ordinary `cancel` path. An Expertise that handles cancel correctly handles a
speculation miss correctly for free, and the kernel's suppression guarantee
means an Expertise that ignores it cannot leak a discarded result into a real one.

Hit and miss counts are reported, because a feature that spends compute on
guesses should have to show its record. A node can refuse speculation wholesale
with `speculation: deny` in its policy.

### Deadlines that propagate

```json
{ "from": "client.text_out", "to": "brain.text_in", "deadline_ms": 800 }
```

Converted to an absolute instant at the hop that declares it and inherited
downstream, so a three-hop chain cannot quietly grant itself three times the
budget by adding hops. A hop may tighten it, never extend it. The receiving
Expertise is expected to **degrade** — fewer beams, a smaller model, a coarser
quantization — rather than abort: a worse answer in time beats a better one
after nobody is listening.

Deadline propagation has been standard in RPC for a decade and is absent from
every agent runtime, which is why a slow tool there degrades into a hang
instead of into a cheaper answer.

**How it is inherited.** Not by the Expertise. What an Expertise emits names
the delivery it is answering (`cause_id`), and the kernel takes the deadline
from its own record of that delivery. An Expertise does not echo `deadline`,
and one that did would be ignored: a budget carried by the party it constrains
is a budget that party can extend. (Through v0.4.0 the kernel read the deadline
off the emitted envelope, no SDK ever wrote one there, and so a deadline
stopped at the first Expertise in any chain. It now survives the whole chain.)

**A deadline is a validity bound, and it cuts.** `data` that arrives after it
is dropped. An effect dropped this way is sealed in the ledger as `expired` —
never as `delivered` — and an approval that arrives after it does not release
the effect. The client is told once per chain that late output is being
dropped, and a `done` or an `error` always travels.

That makes `deadline_ms` the right field for an act on the world and the wrong
one for a reply that is merely wanted soon. Put ahead of a streaming model it
truncates the reply when the instant passes:

```json
{ "from": "client.text_out", "to": "brain.text_in", "deadline_ms": 800 }
```

If what you meant is "start answering within 800 ms", that is a different
field:

```json
{ "from": "client.text_out", "to": "brain.text_in", "respond_ms": 800 }
```

`respond_ms` (C2 v1.3) bounds the *first output*. It travels with the front of
the reply and nothing behind it, a miss is recorded in the causal log and
counted (`aura_responses_late_total`), and nothing is ever dropped for it. An
edge may declare both.

**What a handler sees.** Both bounds, and the time left:

```python
async def handle(ctx):
    left = ctx.remaining_ms()          # None when there is no deadline
    model = SMALL if left is not None and left < 150 else LARGE
    ...
    if ctx.expired:                    # nobody is waiting for this any more
        return
```

`ctx.deadline`, `ctx.respond_by`, `ctx.priority`, `ctx.remaining_ms()`,
`ctx.respond_within_ms()` and `ctx.expired` in Python; `ctx.deadline`,
`ctx.respondBy`, `ctx.priority` and `ctx.remainingMs()` in TypeScript.

> **Upgrading a graph that already uses `deadline_ms`.** Until now a deadline
> was not inherited past the first Expertise, so a `deadline_ms` ahead of a
> streaming producer bounded only that one delivery. It now bounds everything
> the delivery causes, as the contract always said. A graph that relied on the
> old behaviour to mean "answer promptly" will see replies cut short: change
> that edge to `respond_ms`.

### Which model answered, decided by policy

```yaml
routes:
  - match: "cognitive.llm.*"
    prefer: ["deepaxiom/cognitive/llm-chat-small"]
    reason: "the small model handles the default graph; escalate by graph, not by luck"
```

Model choice is a governance question, not only an engineering one — "which
model answered this" is a thing an auditor asks — so it belongs in the same
signed document that says what may act on the world, readable by inspection.

This is deliberately **not** a learned router. RouteLLM-style classifiers and
the vLLM semantic router pick per query and are genuinely better at cost and
quality; they are also unauditable by inspection, which is the property traded
away here. The two compose: put a learned router behind a `cognitive.*`
capability and route to it.

### A context budget the kernel enforces

```json
{ "ir": "1", "graph_id": "long-session", "context_budget": 8000, "nodes": [] }
```

A budget enforced by the Expertise is a budget that holds only for Expertises that
remembered to implement it, and the failure mode differs everywhere — a
truncation in one, a 413 in another, silent data loss in a third. One place,
one rule, one error message.

Token counting is explicitly an **estimate** (bytes/4, the usual BPE rule of
thumb). The kernel has no tokenizer and should not grow one, since that would
couple it to a model family. A budget presented as exact would be trusted for
capacity planning it cannot support.

---

## Many sessions at once

One conversation hides almost every cost in this runtime. A few hundred live
ones do not, and this section is what changed so that they stop being visible:
where the time went, what was done about it, and what it did not touch. None of
it weakens the evidence path — the causal log still holds every envelope and
the ledger still seals every effect before delivery.

### A slow session only slows itself

An Expertise holds one connection, and every session it serves shares it. The
kernel reads that connection in one loop, and until this release it routed each
envelope inline — which on a `reliable` edge blocks while the destination's
buffer is full. So when one session's consumer fell behind — a browser on a bad
link, speech synthesis slower than the model writes — the loop blocked inside
*that* session's delivery, and the next envelope on the socket, belonging to a
different session, waited behind it. One slow listener stalled every
conversation the same replica was serving.

Each session now has its own bounded queue and one goroutine draining it. The
read loop's job is "put the envelope in its session's queue", which does not
block unless that one session is already `--session-mailbox` envelopes behind
(default 1024; `0` restores inline routing).

What that does not change: order within a session, the append to the causal log
before anything is acted on, and backpressure — a session that *stays* behind
fills its queue and then slows its producer exactly as before. And a client's
`cancel` does not go through the queue at all, so it overtakes every token
still waiting behind it; they are suppressed as they drain.

`aura_mailbox_waits_total` is the number to read before touching the flag. If
it climbs while `aura_mailbox_queued` stays low, that is one slow session, not
a small queue.

### New sessions go to the quietest replica

Running N copies of an Expertise serves N times the sessions, because a session
is resolved to one replica when it starts and stays there. That used to be
round-robin, which assumes sessions are alike. They are not — a voice call
lasts an hour and a webhook lasts a second — so after a while one replica held
every long session and the next long one still landed on it one time in N.

The kernel now counts the live sessions wired to each connection, itself, as
they start and end, and gives a new session to the replica carrying the fewest.
The rotation only breaks ties. No load report from the Expertise is involved,
so this needed no protocol change and works with every Expertise already
deployed. `GET /v1/stats` shows the count per replica.

### An audience on a live session

A session has exactly one client: the socket that opened it, the only party
that can send into the graph or answer a gate. That fits a conversation and
nothing with an audience — the chat beside a live stream, a support
conversation a supervisor follows, a dashboard on a wall. Each of those would
have needed its own session, running its own copy of the graph.

```
GET /v1/watch?session=<id>      (WebSocket)
```

attaches a read-only observer. It receives every envelope the session delivers
to its client, in the same order, from the moment it attaches, and nothing
else:

- **It cannot slow the session.** The client sits on a `reliable` lane and
  applies backpressure, which is right for the party the conversation is for.
  A watcher is offered each frame without waiting, and one that cannot take it
  is **disconnected** with a status saying so — not waited for, and not
  skipped. Skipped would be worse: text partials are deltas, and a viewer
  handed a stream with a hole in it has no way to know. A watcher either has
  the whole stream or knows it does not, and reconnects.
- **It is never shown a gate.** A `confirm_request` goes to the client alone.
  Who is asked to approve an effect is the centre of the evidence this runtime
  produces, and an audience is not that person.
- **It has no voice.** Frames a watcher sends are read and discarded.
- **It gets no history.** Watching starts on attaching; what came before is in
  the causal log, behind `GET /v1/sessions/{id}/events`.

When the session ends the watcher is told (`state: ended`) and the socket
closes. A session takes up to 10,000 watchers; past that the answer is a relay
in front of the node, not more sockets on it. `GET /v1/stats` reports how many
are attached and how many were cut off for falling behind.

**Who may watch.** The operator, or the bearer of a *watch ticket*. A
session's output is the conversation itself, so the node's own token is not
something an application can put in a viewer's browser. Instead its backend
asks for a ticket, once, server-side:

```bash
curl -X POST localhost:9080/v1/watch/tickets \
  -H "Authorization: Bearer $(cat ~/.aura/node.token)" \
  -d '{"session": "sess-8f3a", "ttl_s": 300}'
# {"ticket":"eyJ2IjoxLC...","session":"sess-8f3a","expires":1794430982}
```

and hands it to the viewer, who connects straight to the node with
`GET /v1/watch?ticket=<ticket>`. A ticket says one thing — the bearer may watch
*this* session until *then* — and it is honoured on that one route and nowhere
else, in no other form: not as a bearer token, not on the session socket, not
for another session. It is signed, not stored, so verifying one touches no
database and an audience does not turn into a write per page load. The price
is that it cannot be revoked early, which is why it lives five minutes by
default and a day at most, and dies with the session it names. Its key derives
from the operator token, so a ticket survives a failover the stream survives.

**Joining in the middle.** `&history=<n>` (up to 500) replays the last n
envelopes the session delivered to its client before anything live, bracketed
by `state: history` (with a `count`) and `state: watching`, so a viewer can
tell the two apart. The watcher is attached before the log is read and what
arrives meanwhile is de-duplicated against the replay, so there is no gap and
nothing arrives twice. Frames the log deliberately did not keep — a `realtime`
edge records that audio existed, not its bytes — are not replayed.

### Fewer envelopes for the same text

A model emits a token every few milliseconds, and each used to be its own
envelope: an id, two JSON encodings, two appends to the causal log, a routing
decision and a frame on at least two sockets — for four characters. In
`std/text@1` a partial's `text` is a delta that consumers append, so "a", "b",
"c" and "abc" are the same stream by definition.

`aura.DeltaCoalescer` (Python SDK) batches deltas under three rules: the first
one goes out immediately, so time-to-first-token is never traded; nothing waits
longer than the window, enforced by a timer even if the model stalls; and a
full buffer flushes at once. `llm-chat` uses it with `coalesce_ms: 25`. Below
about forty tokens a second every token still gets its own envelope, because
each arrives after the window has already passed. Above it, the envelope rate
is capped at forty a second and the text is identical. `coalesce_ms: 0` is the
old behaviour exactly.

Only for schemas whose partials concatenate. `std/transcript@1` partials
*replace* each other; coalescing those would be a different mistake.

### One trace, from the caller's backend to the ledger

The causal log is already a trace, and `aura trace <session>` has always been
able to export one. Two things were missing.

**It could not join a trace the caller already had.** An envelope may now carry
a W3C `traceparent` in `trace` ([C3 v1.7](spec/c3-channel.md)). A client sets
it on the envelope that starts a chain — or sends the standard `traceparent`
header to an ingress route — and the kernel carries it on every hop of that
chain, back to the client. It does so from its own record of the chain, not by
trusting Expertises to echo it, so it survives an Expertise built on an SDK
that has never heard of the field. A chain with no context carries no field at
all, and a malformed one is dropped rather than refused: tracing is never why a
delivery fails.

**It was after the fact.** `aura up --otlp http://collector:4318` exports spans
while the node runs (also read from `OTEL_EXPORTER_OTLP_ENDPOINT`; headers from
`OTEL_EXPORTER_OTLP_HEADERS`). Three properties, deliberately:

- *It cannot slow the node.* The hook on the delivery path is one non-blocking
  send. A collector that is down, slow or refusing costs a counter
  (`aura_trace_spans_dropped_total`, `…_failed_total`), never a delivery, and a
  failed batch is dropped rather than retried into a backlog.
- *Sampling keeps whole sessions.* `--otlp-sample 0.1` exports one session in
  ten, complete, chosen by a hash of the session id so the answer is the same
  on every node and after every restart. Sampling per span would export trees
  with holes.
- *Payloads are never exported.* A span carries the envelope's shape — which
  port, what kind, caused by what, under which model, costing how many tokens —
  and never its content. Sending user content to a telemetry backend is a
  retention decision, and not this exporter's to make.

Sampling does not touch the record. A session that was sampled out is still
fully answerable with `aura why` and `aura trace`; spans are a view for finding
things, not the evidence.

**What a span says about a model** uses the names of the OpenTelemetry GenAI
semantic conventions, v0.1.0 of
[their own repository](https://github.com/open-telemetry/semantic-conventions-genai).
They are at Development stability there: the names have changed before and may
again. There are two kinds of span, because there are two kinds of fact.

| | Which span | What it carries |
|---|---|---|
| **Declared** — an envelope an Expertise attested ([C5](spec/c5-attestation.md)) | The envelope's own | `gen_ai.provider.name` (the engine it named), `gen_ai.request.model`, `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`, `gen_ai.usage.cache_read.input_tokens`. No operation name: an attestation does not say whether the model was chatting, transcribing or embedding, and the node does not guess. |
| **Observed** — a request that went [through the node](#inference-through-the-node) | A `gen_ai.client.inference` span of kind `CLIENT`, named `chat <model>`, child of the span of the delivery the request was made for | `gen_ai.operation.name` (`chat`, `text_completion`, `embeddings`; reranking has no value in the conventions and is called `rerank`), `gen_ai.provider.name`, `gen_ai.request.model`, `gen_ai.request.stream`, the usage the node read off the engine, `gen_ai.response.time_to_first_chunk`, `server.address` and `server.port`. A request that did not complete carries `error.type`: the node's own reason (`deadline`, `chain_cancelled`, `caller_gone`, …), else the engine's status, else `engine_unreachable`. |

On an observed span `gen_ai.provider.name` is `openai` unless
`--inference-provider` says otherwise. That is the API the node speaks to the
engine, which is how the conventions use the attribute for anything reached
through an OpenAI-compatible endpoint; it says nothing about who serves the
model, and `server.address` is there for that. Neither kind of span carries a
prompt or a reply. A request that names no delivery belongs to no session, so it
has no trace to be part of and gets no span; the counters still have it.

Through 0.4.0 the declared attributes were written as `gen_ai.system` and
`gen_ai.usage.cached_input_tokens`. Both names were deprecated upstream and are
no longer written, so a dashboard built on them needs the new ones.

### What an inference cost, as the engine counted it

The kernel's context budget estimates tokens at bytes/4, and says so. That is
enough to stop a runaway chain and not enough to plan capacity from. A C5
attestation may now carry `usage` ([C5 v1.2](spec/c5-attestation.md)):

```json
{ "input_tokens": 900, "output_tokens": 40, "cached_input_tokens": 768 }
```

Reported by the engine, never estimated by the Expertise — a provider's own
`usage`, a local runtime's own counter — and omitted when the engine says
nothing. `llm-chat` attaches it to the final envelope of each reply. The kernel
sums what it is told into `aura_tokens_total{kind="input"|"output"|"cached_input"}`,
and a span carries it as `gen_ai.usage.*`. It is a floor: an Expertise that
attests no usage adds nothing.

`cached_input` over `input` is the number worth watching. It is the prefix-cache
hit rate, and it is what the next subsection is about.

### A prompt whose prefix survives the conversation

Every prefix cache — llama.cpp's own, a server slot's, a hosted provider's —
pays off only if this turn's prompt starts with last turn's prompt. `llm-chat`
used to trim its history by dropping the oldest turn whenever it was over
`history_limit`. Once a conversation reached the limit, that moved the prompt's
second message on *every* turn, so the whole window was re-evaluated every
time — exactly when the context was longest.

It now trims in blocks (`aura.compact_history`): nothing is dropped until the
history exceeds the limit, and then the oldest half goes at once. Between two
compactions the prompt only grows at the end. The window sawtooths between half
the limit and the limit instead of sitting at it.

The planner's prompt got the same treatment from the other side: the catalog is
rendered in sorted order, so two identical requests produce an identical
prompt regardless of the order Expertises happened to connect in.

### One set of weights for the whole node

In-process llama.cpp is one context — one sequence at a time — and one copy of
the weights per process. Two things followed.

*A correctness problem.* Two sessions generating on that context at once is not
slow, it is undefined. `ChatBackend` now serialises local generation, and a
reply cancelled while waiting its turn gives up its place.

*A capacity problem.* `llm-chat`, the planner and `memory-context`'s summarizer
each loaded their own copy, and N conversations on one context evict each
other's cache every turn. Point them at a server that already does slots,
continuous batching and per-slot prefix caching instead:

```bash
llama-server -m ~/.aura/models/model.gguf --port 8080 --parallel 8   # or vLLM, or anything OpenAI-compatible
export AURA_INFERENCE_URL=http://127.0.0.1:8080/v1
export AURA_INFERENCE_MODEL=model            # the name that server expects
```

Every first-party Expertise then becomes a client of the same weights, over the
same OpenAI-compatible request the hosted path already makes, so nothing else
about them changes. `OPENAI_API_KEY` still wins when both are set — adding the
variable never silently moves traffic off a hosted model. The attestation names
the endpoint. `AURA_INFERENCE_EXTRA` takes a JSON object of server-specific
request fields; it is never sent to a hosted API.

For a single process that will not run a server, `AURA_LLM_CACHE_MB` keeps
evaluated state for more than one conversation in RAM. Off by default: it
trades memory for latency and the right size depends on the model.

Two smaller repairs travel with this. Remote calls now have a read timeout
(`AURA_LLM_TIMEOUT`, 120 s) — without one, a provider that accepted the
connection and then stalled held the session forever and nothing ever reported
it. And the planner honours `OPENAI_BASE_URL`, which it used to ignore, so a
node configured for one provider no longer plans against another with the
wrong key.

### Inference through the node

Pointed straight at an engine, an Expertise's model calls are invisible to the
node: it routes the question in and the answer out and never sees the
inference in between. It cannot say what a request was for, it cannot stop
one, and everything it knows about cost is what an Expertise reported
afterwards.

Give the node the engine instead, and point the Expertise at the node:

```bash
aura up --inference-url http://127.0.0.1:8000/v1      # the engine's OpenAI-compatible base URL
export AURA_ENGINE_API_KEY=...                         # only if the engine wants one; never a flag
export AURA_INFERENCE_URL=node                         # in the Expertise's environment
```

`node` is literal. The address is derived from `AURA_WS_URL`, so there is one
setting for "where is my node" rather than two that can disagree. The node
serves `/v1/inference/chat/completions`, `/completions`, `/embeddings`,
`/rerank` and `/models`, and forwards each to the engine.

A request says which delivery it is for:

```python
backend.stream_chat(messages, delivery=ctx.delivery, deadline=ctx.deadline)
```

`ctx.delivery` is a reference, not a credential. The node looks the delivery up
in its own record, and from that:

- **It knows whose work it is.** The request is counted against the graph its
  session is running. A request that names no delivery is still served, as
  unattributed work.
- **It states the priority.** A `priority` the request wrote is removed — an
  Expertise does not get to name its own urgency — and the priority of the edge
  the delivery travelled is written in the engine's convention, when the node
  was told the engine has one (`--inference-priority vllm` or `sglang`). Only
  for an engine started to honour it: vLLM answers a non-zero priority with an
  error unless launched with `--scheduling-policy priority`.
- **It stops the request.** A cancelled chain, an ended session, a deadline
  that has passed, a node that is shutting down: each closes the request at the
  engine. Before, cancelling was a message to the Expertise and a hope that it
  noticed; a handler blocked waiting for a slot never did.
- **It reads the cost off the engine.** The node asks for usage on its own
  account and takes the extra chunk back out of the stream, so a caller that
  did not ask for one does not get one. What it read is in Pulse and on
  `/metrics` (`aura_inference_*`), by graph — kept apart from the tokens
  Expertise attest, because one is observed and the other is asserted. A node
  that exports traces also sends one
  [inference span](#one-trace-from-the-callers-backend-to-the-ledger) per
  request, hanging off the delivery it was made for.

`messages` and `tools` reach the engine byte for byte as the Expertise wrote
them: the node edits a request's top-level fields without re-encoding the rest.
A body with a top-level key written twice is refused, since two parsers reading
it differently is a way to say one thing to the node and another to the engine.

**What makes it a boundary.** By default every Expertise runs with the node's
operator token, and then the node is simply believing each one about which
delivery it is working on. With a scoped token (`aura token issue --capability
…`) a request can only speak for a delivery sent under that same credential —
one made to another Expertise is refused — and the token reaches the inference
routes and nothing else. For the engine side of that boundary, the engine must
accept connections only from the node; this release does not start or fence
the engine for you.

**What it is not yet.** A pass-through. There is no queue: a request that
arrives is sent, and how urgent work fares under load is still the engine's
doing. Ordering by priority and deadline, a lane kept free for critical
chains, and inference evidence sealed into the ledger are next. Nothing here
has been run against a real engine either — `scripts/inference_e2e.py` drives a
real node and a real SDK Expertise against a fake one, and prints what going
through the node cost on the machine it ran on.

TypeScript workers get the same thing as `ctx.inference()`, which returns the
node's base URL and the headers to send.

### The planner cannot invent a capability

The planning prompt says "copy the capability exactly as written", and a small
model mostly does. When it did not — `motor.email.sent` for `motor.email.send`
— the plan failed at compile, after the tokens were spent. On the local backend
the decoder is now constrained by a grammar built from the live catalog, in
which the `capability` string is an alternation over what is actually
connected. A name that is not in the catalog is not a sequence of tokens the
sampler can emit. If the grammar cannot be loaded the planner falls back to the
plain JSON mode it always used.

### What this was measured against, and what it was not

Checked by tests that run in CI: a blocked consumer in one session does not
delay another on the same connection (and does, with mailboxes off — the test
proves its own premise); order within a session under a deliberately small
queue; a cancel overtaking queued output; a watcher that falls behind being cut
off while the client and the other watchers receive everything; a load-aware choice after uneven
session lifetimes; the coalescer under a slow emitter and a stalled producer;
the exporter against a collector that never answers. The conformance suite
covers trace propagation over the wire against a real binary. The whole kernel
suite passes under the race detector.

Not measured: a before/after throughput figure for mailboxes or coalescing on a
loaded node. `kernel/cmd/loadgen` measures an echo round-trip, which has no
slow consumer and one envelope per message, so it would show neither effect.
The in-process KV state cache and the planner's grammar are exercised against
stand-ins, not against llama.cpp, which CI does not install.

---

## Model drivers & resource admission

Voice arrives as first-party Expertises — each a thin driver over a native
runtime, each with a declared degradation chain:

| Expertise | Capability | Engine |
|---|---|---|
| [`expertise/llm-chat`](expertise/llm-chat/) | `cognitive.llm.chat` | llama.cpp (any GGUF) by default; any OpenAI-compatible API (OpenAI, Gemini, …) if `OPENAI_API_KEY` is set. Per-session history. |
| [`expertise/asr`](expertise/asr/) | `sensorial.asr.transcribe` | faster-whisper (CPU int8). Takes a whole WAV on `audio_in`, or a live PCM stream on `audio_chunk_in` with partial transcripts while the person is still speaking. Ends an utterance on the client's signal, on trailing silence, or on a hard cap. |
| [`expertise/tts`](expertise/tts/) | `motor.tts.speak` | piper (opt-in) → OS voices (SAPI/espeak). Emits PCM in ~200ms chunks for a live listener whatever the backend is, plus the whole clause as a WAV. |
| [`expertise/sentence-chunker`](expertise/sentence-chunker/) | `logical.text.sentence_chunk` | Groups a token stream into clauses. Put it between a streaming LLM and anything that works in utterances, or the synthesiser fires once per token. |
| [`expertise/model-manager`](expertise/model-manager/) | `motor.models.manage` | list / catalog / HF search / download / delete / set-active |
| [`expertise/model-fit`](expertise/model-fit/) | `sensorial.hardware.modelfit` | Reads RAM, CPU and GPU/VRAM and ranks the catalogue by what will actually run here, with an estimated tokens/sec and the assumptions behind it. Standard library only, so it answers before anything is installed. |
| [`expertise/memory-context`](expertise/memory-context/) | `memory.context.window` | SQLite (embedded, local file) — persists per-session turns across restarts, `recall` hands back a window trimmed to a configurable token budget (drop-oldest, or summarize via `aura.llm.ChatBackend`). llm-chat's own history is in-process and unbounded (see its `main.py`); this is the durable, budget-aware alternative — wire it into a graph explicitly, it is not auto-connected. |
| [`expertise/postgres-cdc`](expertise/postgres-cdc/) | `sensorial.postgres.cdc` | Turns Postgres's own logical replication stream (`test_decoding`, nothing to install) into `std/db-change@1` events, one per row change. |

Because they all share the port/schema interface, a graph asking for
`sensorial.asr.transcribe` never cares which engine answers — that is the model
plane in practice. If you want something that runs with nothing at all to wrap
a new external system, start from [`expertise/echo/`](expertise/echo/) — no model,
no credentials, no network.

**Resource admission (finite hardware).** A node started with a memory budget
refuses to admit Expertises that would not fit, with an explanation instead of a
silent out-of-memory kill:

```powershell
.\kernel\aura.exe up --memory-budget 1536Mi
#   a skill declaring requirements.memory: 1Gi is admitted;
#   a second 1Gi skill is refused:
#   "admission rejected: … declares 1.0Gi but only 512Mi of the 1.5Gi budget remains …"
#   the reservation is released when the skill disconnects; usage shows in /healthz
```

---


### Which model each Expertise uses, and how to change it

Two Expertises load a model: **llm-chat** (Studio's conversation tab) and **planner**
(Studio's goal bar, and `aura do`). They are separate processes, so each answers the
question separately — and both answer it the same way, in this order:

| | Where it looks | What it means |
|---|---|---|
| 1 | `AURA_MODEL_PATH` | An explicit override, honoured verbatim. |
| 2 | that Expertise's own `model` config key | **This Expertise's choice.** Set it to plan with one model and chat with another. |
| 3 | `~/.aura/models/active.json` | The node-wide default, written by `model-manager set-active`. Leaving the config key empty is how an Expertise says "follow the node". |
| 4 | the built-in default | `qwen2.5-1.5b-instruct-q4_k_m.gguf`, fetched on first use. |

Each step falls through rather than failing, so a setting that names a deleted
file degrades to the next answer instead of leaving the node without a chat
Expertise.

**To make both use the same model** — the common case — download one and mark
it active, leaving both config keys empty:

```bash
aura do "rank which models fit on this machine" --yes   # what will run here
#   {"action": "download",   "model_id": "gemma-3-4b-it"}
#   {"action": "set-active", "model": "gemma-3-4B-it-Q4_K_M.gguf"}
```

**To give them different models**, set the `model` key on one of them — from
the control plane's **Expertises** view, or:

```bash
curl -X PUT "http://localhost:9080/v1/skills/config?id=example/cognitive/planner"   -H "Authorization: Bearer $(cat ~/.aura/node.token)"   -H 'Content-Type: application/json'   -d '{"model": "gemma-3-4B-it-Q4_K_M.gguf"}'
```

**To see what each one actually loaded**, read its startup line — both log the
file and which of the four rules chose it:

```
model: /home/you/.aura/models/gemma-3-4B-it-Q4_K_M.gguf (via model-manager active.json)
```

`model` is `restart_required` on both: loading a different GGUF means unloading
the one in memory, and doing that mid-generation is not a live update.

**They load their own copies.** Two processes, two llama.cpp instances — on one
machine here, 1.9 GB resident each for a 1.1 GB model. Both also default to
offloading every layer (`n_gpu_layers: -1`), so on a small card the second one
to start quietly ends up on the CPU. `model-fit` sizes *one* model against the
whole machine; it does not know how many Expertises intend to load one. Sharing a
single loaded instance would mean the planner reasoning through
`cognitive.llm.chat` over the graph rather than importing llama.cpp itself —
see [the roadmap](ROADMAP.md).

## Audit bundles

A 2026 study of agent benchmark protocols ([arXiv 2607.22368](https://arxiv.org/abs/2607.22368))
examined published traces and found **67% contained "protocol exposures"** —
paths by which a score could be earned without the capability being measured.
Its conclusion was not that benchmarks need better tasks but that reports need
to ship the evidence required to interpret them. It names what a runtime has to
emit for that to be possible:

| The study asks for | This runtime already had it, for other reasons |
|---|---|
| Complete trajectory logs — calls, ordering, timestamps | The causal event log (C3 rule 7) |
| Artifact provenance, with hashes | The effect ledger (C4) |
| Replayable model configuration | The inference attestation (C5) |
| Comparison baselines from paired runs | `aura replay` |

What was missing was one document carrying all four that verifies on its own.

```powershell
.\kernel\aura.exe bundle sess-8f3a --out case.json
#  session    sess-8f3a
#  steps      412
#  effects    3 sealed · 2 delivered · 1 denied
#  models     [Qwen/Qwen2.5-1.5B-Instruct-GGUF (Q4_K_M) @f1d2d2f924e9]

.\kernel\aura.exe bundle --verify case.json     # anyone, anywhere
```

A **receipt** proves one effect. A **bundle** explains one session: the
trajectory, a standalone receipt per sealed effect, and the model
configurations that argued for them. Editing, dropping or reordering a single
step fails verification, which is precisely the edit someone would make to hide
how a score was earned.

Truncation is declared, never hidden. A session longer than the step cap
produces a bundle that says it is a prefix — everything present still verifies,
and the reader is told what they are not looking at.

---

## An OpenEnv environment

[OpenEnv](https://github.com/huggingface/OpenEnv) is Hugging Face's contract
for agentic-RL environments: Gymnasium-shaped `reset` / `step` / `state` over
HTTP, consumed by TRL, torchforge and SkyRL. Every registered graph on a node
is one:

```powershell
curl localhost:9080/openenv/spec
#  { "openenv": "1", "environments": [ {"id": "chat"}, {"id": "voice"} ], ... }

curl -X POST localhost:9080/openenv/reset -d '{"environment":"chat"}'
curl -X POST localhost:9080/openenv/step  -d '{"episode_id":"ep-…","action":{"text":"hello"}}'
```

This is a **border**, like the MCP server and the A2A card: it speaks someone
else's protocol at the edge with no privileges inside the kernel.

Two decisions worth stating, because both are refusals:

**Reward is always `null`.** A runtime cannot know what a task counts as
success, and a fabricated number is exactly the "score with no protocol behind
it" the study above is about. The field is present so a wrapper can fill it
from the observation.

**The episode's audit bundle is available at
`/openenv/bundle?episode=<id>`.** That is the reason this border is worth
having rather than merely conforming: an environment that returns
tamper-evident evidence alongside the observation lets a benchmark report the
assumptions behind a score, not only the score.

---

## Signed approval — who allowed it

The security model has always been able to prove *that* an effect was gated and
answered. It could not prove **who answered**, and that gap was larger than it
looks: a compliance review does not ask whether a human approved, it asks which
one. "A human approved" without a name is a log, not an audit trail.

It was also unprovable in principle rather than merely missing. The node writes
its own ledger, so a node that wanted to claim an approval had happened could
write one. Every other guarantee here rests on a signature the node cannot forge
*on someone else's behalf* — and approval, the one field describing a human
decision, had none.

```powershell
.\kernel\aura.exe operator enroll grace --name "Grace Hopper"
#  enrolled grace
#  public key   MCowBQYDK2VwAyEA…
#  private key  C:\Users\you\.aura\operator\grace\ed25519.key

.\kernel\aura.exe approvals                    # what is waiting
.\kernel\aura.exe approve <id> --as grace      # sign it
#  approved 01J9ZK… — signed as grace
```

The sealed entry now carries the answer:

```json
"approver": {
  "operator": "grace",
  "pubkey":   "MCowBQYDK2VwAyEA…",
  "envelope": "01J9ZK2M1P…",
  "decision": "approve",
  "ts":       1754083200000,
  "sig":      "base64…"
}
```

**The node never holds the private key.** It lives under the operator's own home
directory and only the public half is enrolled. That is what makes an approval
something the node cannot manufacture about itself, which is the entire point —
the party under audit must not be able to produce its own evidence. On a
single-machine install the same person owns both directories, so the separation
is a convention there rather than a boundary; it becomes real the moment the
operator approves from their laptop against a node somewhere else.

Everything in the signed statement is bound, so a valid signature cannot be
moved: not to another node, session, delivery, decision, or time. Two checks
run, and they are deliberately kept apart:

| | What it asks | Against what | When |
|---|---|---|---|
| **Authorship** | did this key sign *this* resolution? | the sealed bytes | forever, offline |
| **Enrollment** | may that operator approve here, under that key? | the live roster | once, at the gate |

Merging them would make history depend on the present. **Revoking an operator
does not invalidate approvals they already gave** — an audit trail that changes
when the org chart does is not one. `aura operator revoke` says so explicitly.

Three refusals worth knowing about, each of which is a real attack:

- A key the node never enrolled, signing as `grace`, produces a
  cryptographically valid statement. It is refused — the name is a claim until
  the roster confirms the key behind it.
- A signed `deny` forwarded with `"approve": true` beside it is refused, rather
  than either field winning. The signature covers the decision precisely so
  that flipping an unauthenticated boolean cannot change the answer.
- An approval for one held delivery, replayed against another in the same
  session, is refused. Within one conversation that is the difference between
  approving one payment and approving the next.

To make signatures mandatory:

```yaml
# aura.policy.yaml
policy: 1
default_effect: gate
require_signed_approval: true
```

Then an unsigned answer to a gate is a **denial**, not a fallback — an
enforcement you can skip by omitting a field enforces nothing. A node with this
set and nobody enrolled **refuses to start**, rather than coming up healthy and
denying its first write minutes later with the cause several layers away from
the symptom.

#### What they were looking at

A signature over a delivery id proves a named person answered *that* effect. It
does not say what was on their screen when they did — so a surface that showed
a reassuring summary over an effect that did something else produced an approval
that reads exactly like an honest one.

C4 v1.7 closes that. The approver signs digests of what they were shown, and
those digests are inside the same signature as the decision:

```
aura approve 01J9ZK… --as grace --shown screen=./what-i-read.html
```

The file is hashed **on your machine**, and only the hash is sent. That is the
whole design and not a convenience: a digest the node computed would be a digest
of whatever the node wished it had displayed, and would prove nothing the
envelope id did not already prove.

Repeat `--shown` for each artifact, or pass `--shown-digest <label>=<alg>:<hex>`
when your client already computed one. The labels are yours — `screen`,
`invoice`, `diff`, `certificate`. To make the binding mandatory, list the ones
that must be present:

```yaml
# aura.policy.yaml
policy: 1
default_effect: gate
require_approval_context: [screen]
```

Then an answer that binds no `screen` is a denial, exactly like an unsigned one
— and this setting implies `require_signed_approval`, because a context lives
inside the signature. `aura approvals` prints the labels a question wants, so a
client learns the requirement before a human answers rather than after.

What this proves is that the signer held an artifact hashing to that digest and
committed to it. What it does not prove is that the artifact was a faithful
rendering of the effect: no node can check that, since the node did not draw it.
The value is that an auditor holding the artifact can show it is the one that
was approved — and show when it is not.

`aura verify` checks approver signatures in the same offline walk it uses for
the chain. An approval that no longer verifies makes the ledger **unsound**: it
is direct evidence that an entry was edited after sealing, or that one was
written claiming a human said yes when none did.

---

## The credential broker

`aura guard` and node policy share a limitation this guide has always stated
plainly: they hold exactly as far as your control over the agent's config does.
Nothing stops a process from skipping the gate — it just calls the ERP directly.
That makes the checkpoint an excellent safety rail and a weak security boundary,
and no amount of policy fixes it, because policy is enforced at the place the
caller chose to visit.

The usual answer is enforcement at the network: a proxy, eBPF, a sidecar. They
work, they need infrastructure this runtime promises you will not need, and none
of them run on a Raspberry Pi.

The other answer is to stop trying to make the bypass impossible and make it
**useless**. An agent that skips the gate reaches the ERP and has no credential
for it, because the credential was never in its environment — it is in the
kernel, and the only way to get it is to present the receipt of an effect that
just passed the checkpoint.

```powershell
.\kernel\aura.exe secret set erp_token          # reads stdin: no shell history, no process table
#  stored erp_token — reference it as ${secret:erp_token}

.\kernel\aura.exe secret ls
#  ${secret:erp_token}
```

Reference it where the credential used to sit:

```yaml
name: legacy-erp
base_url: http://erp.internal
headers:
  Authorization: "Bearer ${secret:erp_token}"    # resolved at call time, never stored expanded
```

What a receipt proves, without the broker trusting the caller at all:

- **the effect existed and was authorized** — the entry is in the chain, and an
  entry only gets there by passing the checkpoint;
- **it was allowed or approved** — a denied effect buys nothing;
- **it is this effect** — the entry names the capability, so one Expertise cannot
  spend another Expertise's approval on the payments token;
- **it is recent** — 90 seconds, redeemable three times. A receipt is not a
  bearer token with a useful shelf life; the allowance exists for a retry after
  a connection error, not for fan-out.

A forged receipt is not in the ledger. A stolen one is bound to someone else's
capability. A replayed one is expired. **A leaked node token does not become a
leaked ERP credential** — holding it lets you set a secret and see that one
exists, and there is no route anywhere that returns a value.

Secrets are encrypted at rest with a key derived from the node's own identity
key, and the name is authenticated alongside the value, so a ciphertext cannot
be moved from one secret's row to another's with a text editor. A data directory
copied without its `identity/` subdirectory yields ciphertext nobody can open,
which is the correct outcome for a stolen database file.

An Expertise running as its own process uses the same door:

```powershell
curl -X POST localhost:9080/v1/secrets/resolve `
  -H "Authorization: Bearer $token" `
  -d '{"receipt":"sha256:…","capability":"motor.api.erp.create_invoice","names":["erp_token"]}'
```

**What this does not do**, stated plainly: it does not stop an Expertise that
legitimately received a credential from keeping it. Once a value reaches a
process, that process has it, and nothing short of never revealing it — a
signing oracle, an egress proxy — changes that. What it removes is the
*standing, ambient* credential: the token sitting in a long-running agent's
environment, available for every call it ever makes, gated or not. The window
narrows to one authorized effect.

---

## Regression testing against the ledger

`aura replay` answers "did this one session reproduce what it recorded". That is
the right unit for debugging and the wrong unit for the question teams actually
face every week:

> we are about to change the model. What does that do to the effects?

Nothing on the market answers it with evidence. Eval suites score outputs
against a rubric — which measures whether the text got better and says nothing
about whether the runtime went on to charge a different card. Observability
records the aftermath. Neither can say *"339 of 345 sessions sealed exactly the
same effects; here are the 6 that did not, and here is the model revision on
each side."*

```powershell
.\kernel\aura.exe regress --sessions 200
#    [1/200] sess-8f3a · reproduced (2 effect(s))
#    [2/200] sess-9c1b · CHANGED (1 divergence(s))
#    …
#
#    ── regression report ──────────────────────────────────
#
#    sessions      200 replayed · 194 reproduced · 6 changed · 0 could not run
#    effects       412 sealed before · 406 after   ← 6 fewer effects happened
#
#    models cited
#      before  Qwen/Qwen2.5-1.5B-Instruct-GGUF @f1d2d2f (Q4_K_M)
#      after   Qwen/Qwen2.5-3B-Instruct-GGUF @a7c31e0 (Q4_K_M)
#
#    what changed, by capability
#      motor.payments.refund                    6 session(s)  [count×6]
#
#    sessions that changed
#      sess-9c1b → replay sess-4d2e
#          effect count 3 → 2
#          aura why sess-4d2e
#
#    verdict: 6/200 sessions changed behaviour
```

The line that matters is **"6 fewer effects happened"**, and it is the finding an
output diff structurally *cannot* make: an act that stopped happening leaves no
text behind to compare against, so it reads as silence. Only something counting
the sealed effects can see it.

This works here and nowhere else for a reason that is not cleverness — the
aggregation is a fold over the existing per-session diff. It is that C5 already
binds the model revision, quantization and sampling parameters to every act, so
the comparison is between two *named, pinned* configurations rather than between
"before" and "after", and a divergence arrives with the two attestations that
produced it.

Deliberately not a pass/fail gate by default: a model-backed graph legitimately
words things differently run to run, and a tool that cries regression at every
rephrasing gets muted within a week — which is how it stops being read at the
one moment it matters. `--fail-on-regression` exits non-zero for a CI job that
has decided its graphs are deterministic enough to hold to it, and `--json`
emits the whole report.

Two honest limits:

- A session that **could not be replayed** (its graph is gone, an Expertise it needs
  is offline) is counted separately and does **not** make the run dirty. Silently
  converting "could not test" into "test failed" trains people to ignore results.
- **Gates are auto-answered unsigned during replay**, so a node with
  `require_signed_approval` will see them refused. That is correct rather than
  unfortunate: a replay that could mint a signed approval would mean the
  machinery for manufacturing one exists, and the value of a sealed approval is
  precisely that it cannot be produced without a human's key.

---

## Expertise isolation

This has been the largest open security gap since the first release, and the
README has said so. This narrows it; it does not close it, and the difference
is worth stating precisely.

```powershell
.\kernel\aura.exe run acme/vision/invoice-ocr --sandbox process --env PG_CDC_DSN
#  sandbox: process — scrubbed environment, cwd jail, no inherited handles.
#    Best effort: this stops accidental credential inheritance and casual
#    filesystem access.
#    It does NOT contain hostile code — use `format: wasm` for that.
```

| Backend | Isolation | Portable | Status |
|---|---|---|---|
| `none` | None — the pre-existing behaviour, now explicit | yes | shipped |
| `process` | Scrubbed env, cwd jail, no inherited handles | yes | shipped |
| `wasm` | WASI — `permissions` genuinely enforced by wazero | yes | shipped |
| `microvm` | A real boundary | Linux+KVM | **interface only, refused at startup** |

**What `process` buys.** The environment becomes an allowlist rather than an
inheritance: an Expertise installed from a registry no longer receives an operator's
`AWS_SECRET_ACCESS_KEY`, `GITHUB_TOKEN` or `SSH_AUTH_SOCK` just by being
started. An Expertise that genuinely needs a credential names it with `--env`. That
is a real and common failure closed. It is **not** a boundary against hostile
code, which can still reach the network and the filesystem through syscalls no
portable Go runtime intercepts.

**Why `microvm` is refused rather than stubbed.** The 2026 consensus is
unambiguous — containers share a kernel and are not an isolation boundary;
microVMs (Firecracker, Cloud Hypervisor, Kata) or gVisor are what production
uses. That consensus is right. Implementing it needs Linux with KVM, and a
backend that silently degraded to something weaker would be worse than none,
because an operator would run third-party code believing in isolation the
runtime manufactured for them. Asking for it produces an error explaining what
to use instead.

For code you have reason to distrust today, the honest options are
`format: wasm` — where `permissions` really is enforced — or running the node
itself inside a boundary you already trust.

---

## Open witnessing

`aura witness` anchors a ledger with a third party. Until now the endpoint sat
behind the node's bearer token, which meant witnessing only worked between
parties who had already exchanged a credential — a witness inside the same
trust domain as the log it vouches for, which is most of what Certificate
Transparency's model relies on not being true.

```powershell
.\kernel\aura.exe up --open-witness
#  WARN open witness enabled — any node may anchor its ledger here without a token
#       max_nodes=10000 per_node_per_hour=12 retention_days=90
```

What made this safe to offer was not the route change but the bounds. An open
witness is a write surface, and anyone can mint a keypair and invent a node id:

- **Rate**: 12 presentations per node per hour. A node checkpointing normally
  presents far below that.
- **Capacity**: 10,000 distinct nodes. At the cap, nodes already vouched for
  keep working and new ones are refused — the useful failure mode, since the
  value of witnessing is continuity with what you already promised.
- **Retention**: 90 days. Forgetting is also honest: a countersignature whose
  baseline the witness discarded is one it can no longer contradict.

The statement is self-authenticating — it carries the presenting node's public
key and a signature over the head — so an open witness verifies before it
remembers anything, and refuses before it does any cryptography for a caller
over its rate limit.

### Anchoring by default

An anchor protects nothing until somebody creates one, and a guarantee that
depends on remembering to run a command is stale on the day it matters. So a
node can keep itself anchored:

```powershell
.\kernel\aura.exe up --anchor default --anchor-every 1h
#  auto-anchoring enabled  witness=https://witness.deepaxiom.org every=1h0m0s
```

`--anchor default` uses the project's public witness — free, anonymous, no
account. `--anchor https://…` names another. `aura witness` with no argument
does the same thing once, by hand.

Nothing about the public one is privileged. It holds no key of yours, sees no
payload, and its own history is public and checkable with the command below.
Two nodes anchoring each other prove something to each other and nothing to
anyone else; a witness many independent nodes present to is a reference point a
third party can already be following — which is the only reason to prefer it.

---

## Who watches the witness

Anchoring answers "can this node rewrite its own history?" It leaves the
question a sceptical reader asks next, and until this release the honest answer
was *nobody*: a witness kept one record per node, replaced as that node
advanced. A replaced record says nothing about what it used to say, so a witness
could quietly revise what it had vouched for and no one could show it.

Certificate Transparency's answer is not "trust the log operator" — it is that
logs publish their own Merkle history and independent monitors follow them, so a
log that rewrites or forks is *caught*, publicly, by anyone who kept the
previous head. That is what a witness does now.

```powershell
.\kernel\aura.exe witness audit                    # audit the public witness
.\kernel\aura.exe witness audit http://peer:9080   # or any other
#    ok    head signed by a445e1661f20
#    ok    grew 1 → 2 entries, and the old history is still a prefix
#    ok    the published root matches the entries it serves (2 rebuilt)

.\kernel\aura.exe witness log                      # what it has vouched for, for whom
#    SEQ    NODE                     ENTRIES  ROOT
#    1      node-dc25cb65f36bf7d6    2        sha256:007b27d81f3cf90…
#    2      node-dc25cb65f36bf7d6    4        sha256:89d0d75fecfbe1f…
```

Three checks, each a distinct way a witness can be dishonest:

| | Catches |
|---|---|
| The head verifies against the key it claims | following a number somebody typed |
| The new head extends the one you already verified (consistency proof) | an entry dropped or rewritten after publication |
| `--full` rebuilds the tree from the served entries | a witness signing a root unrelated to the log it hands out |

**What the monitor keeps between runs is the point.** A snapshot proves nothing;
a *remembered* snapshot proves a witness has not gone back on it. The baseline
lives on the follower, never on the witness, and only ever moves forward — a
monitor that could be talked into lowering it could be talked into forgetting
the evidence that would convict.

Exercised in CI the way it would actually be attacked, not by calling an API
wrongly: `scripts/witness_adversarial.py` stands up a witness and a node, anchors
real sealed effects, then **rewrites an already-published entry directly in
SQLite** and requires the monitor to refuse and exit non-zero.

```
FAIL  same size (2), DIFFERENT root.
      was  sha256:0ea42ce0769c2dcc…
      now  sha256:1070b0e4c531639b…
      This witness rewrote history it had already published.
```

### The signed answer

The change underneath all of this is small and is the one that matters. A node
asks a witness *how far have you vouched for me?* before building its proof.
That answer used to be a bare integer, which meant a witness could tell the node
one thing and an auditor another and neither could prove it — two rumours.

It is signed now, and the signature covers the witness's own log position at the
moment it answered. **The same two answers become two statements over one key
that cannot both be true.** A split view stops being undetectable and becomes
self-incriminating, which is what lets several parties who do not trust each
other rely on one witness without any of them having to believe it.

"Never seen this node" is signed too. A witness has to be holdable to a denial,
or denial is the one free lie.

What travels on these routes is heads, roots, keys and signatures — no payload,
no capability, no session, no operator. A witness has nothing to leak, which is
what makes one usable by the organisations that most need it.

---

## The marketplace

Expertises are distributed through a **federable** registry — anyone can host one with
`aura registry serve`, exactly like a container registry, which is what makes the
neutrality of the ecosystem credible.

```powershell
.\kernel\aura.exe registry serve                 # host a registry (its own port)

.\kernel\aura.exe publish my-skill\              # zip + sign (Ed25519) + upload
.\kernel\aura.exe add acme/vision/invoice-ocr    # verify + review permissions + install
.\kernel\aura.exe add --capability sensorial.ocr # discover by capability, not name
.\kernel\aura.exe run acme/vision/invoice-ocr    # start it against the local node
```

Installing shows you exactly what you are trusting *before* it lands — the
publisher key, and the Expertise's declared permissions ("can call `api.acme.com` and
nothing else") — then asks for confirmation.

Registry guarantees, all enforced and tested:

- **Immutable versions** — republishing a version with different content is
  rejected; you must bump the version. Republishing identical content is idempotent.
- **Trust-on-first-use** — the first publish binds a package id to its publisher
  key; a later version signed by a *different* key cannot hijack the id, even if
  that signature is otherwise valid.
- **Tamper-proof coupling** — the signature covers the manifest hash *and* the
  artifact hash together, so neither can be swapped independently.
- **Safe extraction** — a path-escaping entry in a package is refused on install.

---

## Explainability & replay

Every session persists an append-only causal event log — each message names the
message that caused it. Two tools read it.

**`aura why`** walks the chain backwards from the failure (or the last activity)
to the root and narrates it with the local LLM:

```
> aura why sess-90615a146927
  FAILED — causal chain from root to failure:
  │ 1. [data]             client.text_out    {"text":"send the confidential report"}
  │ 2. [data]             eco.text_in        {"text":"send the confidential report"}
  │ 4. [confirm_request]  client.confirm_in  {"question":"Approve delivery…"}
  │ 5. [confirm_response] client             {"approve":false}
  6. [error]            client.text_in     {"detail":"delivery … denied by user"}

  why › The root cause is that the user denied the delivery of the confidential report.
```

With no LLM Expertise connected it degrades cleanly to the annotated deterministic
chain. Called with no session id, it explains the most recent one.

**`aura replay`** turns recorded real traffic into an eval suite — it re-sends a
session's original client inputs into a *new* session of the current graph and
diffs the outputs:

```powershell
.\kernel\aura.exe replay sess-c0884792d2b4          # verdict: 3/3 outputs identical
.\kernel\aura.exe replay sess-… --graph chat-v2     # A/B against a different graph
.\kernel\aura.exe replay sess-… --deny-gates        # exercise the denial path
```

---

## Federating nodes

Each node runs standalone (leaf-node autonomy). Federation *widens* what a node
can resolve by proxying another node's Expertises as if they were local.

```powershell
# On an edge box (node B): run, say, the OCR skill.
# On your laptop (node A):
.\kernel\aura.exe federate http://edge-box:9080
#   federating http://edge-box:9080 → 1 skill(s) proxied into the local node (route: lan)
#   node A now resolves sensorial.ocr.image — the work runs physically on B,
#   replies stream back with causality intact.
.\kernel\aura.exe federate http://edge-box:9080 --capability sensorial   # filter
```

The bridge is pure userland: it is simultaneously an Expertise-client of the local node
(registering proxy Expertises) and a stream-client of the remote node (driving graphs
there), relaying envelopes between them. It required no kernel changes, which is
some evidence that the micro-kernel boundary is drawn in a useful place. It also
is covered by tests (`fed`, 87%), including that `cancel` and `idem` survive
the node boundary.

**Negotiated transport (C3 rule 5).** The bridge keeps one persistent connection
per federated capability, reused across every relay — not redialed per
envelope, which is what it used to do (confirmed by the wire, not assumed: a
five-message exchange meant five WebSocket handshakes and five disconnected
remote sessions). Cancelling one relay sends a targeted `cancel` envelope on
that shared connection rather than closing it — closing it would abort every
other relay riding along — and `aura federate` prints what route it measured
to the remote (`same-host` / `lan` / `relay`, timed against `/healthz`).
Scoped to what's actually verifiable without two genuinely separate networks:
QUIC/WebRTC and NAT traversal remain future work.

---

## Standards at the borders

Deep Axiom speaks the ecosystem's protocols on its edges, so it interoperates
instead of competing with them.

**MCP server.** Every connected Expertise is automatically a tool. Plug Deep Axiom
into Claude Code, Cursor, or any MCP client:

```powershell
claude mcp add --transport http aura http://localhost:9080/mcp
#   tools/list → logical_echo, cognitive_llm_chat, sensorial_api_crm_list_users, …
#   tools/call runs the skill through the normal client path
```

Tool names come from capabilities; input schemas are derived from each Expertise's
ingress schema.

**It streams.** A `tools/call` from a client that sends
`Accept: text/event-stream` is answered as one: each chunk an Expertise produces
becomes an MCP `notifications/progress` message as it is produced, and the
JSON-RPC response closes the stream. A client that does not ask for a stream
still gets the buffered JSON body. This border used to be request/response
only, which made it contradict the argument the rest of the runtime rests
on — an Expertise that streams token by token should not be flattened into a single
reply at the one boundary an external agent actually uses.

**Its gates can be answered.** An effect invoked over MCP is gated the same as
any other, but the client on that socket is a program, so there is no human on
it to ask. The question is parked in the node's approval queue and answered
from the control-plane UI, `aura approve`, or `POST /v1/approvals/{id}`; the
call blocks until then and denies itself if nobody answers. It previously
resolved as an automatic refusal with a pointer to the UI — safe, but it meant
an external agent could read through this node and never act through it. See
[Guarding an agent's tools](#guarding-an-agents-tools), which is what that
unlocked.

**It speaks both generations of the protocol, on the one endpoint.** MCP
2026-07-28 removed the handshake: there is no `initialize` and no session,
every request says which revision it is and who is asking, and says it again in
HTTP headers so that a proxy can route on it without reading the body. A client
that makes such a request is served that way. `server/discover` says what this
node speaks, every result is marked `resultType: "complete"` and names the
server that answered, and a request whose headers disagree with its body is
refused with the revision's own error rather than guessed at. A client that
opens with `initialize` is served as it always was, in the revision it asks
for — 2025-11-25, 2025-06-18 or 2025-03-26. Nothing is configured, and a
request is one or the other from its first byte.

The two generations mean opposite things by a dropped connection, and the node
follows each. In 2026-07-28 closing the connection *is* the cancellation: the
chain the call started is cancelled, the kernel stops routing it, and every
Expertise working on it is asked to stop. The revisions before it say a drop is
not a cancellation, so there nothing is asked to stop: a call waiting on one
JSON body runs to its end, and one being streamed is no longer listened to.

What it does not do. Of the 2026-07-28 methods it answers `server/discover`,
`tools/list` and `tools/call`; anything else is `404`, method not found. A gate
still holds the request open until a person answers — it is not returned as an
`input_required` result for the client to come back to. A legacy client's
`notifications/cancelled` is accepted and ignored: this server issues no
session, so it has nothing to tell one caller's request 7 from another's. And
access is the node's bearer token; the OAuth flow MCP describes for protected
servers is not offered. A request that carries an `Origin` the node does not
allow is refused, which is the DNS-rebinding guard the specification asks of an
HTTP server.

CI runs this border against the official Go SDK rather than against the
kernel's own reading of the specification
([`scripts/mcp_interop_check.py`](scripts/mcp_interop_check.py)): its client is
served at 2026-07-28 with no handshake on the wire, and at each older revision
with one.

**A2A Agent Card** at `/.well-known/agent-card.json`, built from the live
catalog, so other agents can discover this node and its Expertises. It has the
shape of A2A 1.0, and it is signed.

```bash
curl -H "Authorization: Bearer $(cat ~/.aura/node.token)" \
  http://localhost:9080/.well-known/agent-card.json
```

Discovery only: the A2A *message* protocol is not implemented, and "A2A
support" here should be read as exactly this card. Three things about it follow
from that, and from saying only what is true:

- **Its one interface is the node's own.** A 1.0 card must list at least one
  way to reach the agent, each under a protocol binding. The three A2A defines
  (`JSONRPC`, `GRPC`, `HTTP+JSON`) would each say an A2A endpoint is listening,
  and none is. The card names the node's client stream (`/v1/stream`) under a
  binding identifier that is the URL of [C3](spec/c3-channel.md). An A2A client
  finds no binding it speaks and stops there. The addresses are the ones the
  card was asked for at: a node does not know the name the world reaches it by.
- **A node with nothing connected has no card.** A 1.0 card must list at least
  one skill, and the skills are the connected Expertise. With none, the path
  answers `404` and says why.
- **It is behind the token, like the catalogue it is built from,** and says so
  in the 1.0 way: a `Bearer` scheme and a requirement for the `operator` scope.

**The signature** is a JWS over the card canonicalised with JCS (RFC 8785), as
the A2A specification's section 8.4 describes, made with the node's Ed25519
identity — the key that signs its ledger checkpoints. `alg` is `EdDSA`, `kid` is
the key's RFC 7638 thumbprint, and `jku` points at `/.well-known/jwks.json` on
the same node. Whoever already trusts that key, from a receipt or a witness or
`aura verify`, can check the card against it without trusting the address the
card came from; fetched from the same node, the key proves only that the card
was not changed on the way. `scripts/a2a_card_check.py` has the A2A reference
SDK fetch a real node's card, parse it and verify it, and CI runs it.

`/.well-known/agent.json`, where A2A put the card before 1.0, serves the same
document. Through 0.4.0 the card was unsigned and carried a top-level `url`,
which a client could read as an A2A endpoint.

**OpenTelemetry export.** The causal log becomes OTLP traces — one span per
envelope, `parentSpanId` set to the causal parent — so any OTel backend (Jaeger,
Grafana Tempo, …) renders the causal tree of a session:

```powershell
.\kernel\aura.exe trace sess-… --otlp http://localhost:4318   # to a collector
.\kernel\aura.exe trace sess-… --out trace.json               # or to a file
```

---

## Guarding an agent's tools

Everything above assumes you are building *on* this runtime. This does not.

An agent — Claude Code, Cursor, OpenClaw, anything speaking MCP — calls its
tool servers directly. Whatever a tool will do, it does; nothing decides
whether it should, and nothing records that it did. `aura guard` puts this
node's checkpoint in the middle of that path without asking anyone to rewrite
an agent or adopt a runtime:

```
agent ──▶ aura /mcp ──▶ executor ──▶ guard ──▶ the real MCP server
                          │
                    policy · gate · ledger
```

Point it at the `mcpServers` config you already have — the format Claude
Desktop, Cursor and the rest already write, unmodified:

```powershell
.\kernel\aura.exe guard --config .\claude_desktop_config.json --dry-run
```

```
  aura guard — would guard 2 tool(s) on node node-7d6794d2

  TOOL                CAPABILITY                    ON CALL
  ------------------  ----------------------------  ------------------------
  github/delete_repo  motor.mcp.github.delete_repo  human approval + sealed
  github/list_repos   motor.mcp.github.list_repos   human approval + sealed

  2 of 2 act on the world and are gated; the rest are read-only.
```

Drop `--dry-run` to guard for real, then point the agent at this node instead
of at the servers directly:

```powershell
claude mcp add --transport http aura http://localhost:9080/mcp
```

From then on a call into a tool that acts on the world stops and waits:

```powershell
.\kernel\aura.exe approvals
#   01M051C3ZTJQ…
#       Approve delivery to s.call?
#       tool     motor_mcp_github_delete_repo (via mcp)
#       args     {"body":{"repo":"prod-database"}}
.\kernel\aura.exe approve 01M051C3ZTJQ…      # or --deny
```

and the effect is sealed into the ledger like any other, with a receipt that
verifies offline.

**How this is built matters more than what it does.** Guard contains no policy
code, no gate code and no ledger code. It connects to `/ws/skill` — the same
inversion-of-control socket any out-of-process Expertise uses, holding no kernel
privileges — and registers one Expertise per upstream tool, typed `motor` or
`sensorial`. From the executor's side there is nothing special about them, so
they inherit the human-approval invariant, the ledger, cancellation and replay
for free. A guard that made its own decisions would be a second checkpoint, and
the argument of this whole runtime is that there is exactly one.

**A tool is gated unless it proves otherwise.** MCP lets a server annotate a
tool `readOnlyHint`. Guard registers everything as `motor` — gated — including
every tool on a server that annotates nothing at all. `--trust-annotations`
honours the hint and leaves those tools ungated. The default is strict in that
direction on purpose: `readOnlyHint` is a claim made by the same server the
call is about, exactly like a C5 attestation is a claim by the Expertise that made
it. Believing it in order to *skip* a gate would let a server disarm the guard
by lying about itself; believing it in order to *require* one costs a prompt on
a tool that only reads.

**What this does not do, said plainly.** A guard that can be bypassed is
theatre. Nothing here stops an agent from talking to the original MCP server
directly — the guarantee holds exactly as far as your control over the agent's
configuration does. That makes this useful on a machine or in a team where the
config is managed, and decorative where it is not. There is no network
enforcement, no egress control, and no attempt to detect an agent routing
around it.

**It speaks to each server in the protocol that server has.** Guard's first
question to a server is `server/discover`, the one request every MCP 2026-07-28
server must answer. A server that answers it is spoken to in that revision: no
handshake, every request carrying its version, and the standard headers — the
method, the tool's name, and any argument the tool's schema marks
`x-mcp-header`, repeated in an `Mcp-Param-` header and encoded when the value
does not fit in one as it is. A server that answers anything else — an error of
any kind, a success that is not a discovery result, or nothing at all — gets
the `initialize` handshake: asked for 2025-11-25, and accepted in whichever of
2025-11-25, 2025-06-18, 2025-03-26 or 2024-11-05 the server answers with. The
session id it hands out is presented on every request after it and ended on
shutdown. A stdio server that dies of being asked
a question before its handshake is started again and given the handshake first.
Which of the two a server turned out to be is in guard's log, one line each:

```
guard: upstream connected server=<name> protocol=2026-07-28 era="per-request metadata, no handshake" tools=<n>
guard: upstream connected server=<name> protocol=2025-06-18 era="initialize handshake" tools=<n>
```

A tool whose `x-mcp-header` marks break the revision's rules is left out — the
revision requires that of a client — and guard says so in its log, so the tool
is not quietly missing. A tool that answers by asking its caller a question (an
`input_required` result: an elicitation, a sampling request) fails with an
error that says so; guard has no person and no model to answer on a server's
behalf.

**Stopping a call that is under way.** When the chain a call belongs to is
cancelled — the agent hung up on a 2026-07-28 connection, or a client sent
`cancel` — guard ends the call upstream, in the way that server's transport and
revision use: by closing the connection to a 2026-07-28 server over HTTP, by
closing it and sending `notifications/cancelled` to an older one, and by
`notifications/cancelled` over stdio. Whether the tool then stops is the
server's own business. The official Go SDK, for one, passes a dropped
connection on to a tool only when the server opted in
(`PropagateRequestCancellation`), and a tool that has already acted has acted:
this stops work, it does not undo any.

Both directions are run in CI against servers built on the official Go SDK — a
2026-07-28-only one, a handshake-only one and one that keeps both, over HTTP
and over stdio — by
[`scripts/mcp_interop_check.py`](scripts/mcp_interop_check.py).

**A server that asks for OAuth.** An HTTP server may be a protected resource:
it answers `401`, says where its authorization server is, and expects a bearer
token that server issued for it. Somebody has to sign in for that, so it is a
command of its own, run once at a terminal:

```
$ aura guard login --config servers.json

  notes  http://127.0.0.1:9405/mcp

  Open this address in a browser and authorize:

    http://127.0.0.1:9405/as/authorize?client_id=registered-1&code_challenge=…&code_challenge_method=S256&redirect_uri=http%3A%2F%2Flocalhost%3A39349%2Fcallback&resource=http%3A%2F%2F127.0.0.1%3A9405%2Fmcp&response_type=code&scope=notes%3Aread+offline_access&state=…

  Waiting for the answer. If the browser is on another machine, paste the
  address it ends up at — it starts with http://localhost — here.
  authorized — the server accepted the token and listed 5 tool(s)
    issued by   http://127.0.0.1:9405/as
    client      registered-1 (registered)
    token for   http://127.0.0.1:9405/mcp
    scopes      notes:read offline_access
    expires     2026-12-12 02:41 — renewed without asking again
    kept in     /tmp/d/mcp-oauth.json
```

That run is against the test server CI uses (below), not against a product's.
Without `--server <name>` it goes through every HTTP server in the file and
logs in to the ones that ask. The last thing it does is ask the server for its
tools with the token it was just given: a login that ends with a token the
server will not take has not worked, and that is found out there.

A guard started afterwards presents the token on every request to that server,
renews it shortly before it expires, renews it once more if the server refuses
it anyway, and writes each renewal back. Until somebody has logged in, the
server is not guarded, and guard's log says why and what to run rather than
calling it unreachable:

```
level=ERROR msg="guard: upstream wants authorization" server=notes reason="it asks for a token and nobody has authorized this client yet" run="aura guard login --config servers.json --server notes"
```

The same line appears later if a grant can no longer be renewed, or if a call
is refused for lacking scope. That call fails and says so; the scopes it lacked
are written down, and the next login asks for them along with the ones it
already had. A guard that is running reads the grant afresh on every call, so
logging in again does not need it restarted. A server guard could not connect
to when it started is the exception: it is not dialled again, and guard has to
be started again for it.

The flow is the one the MCP 2026-07-28 authorization specification describes —
OAuth 2.1's authorization code with PKCE — and each check in it is there
because of a specific way of being fooled:

- **Where the authorization server is** comes from the server's protected
  resource metadata (RFC 9728): at the address its `401` names, otherwise at
  the two well-known addresses, the one for the server's own path first.
  Metadata that describes some other resource is refused. Accepting it would
  let a server have guard fetch a token meant for somebody else and hand it
  over.
- **The authorization server's own metadata** is looked for at the RFC 8414 and
  OpenID Connect addresses, in the specification's order, and is used only if
  it calls itself by exactly the name it was looked up under. One that does not
  say it supports PKCE with `S256` is not used. No redirect is followed, and
  plain http is accepted for any of this only when the MCP server is itself on
  this machine.
- **A client id** is come by in this order: one you registered yourself and put
  in the entry; a client metadata document — its URL is the id — where the
  authorization server reads those and you configured one; dynamic
  registration (RFC 7591), as a `native` application, kept per authorization
  server and reused the next time; and failing all three, an error that says
  what to register.
- **The request** names the server as its `resource` (RFC 8707) at the
  authorization endpoint and at the token endpoint, and asks for the scopes the
  refusal named — or, if it named none, the ones the metadata lists — plus
  `offline_access` where the authorization server offers it.
- **The answer** comes back to `http://localhost:<port>/callback`, bound on the
  loopback interface only. It has to carry the `state` that was sent; anything
  else that reaches the port is turned away and changes nothing. Then, before
  the code in it goes anywhere, the issuer check (RFC 9207): an `iss`
  that is not the authorization server's, character for character, is rejected
  and nothing else in that response is read or shown, and a missing one is
  rejected when the server said it sends it.
- **The token** has to be a Bearer token. It is filed under the server's
  address and presented to that address and no other: not to another path on
  the same host, and not across a redirect — with a token on the request, guard
  does not follow one.

What an entry may say about it, all of it optional:

```json
{"mcpServers": {"crm": {
  "url": "https://mcp.example.com/mcp",
  "oauth": {
    "clientId": "…",
    "callbackPort": 8080,
    "scopes": "read write",
    "authServerMetadataUrl": "https://auth.example.com/.well-known/openid-configuration",
    "clientMetadataUrl": "https://tools.example.com/aura-guard.json"
  }
}}}
```

`clientId` is a client you registered at the authorization server, with
`http://localhost:<callbackPort>/callback` as its redirect address. `scopes`
replaces what the server asks for. `authServerMetadataUrl` is for an
authorization server that does not publish its metadata where the standards
say. Those four are the keys Claude Code documents for the same object;
`clientMetadataUrl` is this command's own. A client secret is never read from
the file: `aura guard login` takes it from the `MCP_CLIENT_SECRET` environment
variable and uses it only for a server whose entry has a `clientId`.

The grant — the access token, the refresh token, the client it was issued to —
is kept in `<data>/mcp-oauth.json`, written with mode `0600` like the node's
own token beside it. It is a file and not an entry in the operating system's
keychain, and it is not part of `aura backup`. `aura guard logout` deletes it
here and revokes nothing at the authorization server. A stdio server has no
part in any of this: it takes its credentials from the `env` of its entry, as
the specification says it should.

CI runs the whole of it — the refusal, the login, a guarded call, a token that
runs out and is renewed, the logout — with the same script as the rest of this
section, against a server behind the official Go SDK's bearer-token middleware.
That middleware writes the `401` and serves the metadata, so what guard reads
there is somebody else's output. The authorization server in that run is not:
it is a stand-in written for the test, which enforces PKCE, the registered
redirect address and the resource, and approves with nobody there. **No real
identity provider has been tried** — no hosted MCP server, and none of the
products people actually run as an authorization server — and that is where
the surprises in OAuth are. Also not done: client authentication other than a
shared secret (`private_key_jwt`), tokens that are not Bearer tokens (DPoP),
revoking a token on logout, the specification's authorization extensions, and
asking for more scope in the middle of a call rather than at the next login.

One limit of another kind: a gated call holds the agent's request open while it
waits, which some agents will time out on before a human gets there.

---

## Deploying and operating a node

Everything above is about what a node does. This is about running one, which is a
different set of questions and had different answers until recently.

### What happens when a node dies, measured

The honest answer used to be "sessions die with it", and the roadmap carried a
Large item to fix that. Measuring it changed the shape of the problem.

A node does not have to be rebuilt after a crash; it has to be *restarted*. The
state that matters is already recoverable — `resumeFromLog` reconstructs a
session's dedup window, causal indexes, pending gates and per-hop counters
whether the client or the kernel was what died — and the SDK reconnects on its
own. So recovery is process start plus the phases below, and here is what those
actually cost (`go test ./cmd/aura/ -run Recovery -v` reproduces it):

| | Total | Of which |
|---|---|---|
| Cold start, empty directory | **29 ms** | store 28 ms |
| Warm start, 200 sealed effects | **9 ms** | ledger tree 1 ms |
| Warm start, 4,000 sealed effects | **16 ms** | ledger tree 9 ms |
| Restart after a clean shutdown | **10 ms** | lease wait 7 ms |
| **Restart after a SIGKILL** | **10.04 s** | **lease wait 10.03 s** |

The last row is the whole story. **After a crash, recovery is the lease TTL and
almost nothing else** — the node itself is back in three milliseconds, and the
rest is a replacement waiting for a dead holder's claim to expire, because
starting sooner would mean two writers on one ledger.

Two consequences worth being explicit about:

- **`--lease-ttl` is the recovery-time knob**, not the architecture. If two
  seconds of downtime is acceptable, `--lease-ttl 2s` gives you that today. The
  cost is symmetric: a *live* node stalled longer than its TTL — a long GC
  pause, a suspended host, a throttled container — will be presumed dead and
  displaced. Ten seconds is the default because it clears ordinary scheduling
  hiccups.
- **A warm standby would buy very little.** It exists to skip a start-up cost
  that measures in milliseconds; the seconds are in the lease, and a standby
  waits for the same lease. The case for one is not speed.

### The degradation contract

What a node dying actually costs, so it can go in an SLA rather than be
discovered:

| | |
|---|---|
| **Reads** | Unaffected while the node is down *if your application reads its own stores directly*. AURA is on the effect path, not the read path. |
| **Gated effects** | Stop. Anything requiring human approval and a sealed receipt cannot proceed until the node is back. |
| **Live sessions** | Interrupt, then resume on reconnect with their state intact — pending gates included. Clients must reconnect with the same session id; the SDK does this on its own. |
| **The ledger** | Never at risk. Entries already sealed are durable, and the lease guarantees no second process appends beside a live one. |
| **Recovery time** | `--lease-ttl` after an unclean stop; effectively immediate after a clean one. |

The question to answer before deploying is still the one at the top of the
roadmap — *if AURA falls over, does your application degrade or stop?* — but it
is now answerable with a number instead of a shrug.

### Shutdown is the part that had to be fixed first

`aura up` handles SIGINT and SIGTERM: it stops accepting connections, gives
in-flight requests a bounded window (10 s, inside both Docker's and Kubernetes'
default grace periods), and only then closes the writers and the database — in
that order, which is the order `store.Close` documents.

That sequence is why every `Close()` in this codebase means anything. Before it
existed, `ListenAndServe` blocked forever, the deferred cleanup never ran, and
SIGTERM — what `docker stop`, a pod deletion and `systemctl stop` all send —
killed the process outright. The store's shutdown ordering, seglog's 1 MiB
buffered writer and the SQLite writer's drain were all unreachable in practice,
on every deploy. Under a container runtime the kill follows the signal by a fixed
grace period, so an orderly shutdown was not unlikely; it was impossible.

A clean stop prints `stopped cleanly` and leaves the ledger and event log
consistent. CI asserts both — that the drain happened, and that `aura verify`
reports SOUND afterwards, because a clean-looking log over a broken chain would
be the worst of the two outcomes.

### Two endpoints an orchestrator needs

```
GET /readyz    open        is this node worth sending traffic to?
GET /metrics   token       Prometheus text
```

`/readyz` is deliberately stricter than `/healthz` and deliberately open. A
liveness probe answers as soon as the listener is up; readiness answers only once
the store and the ledger are usable. Conflating the two is why a rolling deploy
sends traffic to a new pod that is running and not working. It is open because a
container runtime's probe holds no credential — a readiness check that answers
401 keeps a healthy node out of rotation forever.

`/metrics` is **not** open. The series include live session counts, ledger size
and the pending approval queue, which is a useful picture of what this node is
doing for somebody who should not have one. A scraper can carry a bearer token.

The metric worth watching first is `aura_store_batch_mean`. Near the batch cap
means the commit itself is your ceiling and adding writers to one SQLite file
would make it worse; near 1 under load means the limit is somewhere else.
`aura_store_commit_fallbacks_total` above zero means some write is failing a
constraint and each one costs a slow commit. `aura_event_log_damaged_segments`
above zero means a sealed file changed after it was closed — investigate rather
than restart.

### The container

```bash
docker compose up
```

Distroless, non-root, CGO-free. Two lines in the Dockerfile are load-bearing
rather than boilerplate: `STOPSIGNAL SIGTERM` with an **exec-form** entrypoint,
so the signal reaches PID 1 and PID 1 is the kernel. With a shell-form entrypoint
the shell is PID 1, does not forward signals, and every stop becomes a SIGKILL —
which is exactly the failure the section above describes.

`docker build` is not yet run in CI, so the image is written and not proven. See
[ROADMAP.md](ROADMAP.md).

### The data directory is not a cache

It holds three things that cannot be regenerated:

- **`identity/`** — the node's Ed25519 keypair. Every checkpoint and every
  witness statement verifies against it.
- **`kernel.db`** — the effect ledger. This is the evidence.
- **the encrypted secrets** — and the broker's encryption key is *derived* from
  the identity key, so a data directory restored **without** `identity/` yields
  ciphertext nobody can open. That is the correct outcome for a stolen database
  file and a catastrophic one for a partial backup.

Back it up like a database, not like a cache. There is no documented
backup/restore procedure yet, and no key rotation; both are in
[ROADMAP.md](ROADMAP.md) under what blocks production.

### What a node does not survive

A node is one process. What happens when it dies depends on whether anything
was standing by.

**With a standby, on the same host.** Start a second node on the same data
directory with `--standby`:

```bash
aura up --data /var/lib/aura                 # the node
aura up --data /var/lib/aura --standby       # stands by; takes over when the first dies
```

The standby holds no claim and opens nothing the live node is writing — the
causal event log is opened only by whoever holds the write lease, because
opening it repairs a torn tail and only the writer may do that. It watches the
lease, and takes over on either of two signals:

- *The leader's process no longer exists.* On the same host the standby can
  ask the operating system, so a node that was SIGKILLed, OOM-killed or
  crashed is replaced without waiting for anything to time out. Measured with
  two real binaries and a session in progress: **21–118 ms from the kill to
  `/healthz` answering again on Linux**, about half a second on Windows.
  That is an idle node. The standby reads the active segment of the event
  log before it answers, so the gap grows with what the dead node had
  written to it: [`aura demo`](#a-node-under-fire-aura-demo) kills a node
  carrying 324 sessions with up to 128 MiB in that segment, and measured
  0.4–2.1 s on a laptop.
- *The leader's heartbeat expired.* The only evidence there is about a leader
  that is alive but stalled, and it costs a full `--lease-ttl` (10 s by
  default), by construction: the TTL is the promise not to displace a node
  that merely paused.

The process check is trusted only where it cannot be wrong in the dangerous
direction — the holder recorded this host and this PID namespace — so two
containers that share a volume and a hostname but not a process table never
reason about each other's PIDs. Every remaining error falls the safe way: a
reused PID reads as "alive" and the standby waits out the TTL.

What comes back is the *same node*: same identity, same ledger, same operator
token, so watch tickets it issued are still honoured. Expertise reconnect on
their own. A client that reconnects with the same `?session=` continues the
session — the dedup window, causal indexes, pending gates and per-hop counters
are rebuilt from the log — and the causal log holds both sides of the kill.
`scripts/failover_e2e.py` does exactly this against a built binary and is how
the numbers above were produced.

**Without one.** Nothing restarts the node; that is a supervisor's job
(systemd, a container runtime). A restarted node rebuilds in milliseconds, and
then waits out the dead node's lease, so recovery is about `--lease-ttl`.

**What neither survives is losing the machine.** The standby needs the data
directory, and the data directory is on the machine that died. SQLite over a
network filesystem is not a supported way around that. Shipping the log to a
second machine is on the [roadmap](ROADMAP.md), and until it lands the honest
question is still the old one: if this *machine* is gone, does your application
degrade or stop?

---

## The five contracts

Everything above rests on five small, formally specified, version-frozen
contracts in [`spec/`](spec/). They are the *only* thing AURA invents; a
conformance suite ([`spec/conformance/`](spec/conformance/), 67 checks, black-box
over the raw protocol) is how an implementation demonstrates it complies. That
is what lets alternative kernels and SDKs exist without fragmenting the
ecosystem — though 67 checks test C1-C3, not every behaviour a real kernel
needs, and C4/C5 have their own guarantees checked by an adversarial CI job
rather than by that suite (see [Security model](#security-model)).

- **C1 — Manifest** ([spec/c1-manifest.md](spec/c1-manifest.md)): what an Expertise is
  — identity, type, capability, typed ports with mandatory schemas, declared
  permissions and resource needs, optional compensation metadata, signature.
- **C2 — Graph IR** ([spec/c2-graph-ir.md](spec/c2-graph-ir.md)): the single graph
  format both human YAML and planner output compile to — nodes declaring a
  *capability demand*, edges with optional human-approval gates, parallel waves.
- **C3 — Channel** ([spec/c3-channel.md](spec/c3-channel.md)): the message envelope
  and its normative semantics — FIFO ordering, at-least-once delivery with
  idempotency, mandatory back-pressure, causal `cause_id`, cancellation,
  declarable QoS, negotiated transport, metering, an optional effect receipt,
  and an optional inference attestation.
- **C4 — Effect Ledger & Policy** ([spec/c4-ledger.md](spec/c4-ledger.md)): the
  Effect Checkpoint every `motor.*` delivery passes through — authorize by
  node policy, attest into a hash-chained entry, commit to an RFC 6962 Merkle
  head, periodically sign it, optionally have a third party counter-sign it —
  and the offline verification a conforming implementation must support.
- **C5 — Inference Attestation** ([spec/c5-attestation.md](spec/c5-attestation.md)):
  what an Expertise asserts about how it produced an output — engine, model,
  revision, quantization, sampling parameters, seed — content-addressed and
  cited by every effect it causally led to. C4 answers *by whose authority*;
  C5 answers *on what basis*. It is careful about its own limits: an
  attestation is an assertion bound unforgeably to its consequences, not proof
  of what executed.

**Interruption is a guarantee, not a request.** A client can abandon a chain
mid-flight — the "stop talking, I changed my mind" of a live conversation. The
kernel marks that chain cancelled and routes nothing further belonging to it,
so an Expertise that ignores the cancel and keeps generating produces output that
goes nowhere. It also *asks* every Expertise working on the chain to stop, at any
depth, each addressed with the `cause_id` that Expertise will recognise — an Expertise
three hops down never saw the id the client named. Cancelling is scoped to the
one chain: a second utterance, or a vision stream sharing the session, is
untouched.

Frozen means additive-only within a major version; a breaking change requires a
new major and a written justification.

---

## Security model

Security is *designed* to be **progressive** — friction appears exactly where
risk appears, and nowhere else. That is the intent; what follows is how much of
it the code enforces today, because the gap matters more than the intent.

### What already requires this

The rest of this section describes mechanisms. This part says what obliges them,
which is specific, past the drafting stage, and — as of July 2026 — later than it
used to be.

**[Regulation (EU) 2024/1689](https://artificialintelligenceact.eu/) — the EU AI
Act — requires this of high-risk AI systems from 2 December 2027.** The date was
2 August 2026 until [Regulation (EU) 2026/1744](https://eur-lex.europa.eu/eli/reg/2026/1744/oj),
the Digital Omnibus on AI (in force 27 July 2026), deferred the high-risk regime:
Annex III stand-alone systems to **2 December 2027**, Annex I embedded systems to
**2 August 2028**. What the amendment moved is the application date. The
substance of Articles 12 and 14 is unchanged, and both are directly about what a
runtime must emit rather than about what an organisation must promise:

| | Requirement | What answers it here |
|---|---|---|
| **Art. 12** — Record-keeping | *Automatic* recording of events over the system's lifetime, serving risk identification (Art. 79), post-market monitoring (Art. 72) and deployer oversight (Art. 26(5)). Deployers retain logs **at least six months**. | The causal event log (C3 rule 7) and the effect ledger (C4). Automatic because the executor writes them, not the graph author. Retention is an operator decision: the log keeps everything by default, and `--event-log-max` bounds it — set it above your retention obligation, not below. |
| **Art. 14** — Human oversight | The system can be effectively overseen by **natural persons** while in use. | The approval gate as a kernel invariant, and the **signed approver** — a log recording that "a human approved" evidences oversight by nobody in particular. See [Signed approval](#signed-approval--who-allowed-it). |

**On the deferral, plainly:** it removes the emergency, not the requirement. A
reader deciding what to build this quarter should weigh two things it does not
change. First, **ISO/IEC 42001** clause 9.2 requires internal audit against your
own AI policies with a documented chain from finding to correction — which is
`aura audit` plus `aura why` — and it is in force today, certifiable now, and
already appearing in procurement questionnaires that do not wait for Brussels.
Second, an audit trail is a property of the execution path rather than a module
beside it: a system that was not built to emit this evidence is rebuilt, not
extended, when it has to. That is an argument for using the extra sixteen months,
not for spending them.

The **harmonised standards** that will operationalise Article 12 — prEN 18229-1,
ISO/IEC DIS 24970 — are still drafts, which is worth knowing for two reasons:
nobody can yet claim conformance to them, and the shape of the required evidence
is now being decided *during* the deferral rather than settled before it. That
cuts both ways — the target may still move, and there is an unusually long window
in which to influence where it lands.

A caution that belongs in a security model rather than in marketing: **none of
the above makes a deployment compliant.** Article 12 is one obligation among
many, this kernel emits records rather than performing a conformity assessment,
and no tool can do that part for you. What it removes is the common failure where
an organisation discovers at audit time that the records exist only as
application logs nobody can prove were not edited.

### Authentication — what a default node does

`aura up` with no flags binds **loopback**, generates a **bearer token** on
first start (written `0600`, printed once, reused on restart), requires it on
`/v1/*`, `/ws/*`, `/mcp` and the A2A card, and checks the **Origin** of a
WebSocket upgrade and of a request to `/mcp` against an allowlist. `--listen 0.0.0.0` is an explicit opt-out that prints a
warning; `--tls-cert`/`--tls-key` terminate TLS; `--no-auth` disables the token
for a single-user loopback node and says so loudly at startup.

Three paths are open without a token, each for a stated reason: `/healthz`
(liveness probes hold no credential), `/hooks/*` (webhook senders authenticate
with their own HMAC instead), and the UI's static assets (a browser must load
the page before it can present anything). The capability catalog is **not**
among them — it names every effect the node can produce.

The origin check is separate from the token on purpose: a browser attaches
credentials to a cross-site WebSocket handshake by itself, so the token alone
would not stop a malicious page driving a node the user is authenticated
against.

### Authorization — the node decides, not the graph

A node loads an authorization policy at startup, hashes it, and prints the hash.
Deny-by-default for `motor.*`; first matching rule wins; no expression language,
because a policy an auditor cannot read by looking at it is not a policy.

```yaml
policy: 1
default_effect: gate
rules:
  - match: "motor.tts.speak"
    decision: allow
    reason: "speech is continuous; per-clause approval is unusable"
  - match: "motor.erp.*"
    decision: gate
    limit: { per_minute: 10 }
  - match: "motor.payments.*"
    decision: deny
```

**A graph may be stricter than policy, never laxer.** A `deny` is absolute. An
edge asking for `human-approval` always gets it. An edge declaring
`"gate": "none"` is a *request*, honoured only by a node that granted graphs
that authority — which is what closes the hole where anyone able to POST a graph
could waive the kernel's strongest guarantee. Running `aura up` without
`--policy` loads a built-in default that is a real hashed document, reproducing
the pre-policy behaviour so the seeded graphs still work.

**A waiver is recorded as one.** Where a policy does grant graphs that
authority, the entry sealed for the effect carries `waived: true` — because
`decision: allow` alone cannot distinguish "the operator's policy cleared this"
from "whoever registered this graph cleared it", and a graph is a JSON document
anyone able to reach the control surface may POST. The credential broker refuses
to spend a receipt carrying it, so a waiver stays a way to lower friction and
does not become a way to mint the authorization that buys a secret. See
[C4](spec/c4-ledger.md) and [The credential broker](#the-credential-broker).

**When the ledger cannot be written.** Sealing writes to a disk, and disks fill
up. `on_seal_failure` decides which of two bad outcomes this node prefers:

```yaml
on_seal_failure: deliver   # default: the effect goes through, the gap is logged
on_seal_failure: refuse    # the effect is stopped rather than left unattested
```

There is no third option where both the node stays up and the ledger stays
complete, so it is the operator's call rather than the kernel's. `deliver` is
the default because a runtime whose premise is that it never stops should not
turn a full disk into an outage; a node sealing payments wants `refuse`. The
startup banner prints which is in force, and an effect that could not be sealed
carries no receipt — so nothing downstream can mistake it for attested.

| Mode | Intended for | What it changes today |
|---|---|---|
| `local` | localhost, one user | The default. Token, origin check and policy all apply. |
| `site` | several nodes of one org | **Nothing beyond `local` yet.** Automatic node identity and encrypted inter-node channels are designed, not implemented. |
| `published` | third-party code / public network | Two things: an *omitted* gate on a `motor.*` edge is refused rather than repaired, and a graph-level waiver is never honoured whatever the policy says. |

Package signing does not depend on the mode: `aura publish` always signs
(Ed25519) and `aura add` always verifies the artifact hash and the signature
before installing. The registry binds a package id to its first publisher's key
and refuses a different one, and refuses republishing a version with different
content — both covered by tests.

### Scoped credentials

A node had exactly one credential. The CLI, the browser UI, a federation bridge
and every Expertise process presented the same bearer token, so "can reach this node"
and "is the operator of this node" were the same statement.

That made the credential broker's guarantee weaker than it reads. Its argument is
that skipping the Effect Checkpoint gets you a 401 — true against a process
outside the node, and not against an Expertise, which held the operator's token and
could therefore register a graph waiving its own gate, seal an effect, and redeem
the receipt it had just minted.

```powershell
.\kernel\aura.exe token issue --capability motor.erp.write --label "erp writer"
#  tok-2sNkcJvt  scoped to motor.erp.write
#
#  mGN2mnCbyz6_fkh-Jd9bXcqBib2NSuHPll0swrQqtPE
#
#  This is the only time it is shown — only its hash is stored.
```

A `skill` credential may do three things: connect to `/ws/skill`, register as the
capability it was issued for, and spend a receipt for the credentials that effect
authorized. It cannot register a graph, read the ledger, store a secret, enrol an
approver or host a Wasm module.

Two properties are what make that real rather than nominal:

- **Registration is bound to the issued capability**, exactly and never by
  prefix. Registration is how a process declares what it *is* to the executor,
  and everything keys off that — which policy rule applies, whether an edge into
  it is an effect, which receipts it can spend. A narrow token free to register
  as anything would be a full one with a smaller name.
- **One ordered table decides what each scope may reach**, deny by default, in
  `internal/gateway/scope.go`. The same argument the policy engine makes about
  rules: an authorization model spread across forty handlers exists only as the
  sum of forty decisions, and a route added next year silently defaults to
  whatever its author remembered. Here a new route is closed to Expertises until
  someone widens the table in a diff a reviewer can see.

`aura token ls` lists what has been issued; `aura token revoke <id>` stops one
working at its next request. Revocation is recorded rather than deleted, for the
same reason an operator revocation is: an effect sealed while the token was valid
stays explicable afterwards.

The operator's own token is unchanged — it is still `node.token` in the data
directory, and a node that issues none behaves exactly as it did before.

**What this does not do.** It does not contain an Expertise that has already been
handed a credential it legitimately asked for, and it does not isolate the
process — see [Expertise isolation](#expertise-isolation). What it removes is the
standing operator authority that every Expertise used to carry merely by being
started.

### Attestation — the effect ledger ([C4](spec/c4-ledger.md))

Authorization decides whether an effect happens. Attestation is the separate
question of whether anyone can *prove*, later, that it did — and under what
authority. Every effect a node's policy authorizes — delivered outright, or
gated and then approved or refused — is sealed into an append-only ledger
entry:

```json
{ "seq": 42, "prev": "sha256:9f2a…", "actor": "acme/motor/erp-writer@1.2.0",
  "capability": "motor.erp.invoice.create", "decision": "gate", "outcome": "delivered",
  "policy": "sha256:7c1e…", "payload_sha256": "b5b3…" }
```

Five things make this evidence rather than logging:

- **Hash-chained.** Each entry cites the hash of the one before it
  (`prev`), computed over the entry's own content. Altering an old entry's
  content changes its hash, which breaks every entry sealed after it — the
  chain either recomputes cleanly end to end or it visibly does not.
- **Committed to a Merkle head.** Alongside the linear chain, entries form an
  RFC 6962 tree — the Certificate Transparency construction, chosen because it
  gives both proof types below against one shape and closes the
  second-preimage attack a naive tree has. Every checkpoint commits to the
  tree head as well as the chain head.
- **Periodically signed.** Every ~100 entries or 60 seconds, whichever comes
  first, the node signs its current head with its own Ed25519 key
  (`identity.Node.Keys`, generated on first start like every other keypair in
  this runtime). This is what a plain hash chain alone cannot give you: an
  attacker with direct database access could edit an old entry *and* repair
  every `prev` pointer after it, leaving a chain that still recomputes
  cleanly — but they cannot forge a signature over the new head without the
  node's private key.
- **Optionally counter-signed by a third party.** See
  [external anchoring](#external-anchoring) — the part self-signing cannot do.
- **Verifiable offline.** `aura verify [--data <dir>]` recomputes the entire
  chain *and* the tree, and checks every checkpoint signature directly against
  the SQLite file — no kernel process involved, and it never touches the
  private key, only the public one. `GET /v1/ledger/verify` runs the identical
  check against a running node, for convenience; the two can never quietly
  disagree, because it is the same function. Tampering either way — editing
  one entry, or editing an entry *and* repairing the chain after it — makes
  both report failure; this is exercised by a CI job that seals a real effect
  through a running node, edits `kernel.db` directly, and checks that both
  paths catch it.

### External anchoring

A node signing its own history establishes that **nobody altered it without
the key**. It does not establish that the key's holder did not: an operator
can rewrite entries and re-sign the result, and the chain recomputes, every
signature verifies, and nothing on disk records that it said something else an
hour ago. Earlier versions of this document described the ledger as evidence
"an auditor can check without trusting the process that produced it", which
overstated it — the auditor still had to trust whoever held the key.

A **witness** closes that with Certificate Transparency's mechanism: before
counter-signing, it verifies an RFC 6962 *consistency proof* — the entries I
already vouched for are still, unchanged and in the same order, a prefix of
these. A node that rewrote entry 3 cannot produce one; there is nothing to
forge, the proof either exists because history really is an extension or it does
not. The resulting property is that **a node can still lie, but not consistently
to two parties over time.**

[Open witnessing](#open-witnessing) covers the mechanism, the public anchor and
`--open-witness`; [Who watches the witness](#who-watches-the-witness) covers what
keeps the witness itself honest. What belongs here is the part that is about
this node's own trustworthiness.

A node whose own key was used to rewrite history still passes its *self*-checks
— chain intact, checkpoint valid — and `aura verify` reports that combination
for what it is:

```
  7 entries · chain intact · 1/1 checkpoint(s) valid · key 2b850090b4d4
  0/1 witness countersignature(s) verify

  NOT SOUND.
  → 1 of 1 witness countersignatures no longer match.
     Note: the chain and every checkpoint verify. That combination —
     internally perfect, externally contradicted — is what a rewrite by the
     holder of this node's own key looks like. Ask the witness directly.
```

And the limit that survives all of it: **countersignatures stored by a node are
stored by that node**, which can drop the inconvenient ones. "0 witnesses" is
not proof none were issued — the authoritative copy is the witness's own
published log. The tooling says "unwitnessed", never "unwitnessed, therefore
fine".

### Portable receipts

Proving something about one effect used to mean handing over the whole SQLite
file: every unrelated effect came with it, and the recipient needed a tool
that spoke the storage layout. In practice the evidence was never shared,
which makes "verifiable" theoretical.

```powershell
.\kernel\aura.exe receipt sha256:9f2a… --out invoice-99.json
.\kernel\aura.exe receipt --verify invoice-99.json      # anyone, anywhere
```

A receipt is one self-contained JSON document: the sealed entry, an inclusion
proof placing it in a tree of a stated size, the signed checkpoint over that
tree, any witness countersignatures, and the C5 attestations the entry cites.
`--verify` opens no database, contacts no node, and needs no key material
beyond what the document carries. An inclusion proof is ~log₂(n) sibling
hashes, so a receipt discloses the effect it is about and nothing whatsoever
about the ledger's other entries.

### Attestation of the inference itself ([C5](spec/c5-attestation.md))

C4 records *what acted and who authorized it*. C5 records **what argued for
it**: which model, which revision, which quantization, which sampling
parameters, which seed.

```json
{ "engine": "llama.cpp", "model": "Qwen/Qwen2.5-1.5B-Instruct-GGUF",
  "model_revision": "f1d2d2f9…", "quantization": "Q4_K_M",
  "params": { "temperature": 0.7, "seed": 42 },
  "prompt_sha256": "b221…", "energy": { "millijoules": 4120.5, "source": "nvml" } }
```

An Expertise attaches one to any envelope it emits (`ctx.emit(..., attest=...)` in
the Python SDK). The kernel content-addresses it, stores it once, and cites
its hash in the ledger entry of **every effect that output causally led to** —
so an entry answers "on what basis did this happen", and a silent model swap
changes hashes that are already sealed into an append-only chain.

**What this proves, stated plainly, because the overclaim is tempting:** an
attestation is an *assertion by the Expertise*, bound unforgeably to what it
caused and to when it was made. It is **not** proof the Expertise told the truth.
An Expertise that lies about its model produces an unalterable record of a lie.
What is guaranteed is that the claim cannot be edited afterwards, cannot be
detached from its consequences, and cannot be backdated. Closing the rest
needs hardware attestation (a TEE quote); the `tee` field is reserved for it
and is empty on every node today.

Two related safeties ship with it. Weight downloads resolve and **pin the
Hugging Face revision before fetching**, so `model_revision` names the bytes
actually retrieved rather than whatever `main` pointed at afterwards. And
pickle-based weight formats (`.bin`, `.pt`, `.ckpt`) are **refused** rather
than warned about — they execute arbitrary code on load, and the two formats
this runtime actually uses (GGUF, safetensors) are both pure data.

### Bill of materials

```powershell
.\kernel\aura.exe bom sess-8f3a --out inventory.json
#  CycloneDX 1.6 ML-BOM · 2 skill component(s), 1 model component(s)
```

Every AI-SBOM tool builds its inventory from a manifest or a lockfile — a
statement of what was *supposed* to run. `aura bom` builds it from the ledger:
what actually ran, cited by which effects, under which policy. A model that
was configured but never invoked does not appear; one swapped in at runtime
does. Output is CycloneDX 1.6 with `machine-learning-model` components, so it
drops into tooling that already exists — relevant to the EU AI Act's
record-keeping obligations, which apply to high-risk systems from 2 December 2027
(see [Security model](#security-model) for the Omnibus deferral). It inherits
C5's standing exactly: an accurate record of what was *claimed* and what it
caused.

The payload itself is never stored — only `payload_sha256` — so the ledger
stays small (~300–400 bytes/entry) and a payload carrying personal data does
not become permanently undeletable. `GET /v1/ledger` lists recent entries
(paginated, behind the token like everything else); `/healthz` includes a
one-line summary (entry count, checkpoint count, node public key) cheap enough
to compute on every probe.

### What is still not enforced

**A `format: source` Expertise is not contained.** By default it runs with the
privileges of whoever started the node, and `permissions` is a declaration the
registry shows you at install time. `--sandbox process` narrows that — a
scrubbed environment, a working-directory jail, no inherited handles, a
declared-egress check before launch — which stops accidental credential
inheritance and casual filesystem wandering, and stops hostile code not at all:
a determined process still reaches the network and the filesystem through
syscalls no portable Go runtime can intercept. `format: wasm` *is* genuinely
enforced, in a real WASI sandbox. A real boundary for source Expertises means a
microVM, which is declared and refused at startup rather than stubbed. See
[Expertise isolation](#expertise-isolation). Until then, a source Expertise you install is
code you are choosing to run.

**The motor-gate invariant.** Every edge that delivers into a `motor.*` Expertise
carries whatever gate the node's policy decided. The executor applies it when it
instantiates the session, not the tool that produced the graph, so it is
identically true for a hand-declared graph, planner output, an MCP-generated
graph, or a graph editor that does not exist yet — enforced in
[`kernel/internal/executor/session.go`](kernel/internal/executor/session.go) and
[`policy.go`](kernel/internal/executor/policy.go), and covered by tests including
an adversarial CI job that runs a real binary with default flags and checks it
refuses what it should.

---

## HTTP & WebSocket API

A node serves everything on one port (default 9080).

**Kernel — HTTP**

| Method & path | Purpose |
|---|---|
| `GET /` | The control plane UI. |
| `GET /healthz` | Node identity, mode, protocol/IR majors, admission usage. |
| `POST /v1/watch/tickets` | Mint a credential for one viewer of one live session: `{session, ttl_s}` → `{ticket, session, expires}`. Operator-only. |
| `GET /v1/watch?session=<id>` (WebSocket) | Attach to a live session as a read-only observer: everything the session delivers to its client, nothing else. A watcher that falls behind is disconnected, never waited for. See [An audience on a live session](#an-audience-on-a-live-session). |
| `GET /v1/stats` | What the node is doing now, as one JSON document: live sessions, the session load on each replica of each Expertise, dispatch queues, reported token usage, speculation, trace export, store and event-log health, delivery lineage, what deadlines did, and — on a node started with `--inference-url` — inference as the node observed it, by graph. Operator-only. |
| `POST /v1/inference/chat/completions` · `/completions` · `/embeddings` · `/rerank`, `GET /v1/inference/models` | OpenAI-compatible, forwarded to the node's engine. A request names the delivery it is for with `X-Aura-Session`, `X-Aura-Delivery`, `X-Aura-Node` and `X-Aura-Port`; the node then counts it against that graph, states its priority, and closes it at the engine when its chain is cancelled or its deadline passes. Open to a scoped Expertise token, which may speak only for deliveries sent under it. 404 with the reason on a node with no engine. See [Inference through the node](#inference-through-the-node). |
| `GET /v1/expertise` · `GET /v1/skills` | The live capability catalog. Two names for one route; so are `/v1/expertise/config` and `/v1/skills/config`, and `/ws/expertise` and `/ws/skill`. The older name is permanent. |
| `GET /v1/skills/config?id=<id>` | An Expertise's declared config schema plus its current effective values. |
| `PUT /v1/skills/config?id=<id>` | Set runtime config overrides; validated, persisted, pushed to the live Expertise. |
| `GET /v1/graphs` · `GET /v1/graphs/{id}` | List / fetch registered graphs. |
| `POST /v1/graphs` | Register a C2 IR document. |
| `GET /v1/graphs/{id}/revisions` | Every version of a graph ever registered, newest first, with the SHA-256 of each. Bodies omitted. |
| `GET /v1/graphs/{id}/revisions/{n}` | One version's IR. |
| `GET /v1/sessions` · `GET /v1/sessions/{id}` | List / summarize sessions. |
| `GET /v1/sessions/{id}/events` | A session's causal event log (with timestamps). |
| `POST /v1/projections` · `GET /v1/projections` | Connect / list projections. |
| `POST /v1/projections/{name}/promote` | Change an operation's mode. |
| `POST /v1/ingress` · `GET /v1/ingress` | Declare / list inbound webhook routes. |
| `DELETE /v1/ingress/{name}` | Revoke an inbound route. |
| `GET /v1/approvals` | Human-approval gates currently waiting, with the tool and arguments that raised them. |
| `POST /v1/approvals/{id}` | Answer one: `{"approve": true\|false}`. The field is required — an omitted decision is a `400`, never a guess. |
| `GET /v1/schemas` | Every schema reference this node can compile. |
| `GET /v1/schemas/{ref}` | One schema document (`/v1/schemas/std/text@1`). |
| `GET /v1/grammars/{ref}` | The GBNF decoding grammar for that schema, as `text/plain`. |
| `GET /v1/ledger?from_seq=&limit=` | Paginated effect-ledger entries ([C4](spec/c4-ledger.md)). |
| `GET /v1/ledger/verify` | Recompute the chain, the Merkle tree and every signature; `200` if sound, `409` if not. |
| `GET /v1/ledger/head` | Current position: entries sealed, chain head, Merkle head. |
| `GET /v1/ledger/statement?from_seq=` | What this node presents to a witness: signed head + consistency proof. |
| `POST /v1/ledger/witness` | This node acting as a witness for another. Returns a countersignature, or `409` with the reason it refused. |
| `GET /v1/ledger/witness/last-seen?node=` | How far this node has already vouched for another. |
| `POST /v1/ledger/witness/record` | Record a countersignature about this node's own ledger (re-verified before storing). |
| `GET /v1/sessions/{id}/bundle` | The session's audit bundle. |
| `GET /openenv/spec` · `POST /openenv/reset` · `POST /openenv/step` | OpenEnv environment surface — every registered graph is an environment. |
| `GET /openenv/state` · `GET /openenv/bundle?episode=` | Episode metadata, and the episode's audit bundle. |
| `GET /v1/ledger/receipt/{hash}` | The portable evidence document for one sealed effect. |
| `GET /v1/ledger/attestations/{hash}` | One C5 inference attestation, re-checked against its content address. |
| `POST /hooks/{name}` | Receive a webhook: HMAC-verified, opens its own session. |
| `GET /.well-known/agent-card.json` | The node's [A2A Agent Card](#standards-at-the-borders), signed. `404` while no Expertise is connected. `GET /.well-known/agent.json` is the same card at the path A2A used before 1.0. |
| `GET /.well-known/jwks.json` | The public half of the node's identity as a JSON Web Key Set: the key the card's signature names. |
| `POST /mcp` | MCP Streamable HTTP endpoint (JSON-RPC). |

**Kernel — WebSocket**

| Path | Purpose |
|---|---|
| `GET /ws/skill` | An Expertise connects here (first frame: a C3 `register` envelope). |
| `GET /v1/stream?graph=<id>[&session=<id>]` | A client opens a session against a graph. |

Clients may send a full C3 envelope, or the shorthand `{"text": "…"}` — handy for
`curl` or a browser without the SDK.

One frame is not data: a `config_update` carrying `schema: "aura/pins@1"` fixes
node outputs for the session (see [Pinned outputs](#pinned-outputs)). It is
accepted only before the first data envelope, and refused outright in
`published` mode.

```json
{ "v": "1", "id": "…", "node": "client", "kind": "config_update",
  "schema": "aura/pins@1",
  "payload": { "pins": { "eco": { "port": "text_out",
                                  "payload": { "text": "canned", "final": true } } } } }
```

**Registry — HTTP** (served by `aura registry serve`, default port 9091)

| Method & path | Purpose |
|---|---|
| `GET /r1/health` | Registry liveness. |
| `POST /r1/packages` | Publish a signed package. |
| `GET /r1/packages[?capability=<cap>]` | List / discover packages. |
| `GET /r1/packages/{org}/{cat}/{name}[/{version}]` | Package metadata. |
| `GET /r1/packages/{org}/{cat}/{name}/{version}/artifact` | Download the artifact. |

---

## Repository layout

```
README.md           The short front door: what it is, the 60-second start.
GUIDE.md            This document — the complete reference.
README-ES.md        Spanish front door.
GUIDE-ES.md         Spanish translation of this document.
CONTRIBUTING.md     Contributing to the kernel, SDK, and spec themselves
                    (to add a skill instead, copy expertise/echo/ — the minimal
                    worked example — or any other skill under expertise/).
LICENSE.md          Component-by-component license map, commercial licensing.
LICENSE-APACHE-2.0.txt   Full Apache-2.0 text (spec, SDK, docs).
LICENSE-AGPL-3.0.txt     Full AGPLv3 text (kernel, UI, first-party skills).
spec/               The five frozen contracts + JSON Schemas + conformance suite.
  c1-manifest.md      C1 — skill manifest.
  c2-graph-ir.md      C2 — the single graph IR.
  c3-channel.md       C3 — the channel protocol.
  c4-ledger.md        C4 — effect ledger, Merkle head, witnessing, receipts.
  c5-attestation.md   C5 — inference attestation, and what it does not prove.
  enums.yaml          Single source of truth for every enum C1-C5 use; generates
                      the Go/Python/TypeScript constants (scripts/gen_ssot.py).
  schemas/            Executable JSON Schemas for C1-C3 and the C5 attestation
                      (C4 has no wire schema to validate — see c4-ledger.md).
  conformance/        Black-box suite (runner.py) + reusable test vectors.
kernel/             The Go kernel — the single `aura` binary.
  cmd/aura/           CLI commands (up, chat, do, connect, publish, why, federate,
                      verify, guard, approve, …).
  internal/           identity · channel · registry · executor · store · gateway
                      · ledger (effect ledger C4 + Merkle tree, witnessing,
                      portable receipts, C5 attestations, ML-BOM) · projection · signing
                      · hub (registry) · mcpsrv (skills as MCP tools) · mcpcli
                      (MCP client: the servers someone else runs) · guard
                      (an agent's tool calls, put behind the checkpoint) ·
                      approvals (where a gate finds a human) · fed (federation)
                      · spec (generated constants) · config (the --config file
                      layer, see "Runtime skill config").
ui/                 Control plane frontend (React + Vite + TypeScript, i18n).
                      · graph/ (the canvas's C2 model: IR round-trip, layout,
                      the rules it checks early) · markdown/ (a small parser
                      and its renderer, for the contracts) · reference/
                      (generated — see scripts/gen_ui_reference.py) · hooks/
                      (useLiveGraphs: what the node is running) · test/ (the
                      graph model against spec/ conformance vectors).
sdk/python/         The `aura` SDK for writing skills (includes aura.llm.ChatBackend).
sdk/node/           @deepaxiom/aura — expose an app's functions as skills, or
                    drive a graph from TypeScript. Types generated from spec/schemas.
expertise/             Reference skills — worked examples carrying the `example/`
                    org, not a catalogue. One per shape: echo (the minimal
                    one), llm-chat, asr, tts, sentence-chunker, planner,
                    model-manager, model-fit, memory-context, postgres-cdc. See
                    expertise/README.md.
scripts/            release.ps1 (distributable zip), gen_ssot.py (spec/ → generated
                    constants), gen_ui_reference.py (GUIDE.md + spec/ + the
                    binary's usage → the control plane's reference),
                    check_links.py, adversarial.sh and
                    ledger_adversarial.py (CI: a real binary refuses what it should).
```

---

## Build & release

```powershell
# Rebuild the kernel after Go changes:
cd kernel; go build -o aura.exe ./cmd/aura

# Rebuild the UI, then re-embed by rebuilding the kernel:
cd ui; npm run build; cd ..\kernel; go build -o aura.exe ./cmd/aura

# Run the conformance suite against a running node:
pip install websockets jsonschema
python spec\conformance\runner.py --port 9080

# Package a distributable release (binary with UI embedded + SDK + skills + spec):
.\scripts\release.ps1 -Version 0.1.0
#   → release\aura-0.1.0-windows-amd64.zip  (~10 MB)  →  unzip, then .\aura\aura.exe up
```

---

## Milestone status

**This is pre-1.0.** See [ROADMAP.md](ROADMAP.md) for what is left and who it blocks, and [Milestone status](#milestone-status) for what is built and what
is not — the foundations, the connectivity work, streaming multi-channel voice,
node security and the effect ledger are all in, browser client included. The
eighteen milestones below run end-to-end; the conformance suite (67 checks,
`spec/conformance/`) covers C1-C3, not the milestones, and the effect ledger's
own guarantees are checked separately by an adversarial CI job (see [Security
model](#security-model)). A `go test` suite covers part of the kernel — see
[test coverage](#partial-test-coverage) below for which part — and CI blocks a
merge that breaks the build, the tests, the race detector, the formatting, the
embedded UI bundle, the conformance suite, the SSOT check, or a documentation
link.

"Tested" below means covered by automated tests in CI. "Hand-verified" means it
was exercised manually and works, but nothing stops a regression.

| Milestone | What it delivered | Verification |
|---|---|---|
| Single-binary kernel + SDK + distro | `aura up` → UI + local LLM chat, no external services | Tested |
| Spec + conformance | Contracts frozen — C1 v1.7, C2 v1.2, C3 v1.7, C4 v1.7, C5 v1.2; 67-check black-box suite | Tested |
| Streaming multi-channel voice | `voice` graph + browser client: partial transcripts, spoken replies, working barge-in | Kernel tested; client hand-verified |
| Connectivity without OpenAPI | Declarative connector pattern, TypeScript SDK, webhook ingress, traffic observation | Ingress + generator tested; connector pattern hand-verified (no first-party connector Expertise is bundled) |
| Model drivers + admission | ASR / TTS Expertises; `--memory-budget` | Admission + ASR/chunker tested; drivers hand-verified |
| Planner + `aura do` | Natural-language goal → plan → gated execution | Hand-verified |
| Explainability + replay | `aura why` (LLM-narrated), `aura replay` | Hand-verified |
| Legacy OpenAPI projection | `aura connect` → operations as Expertises, four safeties | Tested (`projection` 61%) |
| A robot's ROS 2 graph | `aura connect --ros` → topics, services and actions through rosbridge as Expertises: reads live, every effect gated, each message checked against its type before it is sent | Tested in CI against turtlesim on ROS 2 Jazzy, through the real binary (`rosbridge` 80.1%). No physical robot |
| Federable registry | `aura publish/add/run`, Ed25519 + trust-on-first-use | Tested (`signing` 90%, `hub` 81%) |
| Standard borders | MCP server, a signed A2A 1.0 Agent Card, OpenTelemetry export with GenAI inference spans | MCP tested in both protocol generations (`mcpsrv` 83.9%) and run against the official Go SDK in CI. The card is fetched, parsed and verified by the A2A reference SDK in CI; the A2A message protocol is not implemented. Spans are tested, and a real node's inference spans are checked against a collector the test controls; not sent to Jaeger or Tempo |
| Node federation | `aura federate`, resolution across nodes | Tested (`fed` 87%) |
| Negotiated transport, LAN/same-host (Phase 3) | One pooled connection per federated capability instead of one dial per envelope; cancel-by-envelope, not socket-close; measured route classification (`aura federate` prints it) | Tested — connection reuse, concurrent-relay demux, cancel-doesn't-affect-a-peer, self-heal after a drop |
| Effect ledger (C4) | Hash-chained, signed attestation of every effect; `aura verify`, `GET /v1/ledger[/verify]` | Tested (`ledger` 89%); tamper-detection proven by a CI job driving a real binary |
| Merkle head + portable receipts (C4 v1.2, Phase 4) | RFC 6962 tree over every entry, committed in each checkpoint; `aura receipt` exports one effect's evidence and `--verify` checks it with no database, node or network | Tested — inclusion proofs at every position for tree sizes 1-64, consistency proofs for every (m,n) pair to 48, and negative cases including an entry rewritten with a repaired hash |
| External witnessing (C4 v1.2, Phase 4) | `aura witness <peer>`: a third party verifies a consistency proof before counter-signing, so a rewritten history cannot be passed off to someone who already saw the old one. Every node is a witness | Tested — honest extension accepted, forked history refused, countersignature bound to its node, HTTP handshake between two nodes |
| Inference attestation (C5, Phase 4) | An Expertise declares engine/model/revision/quantization/sampling/seed; the kernel content-addresses it and cites it in every effect the output causally caused. Pinned HF revisions, pickle weight formats refused, energy reported with its source | Tested — end-to-end through the real executor path (delivered, denied, malformed, and no-inference cases), plus receipt round-trip |
| ML-BOM (Phase 4) | `aura bom` emits CycloneDX 1.6 from the ledger — models and Expertises that actually ran, not configured | Hand-verified |
| Typed ports enforced (Phase 5) | A GBNF grammar compiled from each port's declared schema, pushed to the Expertise at registration and served at `/v1/grammars/{ref}`. The validation half is written but **not wired** — a payload is not checked against its port's schema on the way past today, and `deadcode` is what surfaced that | Tested — the grammar suite runs a GBNF evaluator over generated grammars and asserts they accept every valid document and reject invalid ones, including the all-optional-properties case that permits `{,"b":1}` |
| Speculative graph execution (C2 v1.2, Phase 5) | `speculative: true` on an edge runs downstream work on partial output and discards it on divergence; **refused at wiring on any edge into a `motor` Expertise**, which makes the safety question a type-system answer rather than a heuristic | Tested — motor refusal, hit suppression, miss cancel-and-redeliver, schema-directed accumulation, policy opt-out |
| Deadlines, priority, context budget (C2 v1.2, Phase 5) | Absolute inheritable deadlines a hop may tighten but never extend; preemption priority; a per-graph context budget the executor enforces | Tested |
| Audit bundles (Phase 6) | `aura bundle` — trajectory, a standalone receipt per sealed effect, and the model configurations behind them, in one document that verifies offline. The four materials [arXiv 2607.22368](https://arxiv.org/abs/2607.22368) identifies as the difference between an auditable score and a number | Tested — edited, dropped and reordered steps all fail; truncation is declared, not hidden; verified end to end against a live node |
| OpenEnv border (Phase 6) | Every registered graph is a Hugging Face OpenEnv environment; the episode returns its audit bundle alongside the observation. Reward is always null, deliberately | Hand-verified end to end (reset → step → bundle → offline verify) against a live node |
| Expertise isolation (Phase 6) | `--sandbox process`: the environment becomes an allowlist instead of an inheritance, plus a cwd jail. `microvm` is declared and **refused at startup**, not stubbed | Tested — credential scrubbing, explicit passthrough, microvm refusal, wasm/format agreement |
| Open witnessing (Phase 6) | `--open-witness` lets nodes outside the trust domain anchor here, bounded by rate, capacity and retention | Hand-verified; bounds unit-covered |
| Routing by policy (Phase 5) | `routes:` in the node policy pins which package answers a capability, so "which model answered" is readable in the signed document an auditor already reads | Tested |
| Reversibility (`aura undo`, Phase 2) | Undo an effect via its declared `compensates` port — itself a gated, sealed effect; refused before a session is built if already undone, never delivered, or irreversible | Tested (adversarial: double-undo, no-compensation, denied-gate cases) |
| Session resume (Phase 2) | A session's dedup window, causal/in-flight indexes, pending gates and per-hop `Seq` counters are reconstructed from the causal event log on reconnect — whether the client dropped or the kernel process restarted, both take the same path | Tested (adversarial: pending gate survives, cancel still reaches an in-flight multi-hop chain, `Seq` continues rather than resetting) |
| Deterministic replay (Phase 2) | `aura replay` diffs the original and replayed sessions' sealed ledger entries, not just the client-visible transcript — closes the thesis's fourth property (Reproducible) | Tested (`ledger.Diff`, pure, 8 table-driven cases) |
| Concurrency: group commit, batched sessions, replica spread | Every envelope is still durably logged before it is acknowledged; what changed is that callers already waiting join one transaction. Session bookkeeping joined the same batch, and resolution now rotates across replicas of a package instead of always answering from the newest connection | Measured, not asserted: 200 concurrent sessions went from 344 msg/s at p50 489 ms to 1,908 at p50 63 ms, and 1,000 sessions (16 replicas) reach 4,215 msg/s at p50 65 ms. Throughput now rises with load instead of collapsing. Reproduce with `kernel/cmd/loadgen/` |
| Session fault isolation | A panic while routing fails that one session and is logged with its stack, instead of unwinding to the top of the goroutine and taking the node — every other session, connection and the ledger's in-memory chain state — with it | Tested — an Expertise that panics on delivery fails its own session, the error is reported rather than swallowed, and the node keeps starting and routing new sessions |
| Per-session dispatch, load-aware replicas | Each session routes on its own bounded queue, so a slow consumer stalls only itself; a client cancel bypasses the queue. New sessions go to the replica carrying the fewest live sessions, counted by the kernel | Tested, including the inline behaviour it replaces; race detector clean. No throughput figure — see [Many sessions at once](#many-sessions-at-once) |
| Trace context + live trace export (C3 v1.7) | A W3C `traceparent` rides every hop of the chain a client starts, carried by the kernel rather than echoed by Expertises. `--otlp` exports spans while the node runs: non-blocking, whole-session sampling, never payloads | Tested (`otel`), and trace propagation is in the conformance suite against a real binary. Not run against a production collector |
| Token usage as reported (C5 v1.2) | An attestation may carry the engine-reported `usage`; the kernel meters it (`aura_tokens_total`) and spans carry it. `GET /v1/stats` reports it with replica load and queue pressure | Tested |
| Streaming economy in the Python SDK | Delta coalescing (first token never delayed), block-wise history compaction that keeps the prompt prefix stable, serialised local generation, one shared inference server for every first-party Expertise, a capability-constrained planner grammar | Tested against fakes. **Not** verified against llama.cpp or a real inference server, which CI does not install |
| The name: Expertise | What earlier releases called a skill. Every old identifier is still served — `skill.yaml`, `/ws/skill`, `/v1/skills`, `Skill` — beside the new one | Tested both ways, including an artifact published under the new name carrying the old manifest file |
| QUIC / WebTransport transport (C3 QoS, made real) | The three QoS classes become three transport primitives: `realtime` a QUIC datagram (or its own stream when oversized), `reliable` one ordered stream, `bulk` a stream per transfer. Served on the same port number as TCP; a peer that cannot reach UDP keeps the WebSocket path | Tested against a real QUIC client, not mocked — FIFO on the reliable lane, a realtime frame arriving as an actual datagram, oversized-frame fallback, `bulk` not delaying a terminal envelope, a producer that never blocks, and an Expertise registering over WebTransport into the real gateway (`wtsrv` 78.5%) |
| Wasm Expertises, real sandbox (Phase 3) | `format: wasm` on wazero — `filesystem` (WASI preopen) and `egress_http` (custom `env.http_fetch` host import, exact-hostname allowlist) both enforced, not printed declarations; hosted in-process, never a separate OS process | Tested against real compiled `GOOS=wasip1` guests, not mocked (`wasmrt` + `gateway` end-to-end; concurrency-tested permission scoping) |
| Postgres CDC (Phase 3) | `expertise/postgres-cdc` — logical replication (`test_decoding`, no extension install) becomes `std/db-change@1` causal events, one per row change | Tested against a real Docker `postgres:16`, not mocked — INSERT/UPDATE/DELETE, NULL round-trip, table filter |
| MCP client + streaming border | `internal/mcpcli` — an MCP client over stdio and Streamable HTTP that speaks 2026-07-28 to a server that has it and the handshake revisions to one that does not; and `tools/call` on the server side answers an event stream, so an Expertise's output reaches an agent as it is produced | Tested — stdio against a real subprocess (concurrent demux, cancellation, server exit, a server that dies of the first question), which generation a server belongs to however it refuses the question, header mirroring, SSE unwrapping, pagination, and the streaming border end to end (`mcpcli` 88.2%, `mcpsrv` 83.9%, `mcpwire` 100.0%). Both borders are also run against the official Go SDK in CI |
| Answerable gates | A human-approval gate raised by a programmatic client is parked in a node-level queue and answered from the UI, `aura approve`, or `POST /v1/approvals/{id}`; unanswered, it denies itself | Tested — approve, deny, expiry-denies-rather-than-hangs, double-resolve, and the no-queue fallback that still refuses (`approvals` 100%) |
| `aura guard` (MCP tools behind the checkpoint) | The MCP servers an agent already uses are registered as Expertises — `motor` unless the operator opts into trusting `readOnlyHint` — so every tool call passes policy, gate and ledger without guard implementing any of them | Tested end to end against a real gateway and executor: the upstream server is **not** called before approval, **is** after one, a denial never reaches it, untrusted annotations still gate, and a cancelled chain ends the call on the upstream server (`guard` 83.6%). A server that asks for OAuth: the login, the token on every request, its renewal, and each way the flow refuses to be fooled, against an authorization server written for the tests (`mcpauth` 88.0%) — and in CI behind the official Go SDK's bearer-token middleware. No real identity provider has been tried |
| Event-log fsync on the delivery path | `AppendEvent` is one transaction per envelope on the hot path; SQLite's default `synchronous=FULL` made every streamed token pay an fsync. Now `NORMAL` (overridable with `AURA_SQLITE_SYNCHRONOUS`) | Measured, not asserted: 82 → 1,584 envelope round-trips/sec through the real gateway and executor, p50 12.0 ms → 0.42 ms on one developer machine. The change also exposed a latent boundary bug in the ingress dedup window, fixed with it |

### What "streaming and persistent" does and doesn't mean yet

Both words are true of some of the stack and not of the rest. Where the line
falls:

**Holds up today:**
- Every session keeps a durable, append-only causal event log in embedded
  SQLite — history survives a restart, and `aura why` / `aura replay` read it
  back. This is audit persistence: the record of what happened survives, the
  live session does not.
- The wire primitive is a typed, causal, back-pressured stream (C3), not a
  request/response call — text/audio/events all flow as the same envelope
  kind, ordered and idempotent.
- **Connections are kept honest.** Both long-lived sockets (`/ws/skill`,
  `/v1/stream`) ping every 20s and drop a peer after 60s of silence, so a
  half-dead TCP connection — a slept laptop, a dropped wifi, a SIGKILLed
  process — releases its session, its admission reservation and its registry
  entry instead of leaking them for the life of the node.
- **Per-edge QoS is enforced, not just declared.** A `reliable` edge blocks its
  producer until the receiver catches up; a `realtime` edge never blocks and
  discards the *oldest* frame instead, because in a live stream the stale frame
  is the worthless one. Terminal envelopes (`done`, `error`, an approval
  request) always travel reliably whatever the edge says. On a `realtime` edge
  the event log keeps the envelope and its causal links but replaces the
  payload with a description of it — a minute of speech is megabytes of base64
  and a permanent recording of someone talking, and neither `aura why` nor
  `aura replay` needs the samples to do their job.
- **Session resume.** Reconnecting a client with the same session id
  reconstructs the dedup window, causal/in-flight indexes, pending gates and
  per-hop `Seq` counters from the causal event log — whether the client
  dropped or the kernel process restarted, both take the same path. See
  [Milestone status](#milestone-status).

**Not yet true:**
- **`bulk` QoS is still undefined.** `reliable` and `realtime` are specified
  and enforced (see above); `bulk` is a name in the enum with no behaviour
  behind it, and is treated as `reliable` so nothing is silently lost against
  an unspecified rule.
- **One driver per session, one machine per node.** A session has one client
  that can send into it; any number of read-only watchers may observe it (see
  [An audience on a live session](#an-audience-on-a-live-session)). A node
  that dies is replaced by a standby on the same host; a *machine* that dies
  takes the data directory with it, and nothing ships the log elsewhere yet.
- <a id="partial-test-coverage"></a>**Partial test coverage, concentrated in
  the core.** Measured by `go test ./... -cover`, in one run on Linux:

  | Package | Coverage | | Package | Coverage |
  |---|---|---|---|---|
  | `config` | 100.0% | | `guard` | 83.6% |
  | `mcpwire` | 100.0% | | `seglog` | 82.8% |
  | `otel` | 93.5% | | `hub` | 81.2% |
  | `infer` | 92.3% | | `rosbridge` | 80.1% |
  | `approvals` | 91.3% | | `identity` | 78.3% |
  | `signing` | 90.4% | | `wtsrv` | 78.1% |
  | `approver` | 90.0% | | `lease` | 76.6% |
  | `sandbox` | 89.7% | | `channel` | 76.5% |
  | `mcpcli` | 88.2% | | `ledger` | 76.4% |
  | `mcpauth` | 88.0% | | `registry` | 70.6% |
  | `executor` | 87.8% | | `gateway` | 66.3% |
  | `a2a` | 86.8% | | `grammar` | 52.3% |
  | `fed` | 86.4% | | `store` | 50.6% |
  | `wasmrt` | 86.3% | | `projection` | 46.3% |
  | `broker` | 85.9% | | `cmd/aura` | 20.5% |
  | `mcpsrv` | 83.9% | | `demo` | 18.6% |

  `internal/` overall is at **65.2%** and the whole module at **55.2%**. Three
  packages hold both figures down, each for its own reason. `cmd/aura` is the
  CLI — about 9,000 lines at 20.5% — exercised by running real nodes end to
  end rather than by unit tests; `aura verify`'s core logic is the exception,
  tested directly (see [Security model](#security-model)). `demo` is the code
  behind `aura demo`, which CI runs whole and headless rather than piece by
  piece. And three packages have no tests at all: `cmd/loadgen`, a load
  generator; `internal/spec`, which is generated constants; and
  `internal/rosbridge/rosfake`, the stand-in bridge other tests run against.

  These are re-measured rather than carried forward, because this table has
  drifted before and the drift always ran the same direction: a package grew,
  its tests did not, and the old number kept being quoted. Two still sit lower
  than a reader might expect. `gateway` (66.3%) and `store` (50.6%) both carry
  large accessor surfaces whose error paths are untested — the guarantees they
  implement are covered thoroughly, the plumbing around them is not.
  `projection` (46.3%) fell from 58.6% when the ROS host was added: that code
  is exercised by the end-to-end tests in `gateway`, which drive it through a
  real node, and Go counts what a test covers only in the test's own package.
  `cmd/aura`
  is the honest outlier and always has been: it is argument parsing and output
  formatting over logic that is tested where it lives.

  The UI's tests cover the layers where a mistake reaches the kernel or misreads
  a contract: the graph model against the same C2 conformance vectors the kernel
  uses, every editing operation that can change what gets registered, the fold
  that turns envelopes into a conversation, and the Markdown parser that renders
  these specs. One of them earns its keep differently — a suite that walks every
  `t("…")` in the source and fails when a key is missing from either language,
  written after that exact mistake shipped twice and rendered a translation key
  at the user in the middle of a panel.

  Its components and audio paths have none, and that split is deliberate:
  anything that can produce IR the kernel would reject is pure and tested, while
  pointer arithmetic and CSS are verified by driving a real node and looking at
  it. Both SDKs now cover credential resolution, which is the thing in them that
  had none and shipped broken.

  The conformance suite exercises the kernel end to end over the wire, and four
  jobs drive a real binary rather than a package: the ledger's tamper-detection
  guarantee against a database edited behind its back, the adversarial job that
  checks a default node refuses what it should, the container coming up healthy
  on an empty volume and draining on SIGTERM, and a node started **with its auth
  on**.

  That last one is worth its own sentence. Every other integration lane starts
  its node with `--no-auth` — the right call for a test, since it removes a
  variable, and also the reason three credential bugs shipped: the Python SDK
  had no token support at all, the Sessions view called `fetch()` with no
  header, and the planner's catalogue read did the same, which broke `aura do`
  against any correctly configured node. The authenticated path was the one path
  nothing took. Treat this as pre-production.

---

## Designed, not yet built

Honest scope. All of these rest on the same frozen contracts — none of them
changes C1, C2, C3, C4 or C5 — but are not yet implemented. Expertise sandboxing
is the one that keeps this from being safe outside a trusted network:

- ~~**Node authentication and a loopback default**~~ — **done.** A node binds
  loopback, generates a bearer token, checks the WebSocket origin and can
  terminate TLS; a node policy decides what may act on the world and a graph
  cannot waive it. See [Security model](#security-model) and
  [Milestone status](#milestone-status).
- **A microVM sandbox for `format: source` Expertises** — the largest remaining
  security gap, now narrowed rather than open. `--sandbox process` makes the
  environment an allowlist instead of an inheritance and jails the working
  directory, which closes accidental credential leakage; `format: wasm` is
  genuinely enforced. Neither contains hostile code. A real boundary means a
  microVM (Firecracker, Cloud Hypervisor, Kata) or gVisor, which needs Linux
  with KVM — the backend is declared and **refused at startup** rather than
  stubbed, because a silent downgrade would be worse than an absence. See
  [Expertise isolation](#expertise-isolation).
- **What `site` and `published` mode are supposed to do** — automatic node
  identity, encrypted inter-node channels and permissions evaluated at runtime.
  Today the mode string changes two behaviours in `published` — an omitted gate
  on a `motor.*` edge is refused rather than repaired, and a graph-level waiver
  is never honoured — while `site` still behaves exactly like `local`. The table
  in [Security model](#security-model) says so.
- **Hardware attestation (TEE)** — the gap that keeps a C5 attestation an
  *assertion* rather than proof. A quote from Intel TDX, AMD SEV-SNP or
  NVIDIA Confidential Computing, binding a measurement of the process that
  actually ran the model, would close it. The record already has a `tee`
  field, so landing it is additive; what is missing is the integration and
  the hardware to test it on. Until then the documentation says "asserted",
  never "proven" — see [Security model](#security-model).
- **Embedded library (`libaura`)** — the same channel client as a linkable
  C/Rust library with Kotlin/Swift/JS bindings, so a TV/mobile/watch app captures
  and plays streams and runs light logic without a full node. A packaging effort;
  the protocol is already the contract.
- **Peripheral protocol** — a minimal MQTT/BLE bridge that projects sensors and
  controls (which run no logic) as graph ports — structurally identical to the
  OpenAPI projection host.
- **More borders** — importing external MCP servers as Expertises, the full A2A
  message protocol, and AG-UI toward frontends.
- **Managed cloud** — a hosted, multi-tenant deployment. Deliberately last: the
  cloud is just another node, and the open runtime must be complete first.

---

## License & governance

**Deep Axiom is the umbrella brand; AURA names the kernel architecture** — the
contracts and execution model that `kernel/` implements. The two are licensed
differently on purpose, in full in [`LICENSE.md`](LICENSE.md):

- **Apache-2.0** for `spec/`, `sdk/`, `scripts/`,
  and this documentation — neutral and open forever. Anyone can build a
  conformant kernel, SDK, or Expertise against the standard with zero friction and
  zero obligation; the ecosystem has to stay safe for commercial Expertise authors
  for the marketplace to mean anything.
- **AGPLv3, or a commercial license,** for `kernel/`, `ui/`, and the first-party
  `expertise/` — the product itself. Self-hosting, modifying, and auditing are
  unrestricted; offering a modified copy as a network service requires either
  publishing your modifications (AGPLv3) or a commercial agreement. Nonprofits
  and foundations can request the commercial license at no cost or a reduced
  rate — see [`LICENSE.md`](LICENSE.md) for how.

Because the registry is federable and the contracts are conformance-tested, no
single steward can capture the *standard* — forking the spec and SDKs is always
trivial. The kernel's copyleft exists for the narrower, different problem of a
cloud provider hosting the product itself without ever contributing back.

*Everything described in this README has been run; nothing here is a plan
dressed as a feature — what is only designed lives in its own section. It is
pre-1.0: `cmd/aura` is thinly covered by unit tests (exercised instead by
running real nodes), the UI is tested at its model layer but not its
components, and the integration catalog is small. [Milestone
status](#milestone-status) is the accurate summary; if it and this document
ever disagree, Milestone status is right.*

---

## References

What the claims in this guide rest on. Several of these describe the same
problem this runtime does and solve it differently; those are the most useful
ones to read, because they are the ones that show where a design decision here
was a choice rather than the only option.

**The threat this is a response to**

1. Kumar et al., *Model Context Protocol Threat Modeling and Analyzing Vulnerabilities to Prompt Injection with Tool Poisoning* — [arXiv:2603.22489](https://arxiv.org/abs/2603.22489). STRIDE/DREAD across MCP's six components; tool metadata is the primary client-side attack surface, and most clients validate it insufficiently. This is why `aura guard` types an unannotated tool as `motor` and refuses to believe `readOnlyHint` without an operator saying so.
2. *Parasites in the Toolchain: A Large-Scale Analysis of Attacks on the MCP Ecosystem* — [arXiv:2509.06572](https://arxiv.org/abs/2509.06572).
3. Cai et al., *Are You Getting What You Pay For? Auditing Model Substitution in LLM APIs* — [arXiv:2504.04715](https://arxiv.org/abs/2504.04715). Silent model substitution measured in deployed APIs — the concrete failure C5's attestation binding makes detectable.

**Evidence, transparency logs and witnessing**

4. Syta et al., *Keeping Authorities "Honest or Bust" with Decentralized Witness Cosigning* — [arXiv:1503.08768](https://arxiv.org/abs/1503.08768). The origin of the argument the witness protocol rests on: an authority that can be caught equivocating does not have to be trusted.
5. *Right to History: A Sovereignty Kernel for Verifiable AI Agent Execution* — [arXiv:2602.20214](https://arxiv.org/abs/2602.20214). RFC 6962 logs and capability boundaries in a Rust kernel — the closest architectural neighbour to this one.
6. *Notarized Agents: Receiver-Attested Confidential Receipts for AI Agent Actions* — [arXiv:2606.04193](https://arxiv.org/abs/2606.04193). Receiver-side signing plus witness-cosigned logs; a genuinely different cut at the same evidence problem, and worth comparing against the C4 receipt.
7. *Context Lineage Assurance for Non-Human Identities in Critical Multi-Agent Systems* — [arXiv:2509.18415](https://arxiv.org/abs/2509.18415).

**Human oversight**

8. *Oversight Has a Capacity: Calibrating Agent Guards to a Subjective, Fatiguing Human* — [arXiv:2606.08919](https://arxiv.org/abs/2606.08919). The strongest available argument against over-gating, and the reason node policy decides what is gated rather than the graph: a gate that fires on everything is a gate that gets rubber-stamped.

**Credentials and confidential computing**

9. *When Agents Handle Secrets: A Survey of Confidential Computing for Agentic AI* — [arXiv:2605.03213](https://arxiv.org/abs/2605.03213).
10. *CapSeal: Capability-Sealed Secret Mediation for Secure Agent Execution* — [arXiv:2604.16762](https://arxiv.org/abs/2604.16762). Independent convergence on the credential-broker shape.
11. *Confidential LLM Inference: Performance and Cost Across CPU and GPU TEEs* — [arXiv:2509.18886](https://arxiv.org/abs/2509.18886). Where the 4–8% H100 figure comes from, and why TEE-backed inference stopped being theoretical.

**Evaluation and the audit bundle**

12. *Do Agent Benchmarks Measure Capability? Protocol Validity in the Age of Agentic AI* — [arXiv:2607.22368](https://arxiv.org/abs/2607.22368). The four-part retained-materials shape `aura bundle` implements.

**Storage**

13. Chursin, Kokoris-Kogias, Orlov, Sonnino, Zablotchi, *Tidehunter: Large-Value Storage With Minimal Data Relocation* — [arXiv:2602.01873](https://arxiv.org/abs/2602.01873). Treat the log as permanent storage rather than a recovery buffer, and compaction stops existing because nothing is relocated. The shape `internal/seglog` follows.
14. Silvestre et al., *Failure Transparency in Stateful Dataflow Systems* — [arXiv:2407.06738](https://arxiv.org/abs/2407.06738). The correctness property session resume is an instance of.

**Standards and regulation, non-arXiv and load-bearing**

- [RFC 6962](https://www.rfc-editor.org/rfc/rfc6962) — Certificate Transparency. The Merkle construction, inclusion and consistency proofs C4 v1.2 uses verbatim.
- [RFC 8032](https://www.rfc-editor.org/rfc/rfc8032) — Ed25519. Every signature in this system.
- [RFC 8446](https://www.rfc-editor.org/rfc/rfc8446), [RFC 9000](https://www.rfc-editor.org/rfc/rfc9000) — TLS 1.3 and QUIC, under WebTransport.
- [Regulation (EU) 2024/1689](https://artificialintelligenceact.eu/) — the EU AI Act. Articles 12 and 14 in particular; see [Security model](#security-model).
- [Regulation (EU) 2026/1744](https://eur-lex.europa.eu/eli/reg/2026/1744/oj) — the Digital Omnibus on AI (in force 27 July 2026). Deferred the high-risk regime to 2 December 2027 (Annex III) and 2 August 2028 (Annex I); the substance of Articles 12 and 14 is unchanged.
- [draft-sharif-agent-audit-trail](https://datatracker.ietf.org/doc/draft-sharif-agent-audit-trail/) — an individual Internet-Draft, not endorsed by the IETF, defining a JSON agent audit record. Our [signed-approval draft](spec/proposals/draft-signed-human-approval.md) is designed to fit inside its `human_override` member.
- ISO/IEC 42001 (AI management systems, clause 9.2 internal audit); prEN 18229-1 and ISO/IEC DIS 24970, both still drafts.

---

## Reference

The shape of [Audit bundles](#audit-bundles) — and the reason this runtime
emits one at all — comes from:

> **Do Agent Benchmarks Measure Capability? Protocol Validity in the Age of
> Agentic AI** · [arXiv:2607.22368](https://arxiv.org/abs/2607.22368) (2026)
>
> Examined published agent traces and found 67% contained *protocol
> exposures* — paths by which a score could be earned without the measured
> capability. Concludes that reports should ship the evidence needed to
> interpret them, and names the four materials a runtime must emit: complete
> trajectory logs, artifact provenance with hashes, replayable model
> configuration, and comparison baselines.

`aura bundle` emits those four. The correspondence was found after the fact —
the causal log, the effect ledger and the inference attestation were each
built for unrelated reasons — which is why the bundle is an assembly of
existing parts rather than a new mechanism.
