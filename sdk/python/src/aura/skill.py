"""
Skill — the atomic unit of function in the runtime (SDK v5, contract C1/C3).

A Skill is something the system *knows how to do*. Five types:
  sensorial (perceives) · cognitive (reasons) · motor (acts) ·
  memory (remembers) · logical (transforms/validates)

Design contract:
  - The skill is the CLIENT: it connects out to the kernel (NAT-friendly IoC).
  - First frame: a C3 `register` envelope carrying the C1 manifest.
  - Data envelopes are dispatched to the ingress handler for their port.
  - At-least-once delivery: the SDK deduplicates by idempotency key.
  - On disconnect: exponential backoff, reconnect indefinitely.

Usage::

    from aura import Skill, Context

    skill = Skill()  # reads skill.yaml from CWD

    @skill.on("text_in")
    async def handle(ctx: Context) -> None:
        await ctx.emit("text_out", {"text": ctx.payload["text"]})
        await ctx.done("text_out")

    skill.run()
"""
from __future__ import annotations

import asyncio
import inspect
import json
import logging
import os
import threading
import time
from collections import OrderedDict
from collections.abc import Awaitable, Callable
from pathlib import Path
from typing import Any

import websockets

from .envelope import (
    KIND_CANCEL,
    KIND_CONFIG_UPDATE,
    KIND_DATA,
    KIND_DONE,
    KIND_ERROR,
    KIND_REGISTER,
    KIND_STATUS,
    PROTOCOL_MAJOR,
    Envelope,
    new_id,
)
from .attest import Attestation
from .delivery import DeliveryRef
from .manifest import load_manifest, validate_manifest

_logger = logging.getLogger("aura.skill")
_BACKOFF = [1, 2, 5, 10, 30, 60]

# Default data directory, matching the kernel's own: `~/.aura`, falling back to
# a relative `.aura` where there is no home directory to read.
def _default_data_dir() -> Path:
    try:
        return Path.home() / ".aura"
    except (RuntimeError, OSError):
        return Path(".aura")


def resolve_token() -> str:
    """The bearer token for a local node, from the two places the CLI looks.

    A node binds loopback and mints a token by default, and `/ws/skill` is
    behind it like every other route — so a skill needs the credential just as
    much as `aura status` does. This mirrors `nodeToken` in
    `kernel/cmd/aura/nodeclient.go` deliberately: one answer to "where does the
    token come from", not one per language.

    1. ``AURA_TOKEN`` — for containers, CI, and any node whose data directory
       this process cannot read.
    2. ``<data-dir>/node.token`` — the ordinary case, where the skill and the
       node run as the same user on the same machine and neither the operator
       nor a script should have to pass anything.

    Returns ``""`` when there is nothing to send, which is correct rather than
    an error: a node started with ``--no-auth`` has no token file and asks for
    no credential.
    """
    env = os.getenv("AURA_TOKEN", "").strip()
    if env:
        return env
    try:
        return (_default_data_dir() / "node.token").read_text(encoding="utf-8").strip()
    except OSError:
        return ""


def _status_of(exc: BaseException) -> int | None:
    """HTTP status behind a failed WebSocket handshake, if there was one.

    websockets 14 replaced ``InvalidStatusCode.status_code`` with
    ``InvalidStatus.response.status_code``; both are in the declared range, so
    read whichever the object actually carries instead of importing a class
    name that may not exist.
    """
    status = getattr(exc, "status_code", None)
    if isinstance(status, int):
        return status
    status = getattr(getattr(exc, "response", None), "status_code", None)
    return status if isinstance(status, int) else None


def _header_kwarg() -> str:
    """The name `websockets.connect` gives its extra-headers argument.

    Renamed from ``extra_headers`` to ``additional_headers`` in websockets 14.
    The SDK declares ``websockets>=12.0``, so both are in range and the name is
    resolved from the signature rather than from a version comparison — the
    library re-exports `connect` from different modules across those versions
    and the attribute is the honest thing to ask.
    """
    try:
        params = inspect.signature(websockets.connect).parameters
        if "additional_headers" in params:
            return "additional_headers"
    except (TypeError, ValueError):  # pragma: no cover — exotic build
        pass
    return "extra_headers"

