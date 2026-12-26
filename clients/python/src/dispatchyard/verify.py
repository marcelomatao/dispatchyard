"""Checks of a broker's signed answers, as internal/blocker/answer/SPEC.md
gives them: a third implementation of the spec, beside the broker's and the
Go SDK's verifier, that imports nothing of either."""

import datetime
import hashlib
import re
from dataclasses import dataclass

from cryptography.exceptions import InvalidSignature
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey

from . import _wire
from .errors import (
    BAD_SIGNATURE, CHANGED_BLOCKER, EXPIRED, INVALID, MALFORMED, NOT_ALLOWED, NOT_YET_VALID,
    OTHER_BLOCKER, UNKNOWN_KEY, AnswerRefused, BadKey,
)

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
_MARKER = re.compile(r"\[masked:[a-z0-9-]+\]")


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


def check_raised(raised: dict, copy: dict) -> None:
    """Check that the broker's copy of a blocker is what the agent raised,
    the arguments of its raise_blocker call, apart from the secrets the
    broker masked; refuse it as changed_blocker otherwise. Call
    check_blocker on the copy first.

    The copy must have the same level, the same options and evidence in the
    same order, each evidence time the same instant, and each text the same
    except where a marker [masked:<kind>] stands for one or more characters
    of what was raised. The agent cannot tell from a marker what it hid, so
    this catches a copy that says something else, not a broker that masks
    too much.
    """
    r_opts, b_opts = raised.get("options") or [], copy.get("options") or []
    r_ev, b_ev = raised.get("evidence") or [], copy.get("evidence") or []
    if raised.get("level") != copy["level"]:
        raise _refuse(CHANGED_BLOCKER, "the copy's level is not the level raised")
    if not _matches_masked(raised.get("question"), copy["question"]):
        raise _refuse(CHANGED_BLOCKER, "the copy's question is not the question raised")
    if not _matches_masked(raised.get("holds_up"), copy["holds_up"]):
        raise _refuse(CHANGED_BLOCKER, "the copy's holds_up is not what was raised")
    if len(r_opts) != len(b_opts):
        raise _refuse(CHANGED_BLOCKER, "the copy has another number of options")
    if len(r_ev) != len(b_ev):
        raise _refuse(CHANGED_BLOCKER, "the copy has another number of evidence items")
    for i, (r, b) in enumerate(zip(r_opts, b_opts)):
        if not _matches_masked(r, b):
            raise _refuse(CHANGED_BLOCKER, f"the copy's option {i} is not the option raised")
    for i, (r, b) in enumerate(zip(r_ev, b_ev)):
        at = _wire.parse_rfc3339(r.get("seen_at"))
        if at is None:
            raise _refuse(CHANGED_BLOCKER, f"evidence {i} was raised with a time that is not RFC 3339")
        if at != _wire.parse_rfc3339(b.get("seen_at")):
            raise _refuse(CHANGED_BLOCKER, f"the copy's evidence {i} was seen at another time")
        if not _matches_masked(r.get("text"), b.get("text")):
            raise _refuse(CHANGED_BLOCKER, f"the copy's evidence {i} text is not what was raised")
        r_src, b_src = r.get("source") or "", b.get("source") or ""
        if (r_src == "") != (b_src == "") or not _matches_masked(r_src, b_src):
            raise _refuse(CHANGED_BLOCKER, f"the copy's evidence {i} source is not what was raised")


def _matches_masked(raised, recorded) -> bool:
    """Whether recorded is raised with zero or more parts of one or more
    characters each replaced by a marker. Each marker stands for any text,
    so taking each literal part at its leftmost place after the one before
    finds a match whenever there is one."""
    if not isinstance(raised, str) or not isinstance(recorded, str):
        return False
    parts = _MARKER.split(recorded)
    if len(parts) == 1:
        return raised == recorded
    if not raised.startswith(parts[0]):
        return False
    pos = len(parts[0])
    for p in parts[1:-1]:
        # The marker before p stands for at least one character.
        i = raised.find(p, pos + 1)
        if i < 0:
            return False
        pos = i + len(p)
    last = parts[-1]
    return len(raised) - len(last) >= pos + 1 and raised.endswith(last)


