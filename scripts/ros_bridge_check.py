#!/usr/bin/env python3
"""A real robot graph behind a real node: `aura connect --ros` against ROS 2.

The kernel's tests run the ROS projection against a stand-in bridge written
from what a real one was seen to do. This runs it against the real thing:
rosbridge and turtlesim on ROS 2 Jazzy (scripts/ros_bridge/Dockerfile), the
real `aura` binary, its default policy and its ledger. The turtle is observed
through the node too — its pose is read with the projection's own read
operation — so every claim below is about what passed through the node.

It checks:

  - `aura connect --ros` turns the graph into operations: topics read live,
    everything that acts off, the bridge's and ROS's own plumbing left out, and
    an action whose type rosapi was not asked for listed and not usable;
  - turning on a goal of unknown type is refused, and naming the type fixes it
    without undoing what was already turned on;
  - reading the pose needs nobody; publishing a velocity waits for a person,
    moves the turtle when approved and does not when denied;
  - a message that does not fit its type is not sent, and says why — the real
    bridge would have dropped it without telling anyone;
  - a service call and a goal do what they say, and the goal reports how it
    ended; a goal whose chain is cancelled is cancelled on the robot;
  - every effect is in the ledger under the capability that was gated, and
    `aura verify` accepts the ledger.

    python scripts/ros_bridge_check.py ./kernel/aura ws://127.0.0.1:9090 [--port 9391]

Needs: websockets.
"""
from __future__ import annotations

import argparse
import json
import math
import os
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
import uuid
from pathlib import Path

from websockets.sync.client import connect


