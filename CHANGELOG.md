# Changelog

What each release of the kernel changed, written for someone deciding whether
to upgrade. Each entry says what was measured or run and, as plainly, what was
not.

The five contracts in [`spec/`](spec/) are frozen and change additively only. A
contract change is named here with the contract's own version. The media
subsystem has its own version line (`media/VERSION`, tags `media/v*`) and is
mentioned only where a change touches both.

## [Unreleased]

On `main`, in no tagged release yet.

### Before you upgrade

- **A `2026-07-28` client that hangs up cancels its call.** On that revision of
  MCP, closing the connection is how a call is cancelled, and the node now
  treats it as that: the chain is cancelled and whatever is working on it is
  asked to stop. A client on an older revision is unaffected.
- **`aura guard` asks a server one question before the handshake.** A server
  that answers `server/discover` is spoken to in MCP 2026-07-28. One that does
  not gets `initialize` as before. What an older server sees that it did not
  see before is one request it does not know, ahead of its handshake; a stdio
  server that exits on that, or says nothing for five seconds, is started again
  and given the handshake first.
- **A `401` from a server behind `aura guard` is always reported as a `401`.**
  A server that refuses credentials and puts a JSON-RPC error in the body used
  to be read as a legacy server answering in protocol, and was sent a handshake
  it refused again. It is now reported once, as the refusal it is, with the
  challenge it carried. The log line for such a server changed with it: `guard:
  upstream wants authorization` where it used to say `upstream unreachable`.

### Added

- **Both generations of MCP, on both borders.** MCP 2026-07-28 has no handshake
  and no session: every request names its revision and its caller, in the body
  and again in HTTP headers. The node's `/mcp` serves a client that speaks it —
  `server/discover`, results marked `resultType`, a request whose headers and
  body disagree refused with the revision's own error — and still serves a
  client that opens with `initialize`, in 2025-11-25, 2025-06-18 or 2025-03-26,
  on the same endpoint. `aura guard` does the same in the other direction: it
  asks each server which it has, speaks 2026-07-28 to one that answers, mirrors
  arguments marked `x-mcp-header` into headers, and hands the rest their
  handshake and session. Its log says which a server turned out to be.
- **Cancelling reaches the server behind a tool.** A cancelled chain now ends
  the upstream call `aura guard` made for it: by closing the connection, by
  `notifications/cancelled`, or both, as that server's transport and revision
  use. Before, the kernel dropped the abandoned answer and the server kept
  working.
- **`aura guard login`, for servers that ask for OAuth.** An MCP server may
  answer `401` and expect a token from its authorization server. `aura guard
  login --config <file>` does what the MCP 2026-07-28 authorization
  specification asks of a client — finds the authorization server from the
  server's protected resource metadata, gets a client id (one you configured, a
  client metadata document, or dynamic registration), and runs the
  authorization code flow with PKCE in your browser — and keeps the grant in
  the data directory. `aura guard` then presents the token on every request to
  that server, renews it before it expires and when the server refuses it, and
  says in its log when only a person can fix it. `aura guard logout` forgets
  the grant. An entry may carry an `oauth` object (`clientId`, `callbackPort`,
  `scopes`, `authServerMetadataUrl`, `clientMetadataUrl`); a client secret is
  read from `MCP_CLIENT_SECRET`, never from the file.
- **A check against the official SDK.** `scripts/mcp_interop_check.py` puts
  servers and a client built on the official Go SDK on both sides of a real
  node, and CI runs it. The login above is part of it: the protected server's
  refusal and metadata come from that SDK's bearer-token middleware.
