"""Checks of a broker's signed answers, as internal/blocker/answer/SPEC.md
gives them: a third implementation of the spec, beside the broker's and the
Go SDK's verifier, that imports nothing of either."""

import hashlib
from dataclasses import dataclass

from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey

from . import _wire
from .errors import CHANGED_BLOCKER, MALFORMED, AnswerRefused, BadKey

PUBLIC_KEY_SIZE = 32


def key_id(public_key: bytes) -> str:
    """The id of a raw 32-byte public key: "ak_" and the first 12 bytes of
    its SHA-256 hash, in lower-case hex."""
    return "ak_" + hashlib.sha256(public_key).digest()[:12].hex()


@dataclass(frozen=True)
class Key:
    """A broker's answer-signing public key and its id, as the agent's
    configuration pins them."""

    id: str
    public_key: bytes


def parse_key(id: str, public_key: str) -> Key:
    """The key with id and the public key in standard base64, as a
    configuration file holds them. Keys checks that id is the key's."""
    raw = _wire.std_b64decode(public_key)
    if raw is None:
        raise BadKey(f"dispatchyard: key {id!r} is not standard base64")
    return Key(id=id, public_key=raw)


class Keys:
    """The set of broker keys an agent trusts, by id.

    It recomputes each key's id and refuses (BadKey) a key that is not 32
    bytes or whose id is not its own, so an id can never name another key.
    """

    def __init__(self, keys=()):
        self._keys: dict[str, Ed25519PublicKey] = {}
        for k in keys:
            if not isinstance(k.public_key, bytes) or len(k.public_key) != PUBLIC_KEY_SIZE:
                raise BadKey(f"dispatchyard: key {k.id!r} is not {PUBLIC_KEY_SIZE} bytes")
            if key_id(k.public_key) != k.id:
                raise BadKey(f"dispatchyard: {k.id!r} is not the id of its key")
            try:
                self._keys[k.id] = Ed25519PublicKey.from_public_bytes(k.public_key)
            except ValueError as e:
                raise BadKey(f"dispatchyard: key {k.id!r} is not an Ed25519 key") from e

    def __len__(self) -> int:
        return len(self._keys)

    def lookup(self, id: str) -> Ed25519PublicKey | None:
        return self._keys.get(id)


# The limits of a broker's copy of a blocker, as version 2 of
# wait_for_answer's output schema sets them.
_MAX_CUSTOMER = 1024  # characters
_MAX_COPY_TEXT = 262144  # characters; masking can make a text longer
_MAX_TIME = 64  # characters
_MAX_OPTIONS = 10
_MAX_EVIDENCE = 20
_LEVELS = ("A", "B", "C", "D")
_HEX = frozenset("0123456789abcdef")
_BLOCKER_FIELDS = frozenset(("customer", "level", "question", "options", "holds_up", "evidence", "fingerprint"))
_EVIDENCE_FIELDS = frozenset(("seen_at", "text", "source"))


def _refuse(verdict: str, detail: str) -> AnswerRefused:
    return AnswerRefused(verdict, detail)


def _absent(v) -> bool:
    return v is None or v == ""


def check_blocker(blocker_id: str, copy: dict) -> bytes:
    """Check the broker's copy of blocker blocker_id, the blocker object of
    wait_for_answer's output version 2: refuse one not in its schema's form
    (malformed) and one whose content does not have the fingerprint it gives
    (changed_blocker). Return the fingerprint's 32 bytes."""
    seen = _check_copy_form(copy)
    out = bytearray()
    _wire.put_str(out, "dispatchyard blocker fingerprint v1")
    for s in (blocker_id, copy["customer"], copy["level"], copy["question"], copy["holds_up"]):
        _wire.put_str(out, s)
    options = copy.get("options") or []
    _wire.put_count(out, len(options))
    for o in options:
        _wire.put_str(out, o)
    evidence = copy.get("evidence") or []
    _wire.put_count(out, len(evidence))
    for ns, ev in zip(seen, evidence):
        _wire.put_time(out, ns)
        _wire.put_str(out, ev["text"])
        _wire.put_str(out, ev.get("source") or "")
    fp = hashlib.sha256(out).digest()
    if fp.hex() != copy["fingerprint"]:
        raise _refuse(CHANGED_BLOCKER, "the copy's content does not have the fingerprint it gives")
    return fp


def _check_copy_form(b) -> list[int]:
    """Check the copy's form and return its evidence times."""
    if not isinstance(b, dict) or not _BLOCKER_FIELDS.issuperset(b):
        raise _refuse(MALFORMED, "blocker fields")
    options, evidence, fp = b.get("options"), b.get("evidence"), b.get("fingerprint")
    if b.get("level") not in _LEVELS:
        raise _refuse(MALFORMED, "blocker level")
    for field, most in (("customer", _MAX_CUSTOMER), ("question", _MAX_COPY_TEXT), ("holds_up", _MAX_COPY_TEXT)):
        if not _wire.valid_text(b.get(field), most):
            raise _refuse(MALFORMED, "blocker " + field)
    if options is not None and (not isinstance(options, list) or not 0 < len(options) <= _MAX_OPTIONS):
        raise _refuse(MALFORMED, "blocker options")
    if evidence is not None and (not isinstance(evidence, list) or len(evidence) > _MAX_EVIDENCE):
        raise _refuse(MALFORMED, "blocker evidence")
    if not isinstance(fp, str) or len(fp) != 64 or not _HEX.issuperset(fp):
        raise _refuse(MALFORMED, "blocker fingerprint")
    for i, o in enumerate(options or []):
        if not _wire.valid_text(o, _MAX_COPY_TEXT):
            raise _refuse(MALFORMED, f"blocker option {i}")
    seen = []
    for i, ev in enumerate(evidence or []):
        if not isinstance(ev, dict) or not _EVIDENCE_FIELDS.issuperset(ev):
            raise _refuse(MALFORMED, f"blocker evidence {i} fields")
        ns = _wire.parse_rfc3339(ev.get("seen_at"))
        if ns is None or len(ev["seen_at"]) > _MAX_TIME:
            raise _refuse(MALFORMED, f"blocker evidence {i} seen_at")
        if not _wire.valid_text(ev.get("text"), _MAX_COPY_TEXT):
            raise _refuse(MALFORMED, f"blocker evidence {i} text")
        if not _absent(ev.get("source")) and not _wire.valid_text(ev["source"], _MAX_COPY_TEXT):
            raise _refuse(MALFORMED, f"blocker evidence {i} source")
        seen.append(ns)
    return seen

