"""The stdio transport: the client starts the broker's command, such as
`dispatchyard mcp --socket <path>`, and speaks MCP on its stdin and stdout,
one JSON-RPC message a line."""

import subprocess
import threading

from . import _mcp
from .errors import ProtocolError, TransportError

MAX_LINE = 4 << 20  # bytes; a result is far smaller


def stdio(command: str, *args: str, stderr=subprocess.DEVNULL):
    """A broker reached by starting command with args, such as
    stdio("dispatchyard", "mcp", "--socket", path). The command is started
    again on each reconnect. stderr is where its log goes: discarded unless
    given, since stdout is the MCP channel."""
    return _Stdio([command, *args], stderr)


class _Stdio:
    def __init__(self, argv, stderr):
        self.argv, self.stderr = argv, stderr
        self.name = "the command " + argv[0]

    def open(self, on_notification):
        return _Conn(self.argv, self.stderr, on_notification)


class _Slot:
    def __init__(self):
        self.done = threading.Event()
        self.msg = None


class _Conn:
    def __init__(self, argv, stderr, on_notification):
        try:
            # The command and its arguments are the agent's own configuration.
            self._proc = subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=stderr)
        except OSError as e:
            raise TransportError(f"dispatchyard: start {argv[0]}: {e}") from e
        self._on_notification = on_notification
        self._mu = threading.Lock()
        self._write_mu = threading.Lock()
        self._pending: dict[int, _Slot] = {}
        self._next_id = 0
        self._closed = False
        threading.Thread(target=self._read, daemon=True, name="dispatchyard-stdio").start()

    def request(self, method: str, params):
        slot = _Slot()
        with self._mu:
            if self._closed:
                raise TransportError("dispatchyard: the broker's command has ended")
            self._next_id += 1
            rid = self._next_id
            self._pending[rid] = slot
        self._send({"jsonrpc": "2.0", "id": rid, "method": method, "params": params})
        slot.done.wait()
        if slot.msg is None:
            raise TransportError("dispatchyard: the broker's command ended before it answered")
        return _mcp.result_of(slot.msg)

    def notify(self, method: str, params) -> None:
        m = {"jsonrpc": "2.0", "method": method}
        if params is not None:
            m["params"] = params
        self._send(m)

    def _send(self, m: dict) -> None:
        try:
            with self._write_mu:
                self._proc.stdin.write(_mcp.encode(m) + b"\n")
                self._proc.stdin.flush()
        except (OSError, ValueError) as e:
            self._end()
            raise TransportError("dispatchyard: the broker's command has ended") from e

    def _read(self) -> None:
        try:
            while line := self._proc.stdout.readline(MAX_LINE):
                if not line.endswith(b"\n") and len(line) >= MAX_LINE:
                    break
                m = _mcp.decode(line)
                kind = _mcp.kind(m)
                if kind == "response":
                    with self._mu:
                        slot = self._pending.pop(m["id"], None) if isinstance(m["id"], int) else None
                    if slot is not None:
                        slot.msg = m
                        slot.done.set()
                elif kind == "notification":
                    self._on_notification(m)
                else:
                    self._send(_mcp.reply_to(m))
        except (ProtocolError, TransportError, OSError, ValueError):
            pass  # the connection ends below; the client reconnects
        finally:
            self._end()
            self._proc.stdout.close()

    def _end(self) -> None:
        """Fail every call still waiting: the connection is gone."""
        with self._mu:
            self._closed = True
            pending, self._pending = self._pending, {}
        for slot in pending.values():
            slot.done.set()

    def close(self) -> None:
        self._end()
        try:
            self._proc.stdin.close()
        except OSError:
            pass
        try:
            self._proc.wait(timeout=2)
        except subprocess.TimeoutExpired:
            self._proc.kill()
            self._proc.wait()
