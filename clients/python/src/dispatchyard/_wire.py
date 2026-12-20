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


def put_str(out: bytearray, s: str | bytes) -> None:
    """str(s): its length in bytes as 4 bytes big-endian, then its bytes."""
    b = s.encode("utf-8") if isinstance(s, str) else s
    out += len(b).to_bytes(4, "big")
    out += b


def put_count(out: bytearray, n: int) -> None:
    out += n.to_bytes(4, "big")


def put_time(out: bytearray, ns: int) -> None:
    """time(t): whole seconds since the epoch as 8 bytes big-endian two's
    complement, then the nanoseconds within that second as 4 bytes."""
    secs, nanos = divmod(ns, 1_000_000_000)
    out += secs.to_bytes(8, "big", signed=True)
    out += nanos.to_bytes(4, "big")


def valid_text(s: object, most: int) -> bool:
    """Whether s is text of 1 to most characters (code points) that UTF-8
    can carry: a lone surrogate, which JSON can spell, cannot."""
    if not isinstance(s, str) or not 0 < len(s) <= most:
        return False
    try:
        s.encode("utf-8")
    except UnicodeEncodeError:
        return False
    return True


# RFC 3339, in its one strict form: upper-case T and Z, two-digit fields, a
# fraction of 1 to 9 digits, an offset of hours and minutes. Go's parser
# also takes some looser spellings; this one takes none of them.
_RFC3339 = re.compile(
    r"(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?"
    r"(?:Z|([+-])(\d{2}):(\d{2}))\Z", re.ASCII)
_DAYS = (31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31)


def _days_from_civil(y: int, m: int, d: int) -> int:
    """Days since 1970-01-01 of a proleptic Gregorian date."""
    y -= m <= 2
    era = y // 400
    yoe = y - era * 400
    doy = (153 * (m + (-3 if m > 2 else 9)) + 2) // 5 + d - 1
    doe = yoe * 365 + yoe // 4 - yoe // 100 + doy
    return era * 146097 + doe - 719468


def parse_rfc3339(s: object) -> int | None:
    """The instant s names, in nanoseconds since the epoch, keeping every
    digit of its fraction; None for anything that is not RFC 3339."""
    m = _RFC3339.match(s) if isinstance(s, str) else None
    if m is None:
        return None
    y, mo, d, h, mi, sec = (int(g) for g in m.group(1, 2, 3, 4, 5, 6))
    leap = y % 4 == 0 and (y % 100 != 0 or y % 400 == 0)
    if not 1 <= mo <= 12 or not 1 <= d <= _DAYS[mo - 1] + (mo == 2 and leap):
        return None
    if h > 23 or mi > 59 or sec > 59:
        return None
    offset = 0
    if m.group(8):
        oh, om = int(m.group(9)), int(m.group(10))
        if oh > 23 or om > 59:
            return None
        offset = (oh * 60 + om) * 60 * (1 if m.group(8) == "+" else -1)
    nanos = int((m.group(7) or "").ljust(9, "0"))
    secs = _days_from_civil(y, mo, d) * 86400 + h * 3600 + mi * 60 + sec - offset
    return secs * 1_000_000_000 + nanos


def parse_answer_time(s: object) -> int | None:
    """An answer's time, in the one form SPEC.md allows: RFC 3339 in UTC
    with whole seconds and a Z, 20 characters."""
    if not isinstance(s, str) or len(s) != 20 or s[-1] != "Z" or "." in s:
        return None
    return parse_rfc3339(s)


_URL_B64 = re.compile(r"[A-Za-z0-9_-]*\Z")


def url_b64decode(s: str) -> bytes | None:
    """Decode base64url without padding (RFC 4648 section 5), or return None
    for any other form: padding, line breaks, the standard alphabet, or
    bits left over in the last character."""
    if not _URL_B64.match(s) or len(s) % 4 == 1:
        return None
    raw = base64.urlsafe_b64decode(s + "=" * (-len(s) % 4))
    return raw if base64.urlsafe_b64encode(raw).rstrip(b"=").decode("ascii") == s else None


def get_strs(b: bytes, n: int) -> list[bytes] | None:
    """Read exactly n length-prefixed strings that fill b, or None."""
    out, pos = [], 0
    for _ in range(n):
        if len(b) - pos < 4:
            return None
        size = int.from_bytes(b[pos:pos + 4], "big")
        pos += 4
        if size > len(b) - pos:
            return None
        out.append(b[pos:pos + size])
        pos += size
    return out if pos == len(b) else None