# The limits of an answer, as SPEC.md and the output schema set them.
_MAX_OPTION = 200  # characters
_MAX_TEXT = 4000  # characters
_MAX_NAME, _MAX_NAME_SIZE = 256, 1000  # characters, bytes
_MAX_ISSUER = 512  # characters and bytes
_MAX_SUBJECT = 255  # characters and bytes
_MAX_BLOCKER_ID, _MAX_CUSTOMER_SIZE = 128, 1024  # bytes
_MAX_TOKEN = 4096
_TOKEN_PREFIX = "dya1."
_ANSWER_FIELDS = frozenset(("option", "text", "level", "answered_by", "answered_at", "expires_at", "signature"))
_KEY_ID = re.compile(r"ak_[0-9a-f]{24}\Z", re.ASCII)
_SECOND = 1_000_000_000
_MAX_SKEW = 60 * _SECOND
_MAX_TTL = 7 * 86400 * _SECOND
_ZERO_TIME = _wire.parse_rfc3339("0001-01-01T00:00:00Z")  # Go's zero time, never a sign-in
_PERSON, _AGENT, _RULE, _MODEL = b"person", b"agent", b"rule", b"judgment"
_METHODS = {_PERSON: (b"oidc", b"local-socket"), _AGENT: (b"agent-token",),
            _RULE: (b"confirmed-rule",), _MODEL: (b"checked-proposal",)}
_ALL_METHODS = frozenset(m for ms in _METHODS.values() for m in ms)
# The levels each kind may answer, fixed in the broker's code; the last is
# the highest it may hold.
_MAY = {_PERSON: "ABCD", _AGENT: "C", _RULE: "A", _MODEL: "AB"}


@dataclass(frozen=True)
class Answerer:
    """Who answered, as the broker signed it."""

    kind: str  # "person", "agent", "rule" or "judgment", the broker's model
    issuer: str  # an OpenID Connect issuer, "local", an agent token's issuer, or "dispatchyard"
    subject: str  # their subject there
    max_level: str  # the highest level they could answer, "A" to "D"


@dataclass(frozen=True)
class Verified:
    """An answer that passed every check: the agent may act on it. signature
    is the answer's token, the same for every delivery of the one answer; an
    agent that remembers it acts on the answer at most once. Times are the
    strings the broker signed."""

    blocker_id: str
    customer: str
    level: str
    option: str
    text: str
    answered_by: str
    answerer: Answerer
    sign_in_method: str
    sign_in_at: str
    answered_at: str
    expires_at: str
    key_id: str
    signature: str