- **A robot's ROS 2 graph, through rosbridge.** `aura connect --ros
  ws://robot:9090` reads the graph and projects it the way `--openapi` projects
  an API. Each typed topic becomes a live `sensorial.ros.<robot>.read.*`
  Expertise. A topic that some other node subscribes to can also be published
  to (`motor.ros.<robot>.publish.*`), and every service and action becomes a
  `motor` effect (`call.*`, `goal.*`). Every effect starts disabled and is
  promoted one at a time. Each message is checked against its type, read from
  the robot, before it is sent, because rosbridge drops a malformed message
  without a word and wraps an integer that does not fit. A goal streams its
  feedback, is `ok` only if it succeeded, and is cancelled on the robot when
  its chain is cancelled. The bridge's own names and every node's parameter and
  logging plumbing are left out unless `--only` names them. Action types are
  given with `--action /name=pkg/action/Type`, because asking rosapi for them
  crashes rosapi on ROS 2 Jazzy; `--ask-action-types` asks anyway. Connecting
  again keeps the modes you set.
- **A robot in CI.** The `ros` job builds ROS 2 Jazzy with rosbridge and
  turtlesim (`scripts/ros_bridge/`), runs the client's live tests against it,
  and drives the real binary through `scripts/ros_bridge_check.py`: gated and
  denied velocities, a malformed message, a service, a goal to its end and one
  cancelled halfway, then the ledger and `aura verify`.

### Changed

- `/mcp` refuses a request whose `Origin` the node does not allow, with `403`.
  A request with no `Origin` — anything that is not a browser — is unaffected.
- `/mcp` answers malformed JSON with `400`, and a method other than `POST` with
  an `Allow` header beside its `405`.
- `tools/list` is in the same order every time.
- `aura guard` does not follow a redirect on a request that carries an OAuth
  token: the token was issued for one address. A request without one is
  redirected as before.
- The coverage table in the guide was re-measured in one run; most of its
  figures had drifted.

### Not done, and not verified

- A gate still holds an MCP request open until a person answers. It is not
  returned as an `input_required` result, and a tool behind `aura guard` that
  returns one — an elicitation, a sampling request — fails with an error that
  says so.
- **No real identity provider has been tried with `aura guard login`.** The
  authorization server in every test, and in CI, is a stand-in written for the
  purpose: it enforces PKCE, the registered redirect address and the resource,
  and approves with nobody there. The protected server in CI is the official
  SDK's. Nothing here has met a hosted MCP server or any authorization server
  product.
- Of the OAuth flow itself: a client authenticates with a shared secret or not
  at all (no `private_key_jwt`); only Bearer tokens (no DPoP); a token is not
  revoked on logout; the specification's authorization extensions are not
  implemented; more scope is asked for at the next login, not in the middle of
  a call. Tokens are kept in a `0600` file in the data directory, not in the
  operating system's keychain, and are not part of `aura backup`.
- A server `aura guard` could not connect to when it started — one nobody had
  logged in to yet, for instance — is not dialled again. Start guard again.
- The node's own `/mcp` is not an OAuth protected resource: access to it is the
  node's bearer token, as before.
- A legacy client's `notifications/cancelled` is accepted and ignored.
- The other side of every check is the official Go SDK, v1.9.1. No other
  implementation, and no hosted MCP server, has been tried.
- A server built on that SDK stops a tool when its client hangs up only if it
  opted in (`PropagateRequestCancellation`). Against one that did not, the node
  hangs up and the tool runs on.
- **No physical robot has been driven by `aura connect --ros`.** Every run was
  against turtlesim on ROS 2 Jazzy, behind rosbridge 2.7.1. No other
  distribution, and no other rosbridge, has been tried.
- Only rosbridge, and only its JSON: no CBOR or binary frames, no DDS or Zenoh
  without the bridge. Sensor topics at camera rates have not been tried and
  would not fit.
- A publish is not acknowledged by ROS 2 or by rosbridge. `sent: true` says the
  bridge took the frame, not that a node acted on it.
- A message a person approved and the type check then refused is still sealed
  `delivered`: the seal is on the delivery to the projection, which refuses to
  send it afterwards.
- A goal goes on if the connection to the bridge drops. rosbridge does not
  cancel a departed client's goals, and there is no node-wide stop yet.
- rosbridge has no authentication of its own. Headers for a proxy in front of
  it can be given, but cannot reference stored secrets yet.
- The UI's projections view knows only OpenAPI projections.
- The `ros` CI job has not yet run on GitHub. Its steps have been run by hand,
  locally, against an image built from the same Dockerfile.

