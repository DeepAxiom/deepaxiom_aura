#!/usr/bin/env python3
"""The Agent Card a real node serves, read by the A2A reference SDK.

The kernel's own tests check the card against the kernel's own reading of the
A2A specification. That proves the two halves of this repository agree with
each other, which is the cheap half. This script asks somebody else: it starts
a node (authentication ON, the default), connects one Expertise to it, and has
the reference Python SDK (`a2a-sdk`, pinned in ci.yml) fetch the card, parse it
against its schema and verify its signature.

It checks:

  - a node with nothing connected serves no card, and says why;
  - the card and the key set are behind the node's token;
  - the SDK's own resolver fetches the card from /.well-known/agent-card.json,
    accepts its shape, finds every REQUIRED field, and verifies the signature
    with the key the signature's `jku` points at;
  - that key is the node's identity — the one in its data directory, which
    signs its ledger checkpoints;
  - the card says what the node is: the Expertise connected to it, its own
    channel protocol and not an A2A endpoint, and that it wants a token;
  - a card altered after it was signed no longer verifies;
  - the path A2A used before 1.0 serves the same card.

    python scripts/a2a_card_check.py ./kernel/aura [--port 9388]

Needs: a2a-sdk[signing], and websockets and pyyaml for the Expertise.
"""
from __future__ import annotations

import argparse
import asyncio
import base64
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

import httpx
from a2a.client import A2ACardResolver
from a2a.types import AgentCard
from a2a.utils import proto_utils
from a2a.utils.signing import SignatureVerificationError, create_signature_verifier
from google.protobuf.json_format import ParseDict
from jwt.api_jwk import PyJWK

ROOT = Path(__file__).resolve().parent.parent
CARD = "/.well-known/agent-card.json"
OLD_CARD = "/.well-known/agent.json"
KEYS = "/.well-known/jwks.json"
CHANNEL_BINDING = "https://github.com/DeepAxiom/deepaxiom_aura/blob/main/spec/c3-channel.md"


class Check:
    def __init__(self) -> None:
        self.failed: list[str] = []

    def __call__(self, name: str, ok: bool, detail: str = "") -> None:
        print(f"  [{'PASS' if ok else 'FAIL'}] {name}" + (f" — {detail}" if detail and not ok else ""))
        if not ok:
            self.failed.append(name)


def fetch(url: str, token: str | None) -> tuple[int, bytes]:
    headers = {"Authorization": f"Bearer {token}"} if token else {}
    try:
        with urllib.request.urlopen(urllib.request.Request(url, headers=headers), timeout=10) as r:
            return r.status, r.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()
    except OSError:  # not listening yet, or gone
        return 0, b""