# race condition medio rara: un cancel puede llegar ANTES que el envelope
# que cancela. El kernel lo reenvia apenas el cliente lo pide, y el data
# envelope capaz sigue en vuelo todavia. Por eso el cancel mark tiene que
# sobrevivir mas que el handler al que se refiere — necesita bound + expiry,
# no alcanza con limpiarlo cuando el handler termina.
_CANCEL_TTL_SECONDS = 300
_MAX_CANCEL_MARKS = 4096
_MAX_DEDUP_KEYS = 16384


class Context:
    """Handler context: the incoming envelope + causally-linked emission."""

    def __init__(self, skill: "Skill", incoming: Envelope) -> None:
        self._skill = skill
        self._incoming = incoming

    @property
    def payload(self) -> Any:
        return self._incoming.payload

    @property
    def id(self) -> str:
        """Id del envelope entrante — para encadenar causalidad (C3)."""
        return self._incoming.id

    @property
    def cause_id(self) -> str:
        return self._incoming.cause_id

    @property
    def cancelled(self) -> bool:
        """True once the kernel has forwarded a "cancel" (C3) naming this
        handler's cause chain — see spec/c3-channel.md. Best-effort:
        check it between chunks of a long-running generation (e.g. a
        streaming chat completion) and stop early; nothing enforces this,
        it is on each handler to look.

        Whatever you emit after a cancel is suppressed by the kernel anyway;
        checking this just stops you burning time producing it."""
        return self._skill.is_cancelled(self.session, self._incoming.cause_id)

    @property
    def cancel_event(self) -> threading.Event:
        """The same signal as `cancelled`, readable from a worker thread.

        `cancelled` is a property on the async side, which a blocking call
        moved off the event loop with `asyncio.to_thread` cannot poll — model
        inference and speech synthesis both run that way. Pass this Event into
        the worker and check it between chunks::

            def synth(text, stop):
                for chunk in engine.stream(text):
                    if stop.is_set():
                        return
                    yield chunk

            await asyncio.to_thread(synth, text, ctx.cancel_event)
        """
        return self._skill._cancel_event_for(self.session, self._incoming.cause_id)

    @property
    def session(self) -> str:
        return self._incoming.session

    @property
    def node(self) -> str:
        """This skill's node ref inside the running graph."""
        return self._incoming.node

    @property
    def delivery(self) -> DeliveryRef:
        """The delivery this handler is answering, as something to hand on.

        Pass it to whatever does work on this delivery's behalf, so the node
        can tell what that work is for::

            backend.stream_chat(messages, delivery=ctx.delivery)

        With inference going through the node (`AURA_INFERENCE_URL=node`) that
        is what lets the node give the request this delivery's priority and
        deadline, count it against this graph, and close it at the engine if
        the chain is cancelled. It is a reference, not a credential, and it is
        safe to pass to a worker thread.
        """
        return DeliveryRef(session=self._incoming.session, id=self._incoming.id,
                           node=self._incoming.node, port=self._incoming.port)

    @property
    def receipt(self) -> str:
        """The ledger receipt of the effect this delivery is, or ``""``.

        The kernel attaches one only to a delivery into a `motor.*` Expertise:
        the hash of the ledger entry that sealed that effect (C4). So a handler
        that acts on the world can tell a delivery the node authorized and
        recorded from one it did not, and can carry the reference into whatever
        it acts on::

            if not ctx.receipt:
                raise PermissionError("not a sealed effect; refusing to act")
            cluster.apply(plan, approval=f"aura:{ctx.receipt}")

        Empty on every other delivery, and on an effect the node could not seal
        while its policy says `on_seal_failure: deliver`. It is a reference, not
        a credential: `GET /v1/ledger/entries/<hash>` is the entry it names,
        `GET /v1/ledger/receipt/<hash>` the portable evidence for that one effect
        once a signed checkpoint covers it, and the credential broker is what
        exchanges it for a secret.
        """
        return self._incoming.receipt

    # --- time and priority (C2 rules 7 and 9) --------------------------------
    #
    # The contract has always said an Expertise is "expected to degrade" as its
    # deadline approaches — fewer beams, a smaller model, a shorter answer —
    # rather than arrive late. Until these existed it could not: the deadline
    # was on the envelope and nothing handed it to the handler.

    @property
    def deadline(self) -> int | None:
        """The instant, in unix milliseconds, after which nothing this delivery
        causes is worth delivering — or None when there is no such bound.

        It is a *validity* bound. The kernel drops `data` you emit after it, so
        work that will not finish in time is work to skip or to shorten::

            if ctx.remaining_ms() is not None and ctx.remaining_ms() < 150:
                model = SMALL_MODEL   # an answer in time beats a better one late

        Read-only, and absolute: it does not restart at each hop, and emitting
        does not carry it — the kernel inherits it from its own record of this
        delivery.
        """
        return self._incoming.deadline or None

    @property
    def respond_by(self) -> int | None:
        """The instant by which your *first output* is due, or None.

        A responsiveness target, not a validity bound: missing it is recorded
        and nothing is dropped. Use it to start answering sooner — stream the
        first sentence before the rest is ready — not to give up.
        """
        return self._incoming.respond_by or None

    @property
    def priority(self) -> int:
        """The scheduling priority of the edge this delivery travelled. Higher
        wins; 0 is ordinary."""
        return self._incoming.priority

    def remaining_ms(self) -> int | None:
        """Milliseconds left before `deadline`, or None when there is none.

        Never negative: 0 means the deadline has passed and whatever `data` you
        emit now will be dropped.
        """
        return _until(self._incoming.deadline)

    def respond_within_ms(self) -> int | None:
        """Milliseconds left before `respond_by`, or None when there is none.
        0 means the first output is already late."""
        return _until(self._incoming.respond_by)

    @property
    def expired(self) -> bool:
        """True once `deadline` has passed. A handler in a loop should check
        this beside `cancelled`: the two mean the same thing for the work in
        hand — nobody is waiting for it any more."""
        return bool(self._incoming.deadline) and _now_ms() >= self._incoming.deadline

    async def emit(
        self, port: str, payload: Any, *, kind: str = KIND_DATA,
        attest: "Attestation | dict | None" = None,
    ) -> None:
        """Emit on an egress port, causally linked to the incoming envelope.

        `attest` is an optional C5 inference attestation: what this skill
        claims about how it produced `payload` — engine, model, revision,
        quantization, sampling parameters, seed. The kernel content-addresses
        it and binds the hash into every `motor.*` effect this output causally
        leads to, so the ledger can answer "on what basis did this happen"
        and not only "who authorized it". See aura.attest.

        A streaming skill should attest **once per reply, not once per
        token**: the attestation describes the inference, and the kernel
        de-duplicates identical records anyway, so attaching it to the first
        or final chunk is enough and keeps the wire quiet.
        """
        payload = _carry_correlation(self._incoming.payload, payload)
        schema = self._skill.egress_schema(port)
        seq = self._skill._next_seq(self.session, port)
        env = Envelope(
            kind=kind,
            cause_id=self._incoming.id,
            session=self.session,
            node=self.node,
            port=port,
            seq=seq,
            idem=f"{self._incoming.idem}:{self.node}:{port}:{seq}",
            schema=schema,
            payload=payload,
            attest=_attest_wire(attest),
            # The kernel already carries a chain's trace context on its own;
            # echoing it means the chain keeps it even where the kernel's
            # bounded index no longer holds the root.
            trace=self._incoming.trace,
        )
        await self._skill._send(env)

    async def done(self, port: str) -> None:
        await self.emit(port, None, kind=KIND_DONE)

    async def status(self, port: str, state: str, detail: str = "") -> None:
        await self.emit(port, {"state": state, "detail": detail}, kind=KIND_STATUS)

    async def error(self, port: str, detail: str) -> None:
        await self.emit(port, {"state": "error", "detail": detail}, kind=KIND_ERROR)


