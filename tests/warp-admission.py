#!/usr/bin/env python3
"""Loopback regression for #44. Run with Python 3, Go, OpenSSL and ss on Linux."""

import http.client
import json
import os
from pathlib import Path
import shutil
import socket
import ssl
import subprocess
import tempfile
import threading
import time


def wait_for(predicate, timeout=12):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if predicate():
            return
        time.sleep(0.025)
    raise AssertionError("timed out waiting for " + predicate.__name__)


def receive(conn, size):
    data = conn.recv(size, socket.MSG_WAITALL)
    if len(data) != size:
        raise EOFError("proxy closed before completing handshake")
    return data


def engine(root, args):
    """Serve synthetic trace, reachability and client traffic entirely locally."""
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    ctx.load_cert_chain(root / "cert", root / "key")
    pid = str(os.getpid())

    def handle(conn):
        with conn:
            conn.settimeout(8)
            receive(conn, 3)
            conn.sendall(b"\x05\x00")
            head = receive(conn, 4)
            if head[1] != 1:
                return
            addr = receive(conn, 4 if head[3] == 1 else receive(conn, 1)[0])
            port = int.from_bytes(receive(conn, 2), "big")
            conn.sendall(b"\x05\x00\x00\x01" + bytes(6))
            if port == 8080:
                conn.settimeout(None)
                while chunk := conn.recv(65536):
                    conn.sendall(chunk)
                return
            client = addr == socket.inet_aton("192.0.2.1")
            if not client and (root / "blocked").read_text() == pid:
                time.sleep(0.12)  # Allow relay progress within each failed probe.
                return
            with ctx.wrap_socket(conn, server_side=True) as tls:
                if not tls.recv(4096):
                    return
                if client:
                    tls.sendall(f"HTTP/1.1 204 No Content\r\nX-Worker: {pid}\r\nConnection: close\r\n\r\n".encode())
                else:
                    body = b"warp=on\nloc=SE\nip=192.0.2.10\n"
                    tls.sendall(b"HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: "
                                + str(len(body)).encode() + b"\r\n\r\n" + body)

    addr = args[args.index("--bind") + 1].split(":")
    with socket.socket() as listener:
        listener.bind((addr[0], int(addr[1])))
        listener.listen()
        with (root / "pids").open("a") as f:
            print(pid, file=f)
        if (root / "pause").exists():
            wait_for(lambda: not (root / "pause").exists())
        while True:
            conn, _ = listener.accept()
            threading.Thread(target=handle, args=(conn,), daemon=True).start()