class Check:
    def __init__(self) -> None:
        self.failed: list[str] = []

    def __call__(self, name: str, ok: bool, detail: str = "") -> None:
        print(f"  [{'PASS' if ok else 'FAIL'}] {name}" + (f" — {detail}" if detail and not ok else ""))
        if not ok:
            self.failed.append(name)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("binary")
    ap.add_argument("bridge", help="the rosbridge address, ws://host:9090")
    ap.add_argument("--port", type=int, default=9391)
    args = ap.parse_args()

    aura = str(Path(args.binary).resolve())
    base = f"http://localhost:{args.port}"
    data = tempfile.mkdtemp(prefix="aura-ros-")
    check = Check()

    def http(method: str, path: str, body: dict | None = None) -> tuple[int, dict | list]:
        headers = {"Authorization": f"Bearer {token}"} if token else {}
        raw = None
        if body is not None:
            raw = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        try:
            req = urllib.request.Request(base + path, data=raw, headers=headers, method=method)
            with urllib.request.urlopen(req, timeout=120) as r:
                return r.status, json.loads(r.read() or b"{}")
        except urllib.error.HTTPError as e:
            return e.code, json.loads(e.read() or b"{}")
        except OSError:
            return 0, {}

    def cli(*argv: str) -> subprocess.CompletedProcess:
        return subprocess.run([aura, *argv, "--port", str(args.port)], capture_output=True, text=True,
                              timeout=180, env=dict(os.environ, AURA_TOKEN=token))

    def skills() -> dict[str, str]:
        """capability -> type, for everything registered."""
        code, listed = http("GET", "/v1/skills")
        items = listed if isinstance(listed, list) else field(listed, "skills")
        return {s.get("capability"): s.get("type") for s in items} if code == 200 else {}

    def registered(capability: str) -> bool:
        return capability in skills()

    def wait_for(capability: str) -> None:
        end = time.monotonic() + 20
        while time.monotonic() < end and not registered(capability):
            time.sleep(0.1)

    def call(capability: str, payload: dict, approve: bool | None, cancel_after: float = 0) -> dict:
        """One request through a one-node graph. Returns what came back: the
        gate if one was raised, the data replies, and whether it timed out.
        A connection the node closes is reported, not raised."""
        try:
            got = call_once(capability, payload, approve, cancel_after)
        except Exception as e:  # noqa: BLE001 — every failure is a finding here
            got = {"error": f"{type(e).__name__}: {e}"}
        got.setdefault("gate", None)
        got.setdefault("data", [])
        return got

    def call_once(capability: str, payload: dict, approve: bool | None, cancel_after: float) -> dict:
        graph = f"ros-check-{uuid.uuid4().hex[:8]}"
        code, out = http("POST", "/v1/graphs", {
            "ir": "1", "graph_id": graph, "origin": {"kind": "declared"},
            "nodes": [{"ref": "r", "resolve": capability}],
            "edges": [{"from": "client.req", "to": "r.request_in"},
                      {"from": "r.response_out", "to": "client.res"}]})
        if code != 201:
            return {"error": f"graph refused: {code} {out}"}
        got: dict = {"gate": None, "data": [], "timed_out": False}
        ws_url = base.replace("http", "ws") + f"/v1/stream?graph={graph}"
        with connect(ws_url, open_timeout=10, additional_headers={"Authorization": f"Bearer {token}"}) as ws:
            json.loads(ws.recv(timeout=10))  # hello
            root = uuid.uuid4().hex
            ws.send(json.dumps({"v": "1", "id": root, "node": "client", "port": "req", "seq": 1,
                                "idem": root, "schema": "std/api-request@1", "kind": "data",
                                "payload": payload}))
            cancel_at = None
            end = time.monotonic() + 20
            while time.monotonic() < end:
                if cancel_at and time.monotonic() >= cancel_at:
                    ws.send(json.dumps({"v": "1", "id": uuid.uuid4().hex, "cause_id": root, "kind": "cancel"}))
                    cancel_at = None
                    end = time.monotonic() + 2  # nothing more of this chain will come
                try:
                    env = json.loads(ws.recv(timeout=0.2))
                except TimeoutError:
                    continue
                if env["kind"] == "confirm_request":
                    got["gate"] = env
                    if approve is None:
                        return got
                    ws.send(json.dumps({"v": "1", "id": uuid.uuid4().hex, "cause_id": env["id"],
                                        "kind": "confirm_response", "payload": {"approve": approve}}))
                    if not approve:
                        time.sleep(1)
                        return got
                    if cancel_after:
                        cancel_at = time.monotonic() + cancel_after
                elif env["kind"] == "data":
                    got["data"].append(env["payload"])
                    if not cancel_after:
                        return got
            got["timed_out"] = not cancel_after
        return got

    def field(obj, key: str) -> list:
        """A list the node returned under key, or [] when it returned none."""
        return (obj.get(key) if isinstance(obj, dict) else None) or []

    def projected(name: str) -> dict:
        _, listed = http("GET", "/v1/projections")
        return {op["op_id"]: op for p in field(listed, "projections") if p.get("name") == name
                for op in p.get("ops") or []}

    def pose() -> dict:
        r = call("sensorial.ros.turtle.read.turtle1_pose", {"query": {"count": 1}}, None)
        try:
            return r["data"][0]["body"]
        except (KeyError, IndexError, TypeError):
            return {}

    print(f"A real ROS 2 graph behind a real node — {aura} → {args.bridge}")
    node = subprocess.Popen([aura, "up", "--port", str(args.port), "--data", data],
                            stdout=open(os.path.join(data, "node.log"), "w"), stderr=subprocess.STDOUT)
    token = ""
    try:
        end = time.monotonic() + 30
        while time.monotonic() < end and http("GET", "/healthz")[0] != 200:
            time.sleep(0.1)
        token = (Path(data) / "node.token").read_text(encoding="utf-8").strip()

        print("\nConnecting the robot")
        r = cli("connect", "--ros", args.bridge, "--name", "turtle")
        check("aura connect --ros succeeds", r.returncode == 0, r.stderr[-300:])
        print("\n".join("      " + ln for ln in r.stdout.splitlines()))
        ops = projected("turtle")
        check("the pose topic reads live", ops.get("read-turtle1-pose", {}).get("mode") == "live")
        check("the velocity topic can be published to, and that is off",
              ops.get("publish-turtle1-cmd-vel", {}).get("mode") == "disabled")
        check("services and the action are there, and off",
              all(ops.get(i, {}).get("mode") == "disabled"
                  for i in ("call-turtle1-teleport-absolute", "goal-turtle1-rotate-absolute")))
        check("a topic only published to cannot be published to", "publish-turtle1-pose" not in ops)
        check("plumbing is left out", not any(k in i for i in ops
                                             for k in ("rosapi", "parameter", "rosout", "client-count")),
              ", ".join(i for i in ops if "parameter" in i or "rosout" in i))

        r = cli("promote", "turtle", "goal-turtle1-rotate-absolute", "--mode", "live")
        check("a goal of unknown type cannot be turned on", r.returncode != 0 and "--action" in r.stderr, r.stderr)
        cli("promote", "turtle", "publish-turtle1-cmd-vel", "--mode", "live")
        r = cli("connect", "--ros", args.bridge, "--name", "turtle",
                "--action", "/turtle1/rotate_absolute=turtlesim/action/RotateAbsolute")
        ops = projected("turtle")
        check("connecting again naming the type keeps what was turned on",
              ops.get("publish-turtle1-cmd-vel", {}).get("mode") == "live"
              and ops.get("goal-turtle1-rotate-absolute", {}).get("mode") == "disabled")
        for op in ("goal-turtle1-rotate-absolute", "call-turtle1-teleport-absolute"):
            r = cli("promote", "turtle", op, "--mode", "live")
            check(f"{op} can now be turned on", r.returncode == 0, r.stderr)
        for cap in ("sensorial.ros.turtle.read.turtle1_pose", "motor.ros.turtle.publish.turtle1_cmd_vel",
                    "motor.ros.turtle.call.turtle1_teleport_absolute",
                    "motor.ros.turtle.goal.turtle1_rotate_absolute"):
            wait_for(cap)
        have = skills()
        check("each operation turned on is registered as what it is: reads sensorial, acts motor",
              all(have.get(c) == c.split(".")[0] for c in (
                  "sensorial.ros.turtle.read.turtle1_pose", "motor.ros.turtle.publish.turtle1_cmd_vel",
                  "motor.ros.turtle.call.turtle1_teleport_absolute",
                  "motor.ros.turtle.goal.turtle1_rotate_absolute")),
              ", ".join(f"{c}={t}" for c, t in have.items() if ".ros." in c))

        print("\nThrough the gate")
        start = pose()
        check("the pose is read through the node with no gate", "x" in start, str(start))
        tele = call("motor.ros.turtle.call.turtle1_teleport_absolute",
                    {"body": {"x": 3.0, "y": 3.0, "theta": 0.0}}, True)
        check("a service call waits for a person and then runs",
              tele.get("gate") is not None and tele["data"] and tele["data"][0].get("ok") is True, str(tele))
        p = pose()
        check("the turtle is where the service put it",
              abs(p.get("x", 0) - 3) < 0.01 and abs(p.get("y", 0) - 3) < 0.01, str(p))

        held = call("motor.ros.turtle.publish.turtle1_cmd_vel", {"body": {"linear": {"x": 2.0}}}, None)
        time.sleep(1.2)
        p = pose()
        check("a velocity waiting at the gate has not moved the turtle",
              held.get("gate") is not None and abs(p.get("x", 0) - 3) < 0.01, str(p))
        denied = call("motor.ros.turtle.publish.turtle1_cmd_vel", {"body": {"linear": {"x": 2.0}}}, False)
        time.sleep(1.2)
        p = pose()
        check("a denied velocity does not move it", denied.get("gate") is not None and abs(p.get("x", 0) - 3) < 0.01,
              str(p))
        moved = call("motor.ros.turtle.publish.turtle1_cmd_vel", {"body": {"linear": {"x": 2.0}}}, True)
        time.sleep(1.3)
        p = pose()
        check("an approved velocity does", moved["data"] and moved["data"][0].get("ok") is True
              and p.get("x", 0) > 4.5, f"{moved} {p}")

        bad = call("motor.ros.turtle.publish.turtle1_cmd_vel", {"body": {"linear": {"x": "fast"}}}, True)
        err = (bad["data"] or [{}])[0].get("error", "")
        check("a message that does not fit its type is not sent, and says why",
              "not sent" in err and "linear.x" in err, str(bad))

        goal = call("motor.ros.turtle.goal.turtle1_rotate_absolute", {"body": {"theta": 1.0}}, True)
        body = (goal["data"] or [{}])[0]
        check("a goal runs to its end and says it succeeded",
              body.get("ok") is True and (body.get("body") or {}).get("status") == "succeeded", str(goal))
        check("the turtle faces where the goal sent it", abs(pose().get("theta", 9) - 1.0) < 0.05)

        call("motor.ros.turtle.goal.turtle1_rotate_absolute", {"body": {"theta": 2.8}}, True, cancel_after=0.4)
        time.sleep(0.6)
        first = pose().get("theta", 9)
        time.sleep(0.5)
        second = pose().get("theta", 9)
        check("a goal whose chain is cancelled stops on the robot short of where it was going",
              abs(first - 2.8) > 0.3 and abs(first - second) < 0.001, f"{first} then {second}")

        print("\nThe record")
        _, ledger = http("GET", "/v1/ledger")
        entries = [(e.get("capability"), e.get("outcome")) for e in field(ledger, "entries")]
        want = [("motor.ros.turtle.call.turtle1_teleport_absolute", "delivered"),
                ("motor.ros.turtle.publish.turtle1_cmd_vel", "denied"),
                ("motor.ros.turtle.publish.turtle1_cmd_vel", "delivered"),
                ("motor.ros.turtle.publish.turtle1_cmd_vel", "delivered"),
                ("motor.ros.turtle.goal.turtle1_rotate_absolute", "delivered"),
                ("motor.ros.turtle.goal.turtle1_rotate_absolute", "delivered")]
        check("every effect is sealed under the capability that was gated", entries == want,
              f"{entries}")
        check("no read was sealed as an effect", not any(c.startswith("sensorial.") for c, _ in entries))
        v = subprocess.run([aura, "verify", "--data", data], capture_output=True, text=True, timeout=60)
        check("aura verify accepts the ledger", v.returncode == 0, v.stdout[-300:] + v.stderr[-300:])
    finally:
        node.terminate()
        try:
            node.wait(timeout=10)
        except subprocess.TimeoutExpired:
            node.kill()

    print()
    if check.failed:
        print(f"{len(check.failed)} check(s) failed. The node's log is in {data}/node.log")
        return 1
    print("Every check passed.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
