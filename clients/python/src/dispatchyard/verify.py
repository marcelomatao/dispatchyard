"""Checks of a broker's signed answers, as internal/blocker/answer/SPEC.md
gives them: a third implementation of the spec, beside the broker's and the
Go SDK's verifier, that imports nothing of either."""

import hashlib
from dataclasses import dataclass

from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey

from . import _wire
from .errors import BadKey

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
