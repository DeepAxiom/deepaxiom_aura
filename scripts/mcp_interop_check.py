#!/usr/bin/env python3
"""AURA's two MCP borders, exercised by the official MCP SDK.

The kernel's tests run its MCP client and its MCP server against fakes written
from the same reading of the specification as the code under test. That proves
this repository agrees with itself. This script asks somebody else: every
counterpart here is built on the official Go SDK (scripts/mcp_interop, pinned
in its go.mod), and the node, the guard and the gate are the real ones.

    official client ──▶ node /mcp ──▶ executor ──▶ aura guard ──▶ official server

It checks:

  - `aura guard` in front of five official-SDK servers — a 2026-07-28-only
    server, a handshake-only one and one that keeps both, over HTTP; a
    2026-07-28-only and a handshake-only one over stdio — ends up speaking to
    each in the era that server has, preferring the modern one when offered
    both, and registers every tool;
  - an official client asking the node for 2026-07-28 is served without a
    handshake, and one asking for each older revision gets the handshake and
    the revision it asked for;
  - a call made by that client reaches the official server through the gate,
    and the server testifies to what arrived: the revision, the session, the
    standard headers, and an argument marked `x-mcp-header` mirrored into its
    header — including a value that has to be encoded to fit in one;
  - a tool its server did not mark read-only waits for a person, runs when
    approved and does not when denied;
  - when the official client walks away from a call, the official server
    behind the tool is told to stop — by the dropped connection or by a
    cancellation notice, whichever that server's transport and revision use;
  - a server behind the official SDK's bearer-token door is said to want
    authorization; `aura guard login` gets from its refusal to a token it
    accepts; a guard started afterwards presents that token, and renews it
    when it runs out. The door and its metadata are the SDK's. The
    authorization server is a stand-in written for this check — it enforces
    PKCE, the registered redirect address and the resource, and approves with
    nobody there — so this says nothing about any real identity provider;
  - a wrong token is refused before any of that.

    python scripts/mcp_interop_check.py ./kernel/aura ./scripts/mcp_interop/mcp_interop [--port 9389]

Needs nothing beyond the standard library and the two binaries.
"""
from __future__ import annotations

import argparse
import base64
import json
import os
import re
import signal
import subprocess
import tempfile
import threading
import time
import urllib.error
import urllib.request
from pathlib import Path

MODERN = "2026-07-28"
LEGACY = ["2025-11-25", "2025-06-18", "2025-03-26"]
TOOLS = ("echo", "slow", "stopped", "where", "write_note")


class Check:
    def __init__(self) -> None:
        self.failed: list[str] = []

    def __call__(self, name: str, ok: bool, detail: str = "") -> None:
        print(f"  [{'PASS' if ok else 'FAIL'}] {name}" + (f" — {detail}" if detail and not ok else ""))
        if not ok:
            self.failed.append(name)


