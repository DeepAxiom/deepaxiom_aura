# Contributing to AURA

AURA is the kernel, the SDKs, and five frozen contracts (`spec/`) that
everything else in this repo — the Expertises, the control-plane UI — is built
on top of. This doc covers contributing to *that core*: the Go kernel, the
SDKs, and the spec itself.

**Want to add a device integration or a new capability instead?** You need
none of this. Writing an Expertise requires no changes to the core at all: copy
[`expertise/echo/`](expertise/echo/) — the minimal worked example, no model and no
credentials — or an Expertise wrapping a real external system like
[`expertise/postgres-cdc/`](expertise/postgres-cdc/), and read
[Writing an Expertise](GUIDE.md#writing-an-expertise-the-sdk). Most people who want to
build something on AURA want that, not this guide.

**This is pre-1.0.** The version is in [`spec/VERSION`](spec/VERSION) and
what each release changed is in [CHANGELOG.md](CHANGELOG.md). AURA is being
built to be the operating system for autonomous robots, and no physical robot
has been driven by this code yet: [ROADMAP.md](ROADMAP.md) is the distance
between those two sentences, ordered by what a robot needs first, and
[Milestone status](GUIDE.md#milestone-status) is what landed and what was
deferred. The roadmap is also the best place to look for something to work on.

**Found a security issue?** Don't open a public issue for it — see
[`SECURITY.md`](SECURITY.md) for how to report it privately.

## Where things live

| Area | Language | License | Touch it for |
|---|---|---|---|
| `kernel/` | Go | AGPLv3 or commercial | Executor, routing, gateway, projections, registry, federation |
| `media/` | Go | AGPLv3 or commercial | `aura-media`: the media subsystem — queue, ffmpeg pipeline, HLS packaging, object store. Its own module and its own version line, and it runs beside a node rather than inside one |
| `sdk/python/` | Python | Apache-2.0 | The `aura` package every Expertise imports |
| `sdk/node/` | TypeScript | Apache-2.0 | `@deepaxiom/aura` — types are generated from `spec/schemas`, never hand-edited |
| `spec/` | Markdown + JSON Schema | Apache-2.0 | C1 (manifest), C2 (graph IR), C3 (channel protocol), C4 (effect ledger and policy), C5 (inference attestation) |
| `ui/` | TypeScript/React | AGPLv3 or commercial | Control-plane frontend |
| `expertise/` | Python | AGPLv3 or commercial | First-party Expertises (echo, llm-chat, asr, tts, sentence-chunker, planner, model-manager, model-fit, memory-context, imaging-read, postgres-cdc) |

See [`LICENSE.md`](LICENSE.md) for the exact, authoritative map before
opening a PR — what license your change falls under depends on which
directory it's in.

## The spec is frozen — read this before touching `spec/`

The five contracts — `spec/c1-manifest.md`, `c2-graph-ir.md`,
`c3-channel.md`, `c4-ledger.md` and `c5-attestation.md` — are each marked
**FROZEN** at protocol major 1. The version line at the top of each file is
authoritative, which is why no minor version is repeated here. Frozen is not a
suggestion:

- Changes within the current major must be **additive only** — new
  optional fields, new enum values, never removing or repurposing an
  existing one.
- A breaking change requires a **new protocol major**, proposed as an RFC
  (open an issue describing the change, the reason the existing contract
  can't express it, and the migration story) before any code lands.
- If you're adding a capability that fits within the existing contracts —
  which is almost always true, see the Expertise-authoring guide above — you
  don't need to touch `spec/` at all.

## Building and testing

```powershell
# kernel
cd kernel
go build -o aura.exe ./cmd/aura
go vet ./...
gofmt -l .          # should print nothing; gofmt -w . to fix
go test ./... -cover

# spec conformance suite (black-box, protocol-level; needs a running node)
python spec/conformance/runner.py

# documentation links (the docs once described a deleted directory)
python scripts/check_links.py

# Python SDK
cd sdk\python; python -m unittest discover -p "test_*.py"

# a first-party Expertise, against a running node
$env:PYTHONPATH = "sdk\python\src"
cd expertise\llm-chat; pip install -r requirements.txt; python main.py

# generated constants and the UI reference (run after touching spec/ or the
# command tables in GUIDE.md)
python scripts/gen_ssot.py
python scripts/gen_ui_reference.py

# every place the version is written agrees with spec/VERSION
python scripts/check_version.py

# control-plane UI
cd ui
npm install
npm run build        # emits into kernel/internal/gateway/ui/dist — rebuild
                      # the kernel after, so the embedded UI matches
```

A kernel change that touches routing, gating, or the channel protocol
should pass the conformance suite before a PR — that suite exists
specifically so behavior changes are visible as diffs against real
vectors, not just "it worked when I tried it."

## Before opening a PR

CI ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)) runs all of the
above and blocks the merge if any of it fails, so it is cheaper to run them
locally first.

- `go vet ./...`, `gofmt -l .` and `go test ./...` clean for any Go change.
- If you changed `ui/`, rebuild it and commit the regenerated
  `kernel/internal/gateway/ui/dist/` output alongside your source change —
  the kernel embeds that directory at build time, so a source-only PR
  leaves the running binary out of sync with what you wrote.
- Prefer a mock or a reproducible local test over "trust me, it works" —
  the first-party Expertises hold themselves to that standard (see
  [`expertise/postgres-cdc/`](expertise/postgres-cdc/), whose replication parser is
  tested as a pure function and whose end-to-end path is tested against a
  real Docker `postgres:16`, not mocked); PRs to the core should too.
- Keep commits scoped — one behavioral change per PR is easier to review
  and easier to revert if something's wrong.

## Licensing

By contributing, you agree your change is licensed under the terms of the
file it lands in (Apache-2.0 for `spec/`/`sdk/`, AGPLv3 for
`kernel/`/`ui/`/`expertise/` unless you've arranged commercial terms) — see
[`LICENSE.md`](LICENSE.md) for the full, current map.