def _now_ms() -> int:
    return int(time.time() * 1000)


def _until(instant: int) -> int | None:
    """Milliseconds from now until an absolute instant; None when there is
    none, 0 when it has passed."""
    if not instant:
        return None
    return max(0, instant - _now_ms())


def _attest_wire(attest: "Attestation | dict | None") -> dict | None:
    """Normalize what a caller passed to `emit(attest=...)`.

    A dict is accepted alongside an Attestation so a skill wrapping an engine
    with fields this SDK does not model can still attest, without waiting for
    the dataclass to grow. A malformed one raises here — at the call site,
    where the traceback points at the skill's own code — rather than being
    dropped silently by the kernel three hops away.
    """
    if attest is None:
        return None
    if isinstance(attest, dict):
        return attest
    return attest.to_wire()


def _carry_correlation(incoming: Any, outgoing: Any) -> Any:
    """Put the caller's `correlate` back on the answer.

    A graph is a pipeline, not a call: the envelope a skill emits is caused by
    the delivery it received, not by the client message that started the chain,
    so a caller waiting on a request/response cannot match the answer by cause
    alone. What it can match on is a token it put in the request -- and the only
    place that survives every hop is the payload.

    So: if a delivery carried `correlate` and the answer does not set one, the
    answer carries it back. Every skill needs this and none of them should have
    to remember it; a refusal that cannot be matched to its caller is a refusal
    nobody reads, and what an operator sees instead is a caller that waits until
    its timeout.

    Only added when it is absent, so a skill that means something else by that
    key keeps it.
    """
    if not isinstance(incoming, dict) or not isinstance(outgoing, dict):
        return outgoing
    token = incoming.get("correlate")
    if not isinstance(token, str) or not token or "correlate" in outgoing:
        return outgoing
    return {**outgoing, "correlate": token}