def check_answer(blocker_id: str, copy: dict, answer: dict, now, keys: Keys) -> Verified:
    """Check answer, the answer object of wait_for_answer's output, to blocker
    blocker_id whose broker's copy is copy, at the agent's time now (an aware
    datetime, or nanoseconds since the epoch), trusting keys only.

    Return it only when every step of SPEC.md's "Checking an answer" passes;
    otherwise raise AnswerRefused naming the first that fails. The signature
    is checked over blocker_id, the copy's customer and the fingerprint
    computed from the copy, never the ones the token carries. The caller
    checks separately that the copy is what it raised (check_raised).
    """
    now_ns = _ns(now)
    fp = check_blocker(blocker_id, copy)
    a, tk = _parse(answer)
    pub = keys.lookup(tk["key_id"].decode("ascii"))
    level = a["level"]
    if pub is None:
        raise _refuse(UNKNOWN_KEY, "key " + tk["key_id"].decode("ascii"))
    if tk["blocker_id"] != blocker_id.encode("utf-8") or tk["customer"] != copy["customer"].encode("utf-8"):
        raise _refuse(OTHER_BLOCKER, "the answer names another blocker or customer")
    if tk["fingerprint"] != fp:
        raise _refuse(CHANGED_BLOCKER, "the answer is to another version of the blocker")
    try:
        pub.verify(tk["signature"], _signed_bytes(blocker_id, copy["customer"], fp, a, tk))
    except InvalidSignature:
        raise _refuse(BAD_SIGNATURE, "key " + tk["key_id"].decode("ascii")) from None
    kind, max_level = tk["kind"], tk["max_level"].decode("ascii")
    if level != copy["level"] or not _may_answer(kind, max_level, level):
        raise _refuse(NOT_ALLOWED, f"a {kind.decode()} up to level {max_level}, at level {level} "
                                   f"of a level {copy['level']} blocker")
    _check_rules(copy, a, tk)
    if tk["answered_at"] - now_ns > _MAX_SKEW:
        raise _refuse(NOT_YET_VALID, "answered at " + a["answered_at"])
    if now_ns >= tk["expires_at"]:
        raise _refuse(EXPIRED, "at " + a["expires_at"])
    return Verified(
        blocker_id=blocker_id, customer=copy["customer"], level=level, option=a["option"], text=a["text"],
        answered_by=a["answered_by"],
        answerer=Answerer(kind=kind.decode(), issuer=tk["issuer"].decode(), subject=tk["subject"].decode(),
                          max_level=max_level),
        sign_in_method=tk["method"].decode(), sign_in_at=tk["sign_in_raw"].decode(),
        answered_at=a["answered_at"], expires_at=a["expires_at"],
        key_id=tk["key_id"].decode("ascii"), signature=a["signature"])


def _ns(now) -> int:
    if isinstance(now, int) and not isinstance(now, bool):
        return now
    if isinstance(now, datetime.datetime) and now.tzinfo is not None:
        return (now - _EPOCH) // datetime.timedelta(microseconds=1) * 1000
    raise TypeError("now must be an aware datetime or nanoseconds since the epoch")


_EPOCH = datetime.datetime(1970, 1, 1, tzinfo=datetime.timezone.utc)