## [0.5.0]

Binaries, checksums, signature, SBOM and attestations:
[v0.5.0](https://github.com/DeepAxiom/deepaxiom_aura/releases/tag/v0.5.0).

### Before you upgrade from 0.4.0

- **Trace attributes were renamed.** A span that describes a model now uses the
  names the OpenTelemetry GenAI conventions use today: `gen_ai.system` became
  `gen_ai.provider.name`, and `gen_ai.usage.cached_input_tokens` became
  `gen_ai.usage.cache_read.input_tokens`, written only when the count is above
  zero. A dashboard or alert that reads the old names stops matching.
- **The A2A card changed shape.** `/.well-known/agent.json` now serves an A2A
  1.0 card, the same one as `/.well-known/agent-card.json`. The top-level `url`
  and `protocolVersion` of the old shape are gone: the endpoint is under
  `supportedInterfaces`. A node with no Expertise registered answers `404` with
  the reason, where it used to serve a card with no skills.
- **Building from source needs Go 1.26.** The release binaries need nothing.

Nothing on the wire was removed. A 0.4.0 Expertise, client or standby speaks to
a 0.5.0 node without changes.

### Added

- **`aura demo`** — one command, with only the binary. It starts a node and its
  standby as two real processes, runs a few hundred live sessions through them,
  and does six things to that system: stalled readers, a compromised Expertise,
  orders that arrive after their deadline, a mass cancel, `SIGKILL` on the
  primary, and a sealed record altered on disk. Each one states what had to
  hold and checks it. `--headless` prints every check and exits non-zero if one
  fails; CI runs it.
- **`aura demo --versus`** — the same work and the same four blows, at the same
  instant, on an ordinary agent and on a node. The agent is not built to lose:
  the [guide](GUIDE.md) says what is fair about the comparison and what is not.
- **Deadlines that are inherited.** The kernel keeps an index of what was
  delivered to whom, under which credential, because of what. Two limits ride
  on it: `deadline` is about validity — late data is dropped, and a late effect
  is sealed `expired` without running — and `respond_by` is a response target
  that drops nothing and records that it was missed. Both are inherited through
  the kernel's lineage, never from what an Expertise writes on an envelope.
  Contracts: C2 v1.3 (`respond_ms`, rule 9), C3 v1.8 (`respond_by`), C4 v1.8
  (outcome `expired`). All additive.
- **Inference through the node.** `aura up --inference-url <engine>` serves
  OpenAI-compatible routes (chat, completions, embeddings, rerank, models) on
  the node's listener; an Expertise opts in with `AURA_INFERENCE_URL=node`. A
  request names the delivery it serves, so the node knows its graph, priority
  and deadline, and cuts the generation at the engine when the chain is
  cancelled, the deadline passes, the session ends, the caller leaves or the
  node stops. Usage is counted per graph — tokens, cache hits, time to first
  token, why each request stopped — in Pulse, `/v1/stats` and `/metrics`.
  The request body is forwarded byte for byte. There is no queue yet.
- **A span for each inference request**, when `--otlp` is set: operation,
  provider (`--inference-provider`, default `openai`), model, token usage, time
  to first chunk, and why it stopped, parented to the delivery that asked for
  it. What a client sent is not in it.
- **A signed A2A 1.0 Agent Card.** The card is built from what is registered on
  the node, lists one interface — the node's stream, under AURA's own channel
  binding, because the node does not speak an A2A transport — and is signed
  with the node's Ed25519 identity (JWS over the RFC 8785 canonical form). The
  public key is at `/.well-known/jwks.json`.
- **Build provenance for every release binary.** From this release on, each
  kernel binary has a GitHub artifact attestation naming the repository,
  workflow, commit and run that built it:
  `gh attestation verify aura-linux-amd64 --repo DeepAxiom/deepaxiom_aura`.
  See [Where a binary was built](SECURITY.md#where-a-binary-was-built).
- **Installers.** `scripts/install.sh` and `scripts/install.ps1` fetch the
  binary for the machine they run on and check it against the release's
  `SHA256SUMS`. They check the signature on those checksums only when `cosign`
  is installed, and say so when it was not checked. No root, one file written.
- **Python SDK:** `ctx.receipt`, the ledger receipt of the effect a delivery
  is, so code about to act on the world can refuse what the node did not seal.
  A handler also sees its deadline and how much of it is left; so does one
  written with the Node SDK.
- `bench/inference`: a load bench shaped like a robot's, a simulated engine and
  a calibrator.
- `scripts/check_version.py`, run by CI on every change and by the release
  workflow: under a tag that does not name the version the source states,
  nothing is published.
- Issue and pull request templates; package metadata for both SDKs; OCI labels
  on the container image.

### Changed

- Go 1.26.11 for the kernel and media, `golang.org/x/net` v0.63.0, and
  `gorilla/websocket` at the commit that fixes GO-2026-6278. See Security.
- Resuming a session walks its whole log in bounded memory. It used to read
  the first 1000 events.
- The documentation no longer says failover takes "tens of milliseconds". That
  is an idle node: the standby reads the active segment of the event log before
  it answers, so the time grows with it. The numbers below are what was seen.

### Fixed

- **Registering a graph failed with `500` when the node was writing something
  else.** A deferred SQLite transaction was promoted from read to write and
  refused on the spot. The store now takes the write lock when it opens a
  transaction. A test that made 2816 failing calls in 2 s before the change
  makes none after it.
- **An Expertise could receive a delivery before it was told it was
  registered.** The acknowledgement is now queued in the same critical section
  that makes the connection resolvable. Under failover with hundreds of live
  sessions the old ordering lost sessions: in one test with 524 of them, 81 did
  not come back.
- **Python SDK: the first frame was taken for the acknowledgement without
  being read.** It is recognised by what it says, so an SDK from this release
  loses nothing against a node that still has the ordering above.
- **A request cut by its deadline was sometimes counted as the caller
  leaving.** The SDK and the node hold the same deadline, and which one noticed
  first decided the label. A caller that hangs up after the deadline has passed
  is counted under the deadline.

### Security

- `govulncheck` reported advisories reachable from the kernel on Go 1.25.14:
  GO-2026-6859 (`net/http`), GO-2026-6809 (`crypto/x509`), GO-2026-6617
  (`golang.org/x/net`) and GO-2026-6278 (`gorilla/websocket`, also in media).
  With the versions above it reports nothing in either module.

### Measured

On one laptop, inside Docker, everything on the same machine, inference against
a simulated engine on loopback. These compare this release with itself on that
machine; they are not numbers for a real engine or a real robot.

| | |
| --- | --- |
| Steady load in `aura demo`, 324 sessions | 3,000 round trips/s, p50 0.6–1.0 ms |
| `SIGKILL` to the standby answering | 0.4–0.6 s in five runs, 2.1 s in one |
| All 324 sessions answering again | 2.2–3.0 s |
| Going through the node, per inference request | +0.3–0.6 ms |
| Cancel to engine released | about 19 ms, 10 ms of it the simulated engine's own polling |
| Recording a delivery in the lineage | 0.3–0.4 µs |

### Not done, and not verified

- Nothing here has run against a real inference engine or on a robot. The
  machine these were measured on has no GPU.
- Inference has no queue: how urgent work fares under load still depends on the
  engine. Nothing stops an Expertise from reaching the engine directly if it
  can.
- The spans were checked against a collector written for the test, not against
  a tracing backend.
- The Agent Card was verified with the reference Python SDK (`a2a-sdk` 1.4.1),
  and with no other implementation.
- The SDKs are still not on npm or PyPI, and there is no published container
  image.

## Earlier releases

- [v0.4.0](https://github.com/DeepAxiom/deepaxiom_aura/releases/tag/v0.4.0) — 2026-11-11
- [v0.3.0](https://github.com/DeepAxiom/deepaxiom_aura/releases/tag/v0.3.0)

Their notes are on the release pages; this file starts at 0.5.0.