class Skill:
    """One skill: a C1 manifest plus handlers for its ingress ports.

    The manifest normally comes from a `skill.yaml` next to the code. Pass
    `manifest=` instead to build one at runtime — that is how a single
    process can turn a declarative spec (e.g. an OpenAPI-less connector
    definition) into several skills without writing throwaway YAML files to
    disk first.

    Also exported as `Expertise`, which is what the product now calls this:
    a typed function that is expert at one thing. `Skill` stays — it is in
    every package already written — and the two are the same class.

    With no `manifest_path`, `expertise.yaml` is read from the working
    directory, falling back to `skill.yaml`.
    """

    def __init__(self, manifest_path: str | None = None, *,
                 manifest: dict[str, Any] | None = None,
                 token: str | None = None) -> None:
        if manifest is not None:
            validate_manifest(manifest)
            self.manifest: dict[str, Any] = manifest
        else:
            self.manifest = load_manifest(manifest_path)
        self._handlers: dict[str, Callable[[Context], Awaitable[None]]] = {}
        self._ws_url: str = os.getenv("AURA_WS_URL", "ws://localhost:9080/ws/skill")
        # The node's bearer token. `token=` wins so a caller pointing at a node
        # with a non-default data directory has a way in that does not depend
        # on the environment; otherwise it comes from the same two places the
        # CLI reads. Empty means "send nothing", which is what a --no-auth node
        # expects.
        self._token: str = token if token is not None else resolve_token()
        self._ws: Any = None
        self._send_lock = asyncio.Lock()
        # ojo con esto: el key de dedup es (session, idem), no solo idem —
        # idem nada mas es unico DENTRO de una sesion, so a process-wide key
        # by itself would let two sessions silently step on each other's
        # envelopes. Bug bien sutil si no lo tenes en cuenta.
        self._seen: OrderedDict[tuple[str, str], None] = OrderedDict()
        # cancel marks: (session, cause_id) -> cuando se marcaron. Bounded y
        # con expiry, NO se limpian cuando el handler termina — a veces un
        # cancel llega antes que el propio data envelope que cancela, y aun
        # asi tiene que contar.
        self._cancelled: OrderedDict[tuple[str, str], float] = OrderedDict()
        self._cancel_events: dict[tuple[str, str], threading.Event] = {}
        # C3 pide seq monotonico por (session, node, port). Vive en el skill
        # y no en cada invocacion del handler a proposito: un contador por
        # invocacion arrancaria en 1 cada vez, y ahi se pierde la gap
        # detection que seq existe para dar — que es como un cliente se da
        # cuenta que un canal realtime le tiro un frame al piso.
        self._seq: dict[tuple[str, str], int] = {}
        self._tasks: set[asyncio.Task] = set()
        # Runtime config (C1 `config`, additive). Arranca en los defaults
        # declarados para que el skill pueda leer skill.config aun antes de
        # que llegue el ack de registro del kernel (o si nunca llega, e.g.
        # hablando con un kernel viejo). El ack del kernel lo pisa con los
        # valores efectivos reales (default < --config file < override en
        # vivo); un config_update posterior (C3, additive) lo vuelve a pisar
        # si algo cambia mientras esta conectado. Los handlers solo leen
        # skill.config[key] y listo — siempre al dia, no hay que pensarlo.
        self.config: dict[str, Any] = {
            p["key"]: p.get("default") for p in self.manifest.get("config", [])
        }
        # Decoding grammars for this skill's egress ports, pushed by the kernel
        # in the registration ack. Each is a GBNF grammar compiled from the
        # schema the port declares (C1), so a skill that generates with a model
        # can constrain it and then *cannot* emit a shape the port would
        # reject. Empty against a kernel that predates the feature, or for a
        # port whose schema this kernel does not know.
        #
        # Read it with `skill.grammar_for("text_out")`.
        self.grammars: dict[str, str] = {}

    def grammar_for(self, port: str) -> str | None:
        """The decoding grammar for one of this skill's egress ports.

        Feed it to a constrained decoder and the model physically cannot
        produce a payload the port would reject::

            grammar = skill.grammar_for("plan_out")
            out = llm.create_completion(prompt, grammar=grammar)

        Returns None when the kernel supplied none — an older kernel, or a port
        whose schema it does not know. Callers should treat that as "generate
        normally", never as an error: a skill that refused to run without a
        grammar would stop working the moment someone declared a custom schema.
        """
        return self.grammars.get(port)

    def on(self, port: str) -> Callable:
        """Register the async handler for a declared ingress port."""
        declared = {p["name"] for p in self.manifest["ports"].get("ingress", [])}
        if port not in declared:
            raise ValueError(
                f"port {port!r} is not a declared ingress port {sorted(declared)}"
            )

        def decorator(fn: Callable[[Context], Awaitable[None]]) -> Callable:
            self._handlers[port] = fn
            return fn

        return decorator

    on_ingress = on

    def egress_schema(self, port: str) -> str:
        for p in self.manifest["ports"].get("egress", []):
            if p["name"] == port:
                return p["schema"]
        raise ValueError(f"port {port!r} is not a declared egress port")

    def run(self) -> None:
        """Connect, register, serve. Blocks; reconnects forever."""
        asyncio.run(self._serve())

    async def _send(self, env: Envelope) -> None:
        async with self._send_lock:
            if self._ws is None:
                raise ConnectionError("not connected to kernel")
            await self._ws.send(json.dumps(env.to_wire()))

    def _next_seq(self, session: str, port: str) -> int:
        key = (session, port)
        self._seq[key] = self._seq.get(key, 0) + 1
        return self._seq[key]

    def _duplicate(self, session: str, idem: str) -> bool:
        if not idem:
            return False
        key = (session, idem)
        if key in self._seen:
            return True
        self._seen[key] = None
        if len(self._seen) > _MAX_DEDUP_KEYS:
            self._seen.popitem(last=False)
        return False

    def _apply_config(self, values: dict[str, Any] | None) -> None:
        if not values:
            return
        changed = {k: v for k, v in values.items() if self.config.get(k) != v}
        self.config.update(values)
        if changed:
            _logger.info("config updated: %s", changed)

    def _expire_cancel_marks(self) -> None:
        cutoff = time.monotonic() - _CANCEL_TTL_SECONDS
        while self._cancelled:
            key, marked_at = next(iter(self._cancelled.items()))
            if marked_at >= cutoff and len(self._cancelled) <= _MAX_CANCEL_MARKS:
                break
            self._cancelled.pop(key, None)
            self._cancel_events.pop(key, None)

    def is_cancelled(self, session: str, cause_id: str) -> bool:
        return bool(cause_id) and (session, cause_id) in self._cancelled

    def _mark_cancelled(self, session: str, cause_id: str) -> None:
        if not cause_id:
            return
        key = (session, cause_id)
        self._cancelled[key] = time.monotonic()
        self._cancelled.move_to_end(key)
        self._expire_cancel_marks()
        # Wake any worker thread already blocked on this chain.
        event = self._cancel_events.get(key)
        if event is not None:
            event.set()

    def _cancel_event_for(self, session: str, cause_id: str) -> threading.Event:
        key = (session, cause_id)
        event = self._cancel_events.get(key)
        if event is None:
            event = threading.Event()
            self._cancel_events[key] = event
        # A cancel may already have landed before the handler asked for this.
        if key in self._cancelled:
            event.set()
        return event

    def _release_cancel_event(self, session: str, cause_id: str) -> None:
        """Drop the Event once its handler is done. The cancel *mark* stays —
        it expires on its own — so a late-arriving duplicate is still seen as
        cancelled."""
        self._cancel_events.pop((session, cause_id), None)

    async def _serve(self) -> None:
        skill_id = self.manifest["id"]
        attempt = 0
        _logger.info(
            "skill %s starting (kernel: %s, credential: %s)",
            skill_id,
            self._ws_url,
            "yes" if self._token else "none",
        )
        # The token rides in the Authorization header, like the CLI sends it and
        # unlike the browser client, which cannot set headers on a WebSocket and
        # has to use `?token=`. A header keeps the credential out of URLs, and
        # therefore out of anything that logs one.
        # `max_size` above the library default of 1 MiB, and this one is not a
        # tuning knob: `std/document@1` and `std/image-study@1` carry their
        # bytes inside the envelope by design, so a skill that reads a scanned
        # page or a handful of imaging frames receives megabytes on a normal
        # day. At the default the connection closes with 1009 in the middle of
        # a working graph, and what an operator sees is a skill that
        # "disconnected (no close frame received or sent)" and a caller that
        # waits until its timeout -- neither of which names the size.
        #
        # Thirty-two mebibytes: sixteen rendered frames with room to spare, and
        # still a ceiling. A skill is not a file transfer, and a payload past
        # this is a design mistake that should announce itself.
        opts: dict[str, Any] = {
            "ping_interval": 20, "ping_timeout": 10, "open_timeout": 10,
            "max_size": 32 * 1024 * 1024,
        }
        if self._token:
            opts[_header_kwarg()] = {"Authorization": f"Bearer {self._token}"}
        while True:
            try:
                async with websockets.connect(self._ws_url, **opts) as ws:
                    self._ws = ws
                    attempt = 0
                    reg = Envelope(kind=KIND_REGISTER, payload=self.manifest)
                    await ws.send(json.dumps(reg.to_wire()))
                    registered = False
                    async for raw in ws:
                        wire = json.loads(raw)
                        if not registered and self._acknowledged(wire):
                            registered = True
                            continue
                        task = asyncio.create_task(self._dispatch(wire))
                        self._tasks.add(task)
                        task.add_done_callback(self._tasks.discard)
            except asyncio.CancelledError:
                raise
            except Exception as exc:  # noqa: BLE001
                self._ws = None
                delay = _BACKOFF[min(attempt, len(_BACKOFF) - 1)]
                attempt += 1
                if _status_of(exc) == 401:
                    # Worth its own message. The retry loop is right — the
                    # operator may be about to start the node — but a bare
                    # "disconnected" here reads as "the kernel is down" and
                    # sends people to check the port, when what is missing is a
                    # credential the SDK knows exactly how to find.
                    _logger.warning(
                        "the node refused this skill: no credential (401). "
                        "Set AURA_TOKEN, or run as the user that owns "
                        "%s. Retrying in %ss",
                        _default_data_dir() / "node.token",
                        delay,
                    )
                else:
                    _logger.warning("disconnected (%s); retry in %ss", exc, delay)
                await asyncio.sleep(delay)

    def _acknowledged(self, wire: dict) -> bool:
        """Whether this frame is the node's answer to the registration.

        The first frame used to be taken for it without looking. A node up to
        0.4.0 makes an Expertise resolvable a moment before it answers, so
        under load -- a standby taking over a node full of live sessions is the
        case that showed it -- a delivery could arrive first. Read as the
        answer, that delivery was lost and the real answer, with the config and
        the grammars in it, was then ignored as an unknown status.

        So the answer is recognised by what it says, and anything that arrives
        ahead of it is dispatched like any other delivery.
        """
        env = Envelope.from_wire(wire)
        if env.kind == KIND_ERROR and not env.session:
            raise RuntimeError(f"kernel rejected manifest: {env.payload}")
        payload = env.payload if isinstance(env.payload, dict) else {}
        if env.kind != KIND_STATUS or payload.get("state") != "registered":
            return False
        _logger.info("registered: %s", payload)
        self._apply_config(payload.get("config"))
        self.grammars = payload.get("grammars") or {}
        return True

    async def _dispatch(self, wire: dict) -> None:
        env = Envelope.from_wire(wire)
        if env.kind == KIND_CANCEL:
            self._mark_cancelled(env.session, env.cause_id)
            return
        if env.kind == KIND_CONFIG_UPDATE:
            self._apply_config(env.payload)
            return
        if env.kind not in (KIND_DATA, KIND_DONE):
            return
        if self._duplicate(env.session, env.idem):
            return
        handler = self._handlers.get(env.port)
        if handler is None:
            _logger.debug("no handler for port %s", env.port)
            return
        ctx = Context(self, env)
        try:
            await handler(ctx)
        except Exception as exc:  # noqa: BLE001
            _logger.exception("handler for %s failed", env.port)
            try:
                egress = self.manifest["ports"].get("egress", [])
                if egress:
                    await ctx.error(egress[0]["name"], f"{type(exc).__name__}: {exc}")
            except Exception:  # noqa: BLE001
                pass
        finally:
            self._release_cancel_event(env.session, env.cause_id)


def run_all(skills: list[Skill]) -> None:
    """Run several skills from one process, each on its own kernel connection.

    `Skill.run()` serves exactly one skill and blocks. A process that hosts a
    whole declarative spec — one skill per operation — needs them all served
    concurrently, and needs the process to stay up as long as any of them can
    still reconnect. Each skill keeps its own independent reconnect loop, so a
    kernel restart brings all of them back.

    Blocks until interrupted::

        run_all([build(op) for op in spec["operations"]])
    """
    if not skills:
        raise ValueError("run_all needs at least one skill")

    async def serve() -> None:
        await asyncio.gather(*(s._serve() for s in skills))

    try:
        asyncio.run(serve())
    except KeyboardInterrupt:  # pragma: no cover - operator interrupt
        _logger.info("stopped")


# The name the product uses. Same class, not a subclass: an `isinstance` check
# written against either keeps passing.
Expertise = Skill