def _parse(answer) -> tuple[dict, dict]:
    """Read the answer and its token in the exact form SPEC.md gives,
    refusing anything else as malformed."""
    if not isinstance(answer, dict) or not _ANSWER_FIELDS.issuperset(answer):
        raise _refuse(MALFORMED, "answer fields")
    a = {f: answer.get(f) for f in _ANSWER_FIELDS}
    for f in ("option", "text"):
        a[f] = "" if a[f] is None else a[f]
    if a["level"] not in _LEVELS:
        raise _refuse(MALFORMED, "level")
    if (a["option"] == "" and a["text"] == "") or not isinstance(a["option"], str) or \
            not isinstance(a["text"], str) or (a["option"] and not _wire.valid_text(a["option"], _MAX_OPTION)) or \
            (a["text"] and not _wire.valid_text(a["text"], _MAX_TEXT)):
        raise _refuse(MALFORMED, "option or text")
    if not _wire.valid_text(a["answered_by"], _MAX_NAME) or len(a["answered_by"].encode()) > _MAX_NAME_SIZE:
        raise _refuse(MALFORMED, "answered_by")
    tk = {"answered_at": _wire.parse_answer_time(a["answered_at"]),
          "expires_at": _wire.parse_answer_time(a["expires_at"])}
    if tk["answered_at"] is None:
        raise _refuse(MALFORMED, "answered_at")
    if tk["expires_at"] is None:
        raise _refuse(MALFORMED, "expires_at")
    sig = a["signature"]
    if not isinstance(sig, str) or not sig.startswith(_TOKEN_PREFIX) or len(sig) > _MAX_TOKEN:
        raise _refuse(MALFORMED, "signature is not a dya1 token of at most 4096 characters")
    payload = _wire.url_b64decode(sig[len(_TOKEN_PREFIX):])
    if payload is None:
        raise _refuse(MALFORMED, "signature is not unpadded base64url")
    f = _wire.get_strs(payload, 11)
    if f is None:
        raise _refuse(MALFORMED, "signature token is cut short or has bytes after its fields")
    names = ("key_id", "blocker_id", "customer", "fingerprint", "kind", "issuer", "subject",
             "max_level", "method", "sign_in_raw", "signature")
    tk.update(zip(names, f))
    tk["sign_in_at"] = _wire.parse_answer_time(_ascii(tk["sign_in_raw"]))
    if tk["sign_in_at"] is None:
        raise _refuse(MALFORMED, "sign-in time")
    if not _KEY_ID.match(_ascii(tk["key_id"])):
        raise _refuse(MALFORMED, "key id")
    if not 0 < len(tk["blocker_id"]) <= _MAX_BLOCKER_ID or not 0 < len(tk["customer"]) <= _MAX_CUSTOMER_SIZE:
        raise _refuse(MALFORMED, "blocker id or customer")
    if len(tk["fingerprint"]) != 32 or len(tk["signature"]) != 64:
        raise _refuse(MALFORMED, "fingerprint or signature size")
    if tk["kind"] not in _METHODS or _ascii(tk["max_level"]) not in _LEVELS or \
            tk["method"] not in _ALL_METHODS:
        raise _refuse(MALFORMED, "answerer kind, level or sign-in method")
    for field, most in (("issuer", _MAX_ISSUER), ("subject", _MAX_SUBJECT)):
        if len(tk[field]) > most or not _wire.valid_text(_utf8(tk[field]), most):
            raise _refuse(MALFORMED, "answerer issuer or subject")
    return a, tk


def _ascii(b: bytes) -> str:
    return b.decode("ascii", "replace")


def _utf8(b: bytes) -> str | None:
    try:
        return b.decode("utf-8")
    except UnicodeDecodeError:
        return None


def _signed_bytes(blocker_id: str, customer: str, fp: bytes, a: dict, tk: dict) -> bytes:
    """The bytes SPEC.md says the broker signs, built from the agent's own
    blocker id, customer and fingerprint."""
    out = bytearray()
    for s in ("dispatchyard answer signature v1", tk["key_id"], blocker_id, customer, fp, a["level"],
              a["option"], a["text"], a["answered_by"], tk["kind"], tk["issuer"], tk["subject"],
              tk["max_level"], tk["method"], tk["sign_in_raw"], a["answered_at"], a["expires_at"]):
        _wire.put_str(out, s)
    return bytes(out)


def _may_answer(kind: bytes, up_to: str, level: str) -> bool:
    """Whether an answerer of kind whose highest level is up_to may answer
    level: its kind may, and its highest level is no higher than its kind
    may hold and at least the level. Levels compare as letters."""
    return level in _MAY[kind] and up_to <= _MAY[kind][-1] and level <= up_to


def _check_rules(copy: dict, a: dict, tk: dict) -> None:
    """The rules the broker signs by, so an answer it should never have
    signed is refused all the same."""
    if tk["method"] not in _METHODS[tk["kind"]]:
        raise _refuse(INVALID, f"a {tk['kind'].decode()} may not sign in by {tk['method'].decode()}")
    if tk["sign_in_at"] == _ZERO_TIME or tk["sign_in_at"] - tk["answered_at"] > _MAX_SKEW:
        raise _refuse(INVALID, "the sign-in is after the answer")
    if a["option"] and a["option"] not in (copy.get("options") or []):
        raise _refuse(INVALID, "the option is not one the blocker offers")
    ttl = tk["expires_at"] - tk["answered_at"]
    if ttl < _SECOND or ttl > _MAX_TTL:
        raise _refuse(INVALID, f"the answer holds for {ttl // _SECOND}s")