def http(method: str, url: str, token: str | None = None, body: dict | None = None) -> tuple[int, bytes]:
    headers = {"Authorization": f"Bearer {token}"} if token else {}
    data = None
    if body is not None:
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    try:
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        with urllib.request.urlopen(req, timeout=10) as r:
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
    ap.add_argument("binary", help="the aura binary")
    ap.add_argument("interop", help="the built scripts/mcp_interop binary")
    ap.add_argument("--port", type=int, default=9389, help="the node's port; the next four are used too")
    args = ap.parse_args()

    aura = str(Path(args.binary).resolve())
    interop = str(Path(args.interop).resolve())
    port = args.port
    base = f"http://localhost:{port}"
    data = tempfile.mkdtemp(prefix="aura-mcp-")
    logs = tempfile.mkdtemp(prefix="aura-mcp-logs-")
    check = Check()
    procs: list[subprocess.Popen] = []

    # name -> (how guard reaches it, the era it has, the revision guard should end on)
    http_servers = {"modernhttp": ("modern", port + 1), "legacyhttp": ("legacy", port + 2),
                    "bothhttp": ("both", port + 3)}
    expect = {"modernhttp": MODERN, "legacyhttp": LEGACY[0], "bothhttp": MODERN,
              "modernstdio": MODERN, "legacystdio": LEGACY[0]}
    transport = {name: ("http" if name.endswith("http") else "stdio") for name in expect}

    def client(version: str, calls: list[dict], token: str, timeout: int = 60) -> dict:
        """One run of the official client against the node; its report, parsed."""
        out = subprocess.run(
            [interop, "client", "--url", base + "/mcp", "--version", version,
             "--calls", json.dumps(calls), "--timeout", f"{timeout}s"],
            env=dict(os.environ, AURA_TOKEN=token), capture_output=True, text=True, timeout=timeout + 30)
        lines = [ln for ln in out.stdout.splitlines() if ln.startswith("{")]
        if not lines:
            return {"error": f"no report: {out.stdout[-300:]!r} {out.stderr[-300:]!r}", "methods": [], "http": []}
        return json.loads(lines[-1])

    def reply_of(call: dict) -> dict:
        """What the guarded tool answered: the std/api-response the node returned as text."""
        try:
            doc = json.loads(call.get("text") or "")
        except ValueError:
            return {}
        return doc if isinstance(doc, dict) else {}

    print(f"AURA's MCP borders against the official SDK — {aura}")
    try:
        procs.append(subprocess.Popen(
            [aura, "up", "--port", str(port), "--data", data],
            stdout=open(os.path.join(logs, "node.log"), "w"), stderr=subprocess.STDOUT))
        wait("the node to be healthy", lambda: http("GET", base + "/healthz")[0] == 200)
        token = (Path(data) / "node.token").read_text(encoding="utf-8").strip()

        for name, (era, p) in http_servers.items():
            procs.append(subprocess.Popen(
                [interop, "serve-http", "--era", era, "--addr", f"127.0.0.1:{p}"],
                stdout=open(os.path.join(logs, name + ".log"), "w"), stderr=subprocess.STDOUT))
        for name, (_, p) in http_servers.items():
            wait(f"the official {name} server", lambda p=p: http("GET", f"http://127.0.0.1:{p}/ready")[0] == 200)

        servers: dict[str, dict] = {
            name: {"url": f"http://127.0.0.1:{p}/mcp"} for name, (_, p) in http_servers.items()}
        servers["modernstdio"] = {"command": interop, "args": ["serve-stdio", "--era", "modern"]}
        servers["legacystdio"] = {"command": interop, "args": ["serve-stdio", "--era", "legacy"]}
        config = os.path.join(data, "mcp-servers.json")
        Path(config).write_text(json.dumps({"mcpServers": servers}), encoding="utf-8")

        guard_log = os.path.join(logs, "guard.log")
        procs.append(subprocess.Popen(
            [aura, "guard", "--config", config, "--port", str(port), "--trust-annotations"],
            env=dict(os.environ, AURA_TOKEN=token),
            stdout=open(guard_log, "w"), stderr=subprocess.STDOUT))

        def guard_said() -> str:
            return Path(guard_log).read_text(encoding="utf-8", errors="replace")

        def registered() -> set[str]:
            code, raw = http("GET", base + "/v1/skills", token)
            if code != 200:
                return set()
            return {s.get("capability", "") for s in json.loads(raw)}

        want_caps = {f"{'motor' if tool == 'write_note' else 'sensorial'}.mcp.{name}.{tool}"
                     for name in expect for tool in TOOLS}
        try:
            wait("guard to register every tool", lambda: want_caps <= registered(), limit=60)
        except SystemExit:
            pass  # reported below, with what guard said

        # ── aura guard as the client of five official servers ────────
        print("\naura guard, in front of the official SDK's servers")
        said = guard_said()
        for name, version in expect.items():
            line = next((ln for ln in said.splitlines()
                         if "guard: upstream connected" in ln and f"server={name} " in ln), "")
            got = re.search(r"protocol=(\S+)", line)
            handshake = "initialize handshake" in line
            era = "the handshake" if version != MODERN else "no handshake"
            check(f"{name}: guard speaks {version} to it, with {era}",
                  bool(got) and got.group(1) == version and handshake == (version != MODERN),
                  line or "guard never reported connecting to it")
        check("no tool was left out for its header annotations", "tool left out" not in said,
              next((ln for ln in said.splitlines() if "tool left out" in ln), ""))
        missing = sorted(want_caps - registered())
        check(f"all {len(want_caps)} tools are registered, the unannotated ones as motor",
              not missing, f"missing: {missing}")
        if missing:
            print(said[-3000:])
            return 1

        # ── the official client, against the node ────────────────────
        wheres = [{"tool": f"sensorial_mcp_{name}_where", "args": {"body": {"region": "us-west1"}}}
                  for name in expect]
        echo = {"tool": "sensorial_mcp_legacystdio_echo", "args": {"body": {"text": "hola"}}}

        for version in [MODERN] + LEGACY:
            print(f"\nThe official client asks the node for {version}")
            rep = client(version, wheres + [echo], token)
            if rep.get("error"):
                check("the client connected and listed tools", False, rep["error"])
                continue
            check("the node serves the revision asked for", rep.get("negotiated") == version,
                  str(rep.get("negotiated")))
            methods = rep.get("methods", [])
            if version == MODERN:
                check("no handshake crossed the wire",
                      "initialize" not in methods and "notifications/initialized" not in methods
                      and methods[:1] == ["server/discover"], str(methods))
            else:
                check("the handshake came first",
                      methods[:2] == ["initialize", "notifications/initialized"], str(methods))
            tools = rep.get("tools", [])
            want_tools = sorted(c.replace(".", "_") for c in want_caps)
            check("every guarded tool is listed, in a stable order",
                  [t for t in tools if "_mcp_" in t] == want_tools, str(tools))

            calls = {c["tool"]: c for c in rep.get("calls", [])}
            for name, upstream in expect.items():
                c = calls.get(f"sensorial_mcp_{name}_where", {})
                seen = reply_of(c).get("body") or {}
                ok = (not c.get("error") and not c.get("is_error")
                      and seen.get("protocol") == upstream
                      and seen.get("transport") == transport[name]
                      and seen.get("region") == "us-west1"
                      and seen.get("client") == "aura")
                if transport[name] == "http" and upstream == MODERN:
                    ok = ok and (seen.get("session") is False
                                 and seen.get("method_header") == "tools/call"
                                 and seen.get("name_header") == "where"
                                 and seen.get("region_header") == "us-west1")
                elif transport[name] == "http":
                    ok = ok and seen.get("session") is True and seen.get("region_header") == ""
                check(f"a call reaches {name} through the gate, as {upstream}", ok, json.dumps(c)[:400])
            said_back = reply_of(calls.get(echo["tool"], {})).get("body") or {}
            check("and the answer comes back", said_back.get("text") == "hola",
                  json.dumps(calls.get(echo["tool"], {}))[:300])

        # ── an argument that does not fit in a header as it is ───────
        print("\nA marked argument that has to be encoded to travel in a header")
        for label, region in (("non-ASCII", "日本語"), ("leading and trailing spaces", "  us west  "),
                              ("one that looks already encoded", "=?base64?dXM=?=")):
            rep = client(MODERN, [{"tool": "sensorial_mcp_modernhttp_where", "args": {"body": {"region": region}}}], token)
            c = (rep.get("calls") or [{}])[0]
            seen = reply_of(c).get("body") or {}
            wire = "=?base64?" + base64.b64encode(region.encode()).decode() + "?="
            check(f"{label}: the official server accepts it and reads the same value",
                  seen.get("region") == region and seen.get("region_header") == wire,
                  json.dumps(c, ensure_ascii=False)[:400])

        # ── a tool nobody marked read-only waits for a person ────────
        print("\nA tool its server did not mark read-only")

        def pending(tool: str) -> list[dict]:
            code, raw = http("GET", base + "/v1/approvals", token)
            if code != 200:
                return []
            return [a for a in json.loads(raw).get("approvals", []) if a.get("tool") == tool]

        for name, approve in (("modernhttp", True), ("legacystdio", False)):
            tool = f"motor_mcp_{name}_write_note"
            box: dict = {}
            worker = threading.Thread(target=lambda: box.update(rep=client(
                MODERN, [{"tool": tool, "args": {"body": {"text": "nota"}}}], token, timeout=90)))
            worker.start()
            try:
                wait(f"the call to {tool} to be held", lambda: bool(pending(tool)), limit=30)
                held = True
            except SystemExit:
                held = False
            check(f"{name}/write_note is held for approval", held and "rep" not in box)
            for a in pending(tool):
                http("POST", f"{base}/v1/approvals/{a['id']}", token, {"approve": approve})
            worker.join(timeout=120)
            c = (box.get("rep", {}).get("calls") or [{}])[0]
            body = reply_of(c).get("body") or {}
            if approve:
                check("approved, it runs on the official server",
                      body.get("text") == "wrote: nota" and not c.get("is_error"), json.dumps(c)[:400])
            else:
                check("denied, it does not run",
                      "wrote:" not in json.dumps(c) and (c.get("is_error") or "denied" in (c.get("text") or "")),
                      json.dumps(c)[:400])

        # ── a caller that walks away ─────────────────────────────────
        print("\nThe official client walks away from a call that is under way")

        def stopped(name: str) -> int:
            rep = client(MODERN, [{"tool": f"sensorial_mcp_{name}_stopped", "args": {"body": {}}}], token)
            body = reply_of((rep.get("calls") or [{}])[0]).get("body") or {}
            return int(body.get("stopped", -1))

        for name in expect:
            before = stopped(name)
            began = time.monotonic()
            rep = client(MODERN, [{"tool": f"sensorial_mcp_{name}_slow", "args": {"body": {}},
                                   "abandon_after_ms": 1500}], token)
            took = time.monotonic() - began
            c = (rep.get("calls") or [{}])[0]
            how = "a cancellation notice" if (transport[name] == "stdio" or expect[name] != MODERN) \
                else "the dropped connection"
            try:
                wait(f"{name} to be told", lambda: stopped(name) == before + 1, limit=8)
                told = True
            except SystemExit:
                told = False
            check(f"{name}: the server behind the tool is told to stop, by {how}",
                  before >= 0 and bool(c.get("error")) and took < 10 and told,
                  f"stopped before={before} after={stopped(name)} took={took:.1f}s call={json.dumps(c)[:200]}")

        # ── a server that asks for OAuth ─────────────────────────────
        # The door is the official SDK's: its middleware writes the refusal and
        # serves the protected resource metadata. The authorization server
        # behind it is a stand-in (scripts/mcp_interop/protected.go) that
        # enforces what a real one does and approves without a person.
        print("\nA server that asks for OAuth, behind the official SDK's bearer-token door")
        pbase = f"http://127.0.0.1:{port + 4}"
        procs.append(subprocess.Popen(
            [interop, "serve-protected", "--era", "modern", "--addr", f"127.0.0.1:{port + 4}"],
            stdout=open(os.path.join(logs, "protected.log"), "w"), stderr=subprocess.STDOUT))
        wait("the protected server", lambda: http("GET", pbase + "/ready")[0] == 200)
        pconfig = os.path.join(data, "protected.json")
        Path(pconfig).write_text(json.dumps({"mcpServers": {"protected": {"url": pbase + "/mcp"}}}), encoding="utf-8")
        guard_env = dict(os.environ, AURA_TOKEN=token)

        def dry_run() -> tuple[int, str]:
            r = subprocess.run(
                [aura, "guard", "--config", pconfig, "--port", str(port), "--data", data, "--dry-run"],
                env=guard_env, capture_output=True, text=True, timeout=60)
            return r.returncode, r.stdout + r.stderr

        def tally() -> dict:
            code, raw = http("GET", pbase + "/as/stats")
            return json.loads(raw) if code == 200 else {}

        code, out = dry_run()
        check("before anyone logs in, guard says the server wants authorization, and the command that gives it",
              code != 0 and "upstream wants authorization" in out and "unreachable" not in out
              and f"aura guard login --config {pconfig} --server protected" in out, out[-700:])

        login = subprocess.Popen(
            [aura, "guard", "login", "--config", pconfig, "--server", "protected", "--data", data,
             "--no-browser", "--wait", "60s"],
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        said_login, address = "", None
        for line in login.stdout:  # ends by itself if login gives up first
            said_login += line
            found = re.search(r"(http://127\.0\.0\.1:\d+/as/authorize\?\S+)", line)
            if found:
                address = found.group(1)
                break
        check("aura guard login finds the authorization server from the refusal and prints where to authorize",
              bool(address), said_login[-700:])
        page = ""
        if address:
            # The browser: the authorization server approves and redirects to
            # the address login is listening on.
            try:
                with urllib.request.urlopen(address, timeout=20) as r:
                    page = r.read().decode("utf-8", "replace")
            except OSError as e:
                page = f"the browser step failed: {e}"
        said_login += login.stdout.read()
        try:
            login.wait(timeout=90)
        except subprocess.TimeoutExpired:
            login.kill()
        check("the redirect back from the authorization server is accepted", "Authorized" in page, page[:300])
        check("login ends with a token the official server accepts, and says so",
              login.returncode == 0
              and f"the server accepted the token and listed {len(TOOLS)} tool(s)" in said_login,
              said_login[-900:])
        seen_by_as = tally()
        check("it registered itself once, as a native client",
              seen_by_as.get("registrations") == 1 and seen_by_as.get("application_types") == ["native"],
              json.dumps(seen_by_as))
        check("it named the server as the resource, at the authorization endpoint and at the token endpoint",
              seen_by_as.get("authorize_resources") == [pbase + "/mcp"]
              and seen_by_as.get("token_resources") == [pbase + "/mcp"], json.dumps(seen_by_as))
        check("it asked for the scope the refusal named, and for a refresh token where one is offered",
              seen_by_as.get("authorize_scopes") == ["notes:read offline_access"], json.dumps(seen_by_as))
        check("the authorization server had nothing to refuse", not seen_by_as.get("refused"),
              json.dumps(seen_by_as.get("refused")))
        kept = Path(data) / "mcp-oauth.json"
        check("the grant is kept in the data directory, readable by its owner only",
              kept.exists() and (os.name == "nt" or (kept.stat().st_mode & 0o777) == 0o600),
              oct(kept.stat().st_mode) if kept.exists() else "no file")

        guard2_log = os.path.join(logs, "guard-protected.log")
        guard2 = subprocess.Popen(
            [aura, "guard", "--config", pconfig, "--port", str(port), "--data", data, "--trust-annotations"],
            env=guard_env, stdout=open(guard2_log, "w"), stderr=subprocess.STDOUT)
        procs.append(guard2)
        pcaps = {f"{'motor' if tool == 'write_note' else 'sensorial'}.mcp.protected.{tool}" for tool in TOOLS}
        try:
            wait("guard to register the protected server's tools", lambda: pcaps <= registered(), limit=60)
        except SystemExit:
            pass
        check("a guard started after the login registers the protected server's tools",
              pcaps <= registered(), Path(guard2_log).read_text(encoding="utf-8", errors="replace")[-900:])

        def where_protected() -> dict:
            rep = client(MODERN, [{"tool": "sensorial_mcp_protected_where", "args": {"body": {"region": "eu-west1"}}}], token)
            return reply_of((rep.get("calls") or [{}])[0]).get("body") or {}

        seen = where_protected()
        check("a call reaches the protected server through the gate, carrying the token",
              seen.get("protocol") == MODERN and seen.get("region") == "eu-west1"
              and seen.get("region_header") == "eu-west1", json.dumps(seen))

        http("POST", pbase + "/as/expire")
        seen = where_protected()
        seen_by_as = tally()
        check("when the token runs out, the official door refuses it, guard renews it, and the call still works",
              seen.get("region") == "eu-west1" and seen_by_as.get("refreshes") == 1
              and seen_by_as.get("token_resources", [""])[-1] == pbase + "/mcp" and not seen_by_as.get("refused"),
              json.dumps([seen, seen_by_as]))

        guard2.send_signal(signal.SIGTERM)
        try:
            guard2.wait(timeout=15)
        except subprocess.TimeoutExpired:
            guard2.kill()
        r = subprocess.run(
            [aura, "guard", "logout", "--config", pconfig, "--server", "protected", "--data", data],
            capture_output=True, text=True, timeout=30)
        code, out = dry_run()
        check("after aura guard logout, the server is back to wanting authorization",
              r.returncode == 0 and "grant forgotten" in r.stdout
              and code != 0 and "upstream wants authorization" in out, (r.stdout + r.stderr + out)[-700:])

        # ── and none of it without the node's token ──────────────────
        print("\nWithout the node's token")
        for version in (MODERN, LEGACY[0]):
            rep = client(version, [], "not-the-token")
            check(f"a client asking for {version} is refused",
                  bool(rep.get("error")) and "POST 401" in rep.get("http", []) and not rep.get("tools"),
                  json.dumps(rep)[:300])

    finally:
        for p in reversed(procs):
            if p.poll() is None:
                p.send_signal(signal.SIGTERM)
        for p in procs:
            try:
                p.wait(timeout=10)
            except subprocess.TimeoutExpired:
                p.kill()

    if check.failed:
        print(f"\n{len(check.failed)} check(s) failed. Logs in {logs}")
        for name in ("guard.log", "node.log"):
            path = Path(logs) / name
            if path.exists():
                print(f"--- {name} (tail)")
                print(path.read_text(encoding="utf-8", errors="replace")[-2500:])
        return 1
    print("\nEvery check passed.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
