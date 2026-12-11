"""A handler can read the receipt of the effect it is carrying out.

    cd sdk/python && PYTHONPATH=src python -m unittest test_receipt -v
"""
import unittest

from aura import Context, Envelope, Skill

MANIFEST = {
    "id": "acme/motor/valve", "version": "1.0.0", "protocol": "1",
    "name": "valve", "description": "test", "capability": "motor.valve.open",
    "type": "motor", "format": "source",
    "ports": {"ingress": [{"name": "text_in", "schema": "std/text@1"}],
              "egress": [{"name": "text_out", "schema": "std/text@1"}]},
}

RECEIPT = "sha256:" + "ab" * 32


def delivered(**extra) -> dict:
    """A delivery as the kernel puts it on the wire."""
    return {"v": "1", "id": "e1", "kind": "data", "session": "s1", "node": "valve",
            "port": "text_in", "idem": "i1", "schema": "std/text@1",
            "payload": {"text": "open"}, **extra}


class Receipt(unittest.TestCase):
    def setUp(self):
        self.skill = Skill(manifest=MANIFEST, token="")

    def test_a_sealed_effect_carries_its_receipt_to_the_handler(self):
        ctx = Context(self.skill, Envelope.from_wire(delivered(receipt=RECEIPT)))
        self.assertEqual(ctx.receipt, RECEIPT)

    def test_a_delivery_that_is_no_effect_has_none(self):
        ctx = Context(self.skill, Envelope.from_wire(delivered()))
        self.assertEqual(ctx.receipt, "")
        self.assertFalse(ctx.receipt)

    def test_it_cannot_be_set_from_a_handler(self):
        ctx = Context(self.skill, Envelope.from_wire(delivered(receipt=RECEIPT)))
        with self.assertRaises(AttributeError):
            ctx.receipt = "sha256:forged"  # type: ignore[misc]


if __name__ == "__main__":
    unittest.main()
