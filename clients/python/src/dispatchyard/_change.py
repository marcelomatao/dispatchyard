"""The size of the change made by the commits under a lease, read from git:
the agent's own claim, with each count git cannot give left out."""

import subprocess

_HEX = set("0123456789abcdef")


def _git(repo_dir: str, *args: str) -> str | None:
    try:
        res = subprocess.run(["git", "-C", repo_dir, *args], capture_output=True, text=True, timeout=30,
                             check=False)
    except (OSError, subprocess.SubprocessError):
        return None
    return res.stdout.strip() if res.returncode == 0 else None


def head(repo_dir: str) -> str:
    """The commit repo_dir's working copy is on, or "" if it has none."""
    h = _git(repo_dir, "rev-parse", "--verify", "HEAD")
    return h if h and set(h) <= _HEX else ""


def _count(s: str) -> int | None:
    return int(s) if s.isascii() and s.isdigit() else None


def change_since(repo_dir: str, base: str) -> dict | None:
    """The commits made in repo_dir since base, the lines they added and
    removed and the files they touched, or None when nothing can be counted
    (no base, or a history that no longer holds it)."""
    if not base or _git(repo_dir, "merge-base", "--is-ancestor", base, "HEAD") is None:
        return None
    change: dict = {}
    n = _git(repo_dir, "rev-list", "--count", base + "..HEAD")
    if n is not None and _count(n) is not None:
        change["commits"] = _count(n)
    stat = _git(repo_dir, "diff", "--numstat", "--no-renames", base, "HEAD")
    if stat is None:
        return change
    added = removed = files = 0
    lines_known = True
    for line in stat.splitlines():
        f = line.strip().split("\t", 2)
        if len(f) != 3:
            continue
        files += 1
        a, r = _count(f[0]), _count(f[1])
        if a is None or r is None:
            lines_known = False  # a binary file, given as "-"
            continue
        added, removed = added + a, removed + r
    change["files"] = files
    if lines_known:
        change["lines_added"], change["lines_removed"] = added, removed
    return change