def wait(what: str, cond, limit: float = 30.0) -> None:
    end = time.monotonic() + limit
    while time.monotonic() < end:
        if cond():
            return
        time.sleep(0.05)
    raise SystemExit(f"timed out waiting for {what}")


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("binary")
    ap.add_argument("--port", type=int, default=9388)
    args = ap.parse_args()

    binary = str(Path(args.binary).resolve())
    base = f"http://localhost:{args.port}"
    data = tempfile.mkdtemp(prefix="aura-a2a-")
    logs = tempfile.mkdtemp(prefix="aura-a2a-logs-")
    check = Check()
    procs: list[subprocess.Popen] = []

    print(f"The agent card of a real node, read by the A2A reference SDK — {binary}")
    try:
        procs.append(subprocess.Popen(
            [binary, "up", "--port", str(args.port), "--data", data],
            stdout=open(os.path.join(logs, "node.log"), "w"), stderr=subprocess.STDOUT))
        wait("the node to be healthy", lambda: fetch(base + "/healthz", None)[0] == 200)
        token = (Path(data) / "node.token").read_text(encoding="utf-8").strip()

        print("\nA node with nothing connected")
        for path in (CARD, OLD_CARD):
            code, body = fetch(base + path, token)
            check(f"{path} is not served, and the answer says why",
                  code == 404 and b"no Expertise is connected" in body, f"{code} {body[:120]!r}")

        env = dict(os.environ, PYTHONPATH=str(ROOT / "sdk" / "python" / "src"), PYTHONUNBUFFERED="1",
                   AURA_WS_URL=f"ws://localhost:{args.port}/ws/skill", AURA_TOKEN=token)
        procs.append(subprocess.Popen(
            [sys.executable, "main.py"], cwd=str(ROOT / "expertise" / "echo"), env=env,
            stdout=open(os.path.join(logs, "echo.log"), "w"), stderr=subprocess.STDOUT))
        wait("the echo Expertise to register", lambda: fetch(base + CARD, token)[0] == 200)

        print("\nWithout the node's token")
        for path in (CARD, OLD_CARD, KEYS):
            code, _ = fetch(base + path, None)
            check(f"{path} answers 401", code == 401, str(code))

        print("\nFetched, parsed and verified by the reference SDK")
        asked_for: list[tuple[str | None, str | None]] = []

        def key_for(kid: str | None, jku: str | None) -> PyJWK:
            """What a verifier does: follow `jku`, take the key named `kid`."""
            asked_for.append((kid, jku))
            code, raw = fetch(jku or "", token)
            if code != 200:
                raise SystemExit(f"the key set at {jku} answered {code}")
            for key in json.loads(raw)["keys"]:
                if key.get("kid") == kid:
                    return PyJWK(key)
            raise SystemExit(f"the key set at {jku} has no key {kid}")

        verify = create_signature_verifier(key_for, ["EdDSA"])

        async def resolve(path: str | None = None) -> AgentCard:
            async with httpx.AsyncClient() as client:
                return await A2ACardResolver(client, base).get_agent_card(
                    relative_card_path=path,
                    http_kwargs={"headers": {"Authorization": f"Bearer {token}"}},
                    signature_verifier=verify)

        card = None
        try:
            card = asyncio.run(resolve())
        except Exception as exc:  # noqa: BLE001 - the answer is what happened
            check("the SDK's resolver fetched the card, accepted its shape and verified its signature",
                  False, f"{type(exc).__name__}: {exc}")
        if card is not None:
            check("the SDK's resolver fetched the card, accepted its shape and verified its signature", True)
            kid, jku = asked_for[0]
            check("with the key the signature's jku points at, on this node",
                  jku == base + KEYS, str(jku))
            missing = proto_utils.warn_on_missing_required_fields(card, "a2a_card_check:")
            check("every field A2A 1.0 marks REQUIRED is there and not empty", missing is True)

            # The key in the key set is the node's identity: the public key in
            # its data directory, which is what signs its ledger checkpoints.
            identity = base64.b64decode((Path(data) / "identity" / "ed25519.pub").read_text().strip())
            served = json.loads(fetch(base + KEYS, token)[1])["keys"]
            x = base64.urlsafe_b64decode(served[0]["x"] + "=" * (-len(served[0]["x"]) % 4))
            check("and that key is the node's own identity, the one that signs its ledger",
                  len(served) == 1 and x == identity and served[0]["kid"] == kid, str(served))

            print("\nWhat the card says")
            check("its skills are the Expertise connected to the node",
                  [s.id for s in card.skills] == ["example/logical/echo"] and all(
                      s.name and s.description and list(s.tags) for s in card.skills),
                  str([s.id for s in card.skills]))
            ifaces = list(card.supported_interfaces)
            check("its one interface is the node's own channel, at the address the card was asked for",
                  len(ifaces) == 1 and ifaces[0].url == f"ws://localhost:{args.port}/v1/stream"
                  and ifaces[0].protocol_binding == CHANNEL_BINDING and ifaces[0].protocol_version == "1",
                  str(ifaces))
            check("and it does not claim an A2A endpoint it does not have",
                  not any(i.protocol_binding in ("JSONRPC", "GRPC", "HTTP+JSON") for i in ifaces))
            reqs = list(card.security_requirements)
            check("it says a bearer token is needed, and which kind",
                  len(reqs) == 1 and list(reqs[0].schemes["bearer"].list) == ["operator"]
                  and card.security_schemes["bearer"].http_auth_security_scheme.scheme == "Bearer",
                  str(reqs))

        print("\nA card changed after it was signed")
        code, raw = fetch(base + CARD, token)
        for what, change in (
            ("a skill's description is rewritten",
             lambda d: d["skills"][0].__setitem__("description", "Echoes, and moves the arm.")),
            ("the address is pointed somewhere else",
             lambda d: d["supportedInterfaces"][0].__setitem__("url", "wss://attacker.example/v1/stream")),
            ("the need for a token is removed", lambda d: d.pop("securityRequirements")),
        ):
            doc = json.loads(raw)
            change(doc)
            try:
                verify(ParseDict(doc, AgentCard()))
                check(f"{what}: the SDK refuses it", False, "it verified")
            except SignatureVerificationError:
                check(f"{what}: the SDK refuses it", True)
        try:
            verify(ParseDict(json.loads(raw), AgentCard()))
            check("the card as served, parsed the same way, verifies", True)
        except SignatureVerificationError as exc:
            check("the card as served, parsed the same way, verifies", False, str(exc))

        print("\nThe path A2A used before 1.0")
        try:
            old = asyncio.run(resolve(OLD_CARD))
            check("serves the same card, and it verifies there too", old == card)
        except Exception as exc:  # noqa: BLE001
            check("serves the same card, and it verifies there too", False, f"{type(exc).__name__}: {exc}")
    finally:
        for proc in reversed(procs):
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    proc.kill()
        if not check.failed:
            for d in (data, logs):
                shutil.rmtree(d, ignore_errors=True)

    if check.failed:
        print(f"\n{len(check.failed)} check(s) failed; logs kept in {logs}")
        return 1
    print("\nall checks passed")
    return 0


if __name__ == "__main__":
    sys.exit(main())
