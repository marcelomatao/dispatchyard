"""The byte-level pieces of SPEC.md, read strictly: one written form each."""

import base64
import re

_STD_B64 = re.compile(r"[A-Za-z0-9+/]*={0,2}\Z")


def std_b64decode(s: object) -> bytes | None:
    """Decode standard base64 with its padding, or return None for any
    other form: line breaks, missing or misplaced padding, other alphabets,
    or bits left over in the last character."""
    if not isinstance(s, str) or len(s) % 4 or not _STD_B64.match(s):
        return None
    try:
        raw = base64.b64decode(s, validate=True)
    except ValueError:
        return None
    return raw if base64.b64encode(raw).decode("ascii") == s else None