def exercise(root, manager, port):
    def pids():
        return (root / "pids").read_text().split()

    def status():
        assert manager.poll() is None
        return json.loads((root / "lab/warp-status.json").read_text())

    def connect(target):
        conn = socket.create_connection(("127.0.0.1", port), 3)
        conn.sendall(b"\x05\x01\x00")
        assert receive(conn, 2) == b"\x05\x00"
        conn.sendall(b"\x05\x01\x00\x01" + socket.inet_aton("192.0.2.1")
                     + target.to_bytes(2, "big"))
        assert receive(conn, 10)[1] == 0
        return conn

    def ping():
        ctx = ssl.create_default_context(cafile=root / "cert")
        with connect(443) as raw, ctx.wrap_socket(raw, server_hostname="192.0.2.1") as tls:
            tls.sendall(b"GET /generate_204 HTTP/1.1\r\nHost: 192.0.2.1\r\n\r\n")
            with http.client.HTTPResponse(tls) as response:
                response.begin()
                assert response.status == 204
                return response.getheader("X-Worker")

    def echo(conn):
        conn.sendall(b"data")
        assert receive(conn, 4) == b"data"

    wait_for(lambda: (root / "lab/warp-status.json").exists() and status()["State"] == "connected")
    ping()
    original = pids()[0]
    with connect(8080) as live:
        echo(live)
        (root / "pause").touch()
        (root / "blocked").write_text(original)

        def transferred():
            echo(live)
            return (root / "log").read_text().count("partial=false silent=false") >= 2

        wait_for(transferred)
        # Stop sending. After a silent confirmation, hold the candidate
        # halfway through bootstrap and test a brand new HTTPS client.
        wait_for(lambda: len(pids()) == 2)
        assert status()["State"] == "reconnecting" and status()["SetupPending"]
        checkpoint = status()["Checked"]
        ping()
        echo(live)
        (root / "pause").unlink()
        wait_for(lambda: not Path("/proc", pids()[1]).exists())
        assert status()["Checked"] == checkpoint
        assert Path("/proc", original).exists()
        # No more downstream evidence. Recovery must still complete.
        wait_for(lambda: len(pids()) == 3 and status()["State"] == "connected")
        assert not status().get("SetupPending")
        ping()
        echo(live)
    wait_for(lambda: not Path("/proc", original).exists())
    # Mixed successes cannot hide persistent fresh HTTPS failure.
    # Hold a real connection through comparison, then check admission
    # on the new process before allowing the old process to drain.
    original = pids()[-1]
    with connect(8080) as live:
        (root / "blocked").write_text(original)

        def compared():
            ping()
            echo(live)
            return "original_ok=false candidate_ok=true" in (root / "log").read_text()

        wait_for(compared)
        wait_for(lambda: "switched new sessions degraded=true" in (root / "log").read_text())
        assert len(pids()) == 4 and Path("/proc", original).exists()
        assert ping() == pids()[-1]
        echo(live)
    wait_for(lambda: not Path("/proc", original).exists())
    assert status()["State"] == "connected"
    print("PASS sustained impairment, fresh comparison and live stream continuity")
    assert (root / "lab/warp.toml").read_text() == "initial"
    print("PASS admission during recovery, cancellation on replies, genuine loss and drain")


def run(root):
    source = Path(__file__).resolve()
    shutil.copy(source, root / "aether")
    (root / "aether").chmod(0o700)
    subprocess.run(["go", "build", "-race", "-o", root / "panel", "."],
                   cwd=source.parents[1] / "panel", check=True)
    subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
                    "-keyout", "key", "-out", "cert", "-days", "1", "-subj", "/CN=lab",
                    "-addext", "subjectAltName=DNS:example.com,DNS:www.cloudflare.com,"
                    "DNS:api.country.is,IP:1.1.1.1,IP:192.0.2.1"],
                   cwd=root, check=True, stderr=subprocess.DEVNULL)
    (root / "lab").mkdir()
    key = root / "lab/warp.toml"
    key.write_text("initial")
    key.chmod(0o600)
    (root / "blocked").touch()
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    cfg = dict(RegionHopEngine="warp", RegionHopWarp=dict(bootstrap="direct", health_seconds=1),
               RegionHopSocksAccess="local", LocalSocksProxyPort=port,
               DataRootDirectory=str(root / "lab"))
    (root / "lab.json").write_text(json.dumps(cfg))
    env = dict(os.environ, SSL_CERT_FILE=str(root / "cert"), SSL_CERT_DIR=str(root / "empty"),
               TMPDIR=str(root))
    with (root / "log").open("w") as log:
        manager = subprocess.Popen([root / "panel", "-location", root / "lab.json", root],
                                   cwd=root, env=env, stdout=log, stderr=log)
        try:
            exercise(root, manager, port)
        finally:
            manager.terminate()
            try:
                manager.wait(timeout=10)
            except subprocess.TimeoutExpired:
                manager.kill()
                manager.wait()
                raise
            assert manager.returncode == 0
    assert not list(root.glob(".handoff-*"))


if __name__ == "__main__":
    import sys

    if Path(__file__).name == "aether":
        engine(Path(__file__).parent, sys.argv[1:])
    else:
        with tempfile.TemporaryDirectory() as directory:
            run(Path(directory))
