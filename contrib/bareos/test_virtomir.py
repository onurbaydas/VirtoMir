"""Runs the plugin against a stand-in for the file daemon and one for VirtoMir's API:
python3 -m unittest discover contrib/bareos"""

import http.server
import json
import os
import re
import sys
import tempfile
import threading
import types
import unittest

fd = types.ModuleType("bareosfd")
for i, n in enumerate("bRC_OK bRC_Stop bRC_Error bRC_More M_FATAL M_INFO FT_REG FT_RESTORE_FIRST IO_OPEN IO_READ IO_WRITE IO_CLOSE "
                      "CF_EXTRACT bEventRestoreObject bEventEndRestoreJob bEventCancelCommand".split()):
    setattr(fd, n, i)
fd.messages = []
fd.JobMessage = lambda kind, text: fd.messages.append((kind, text))
fd.RegisterEvents = lambda e: None
fd.StatPacket = types.SimpleNamespace
base = types.ModuleType("BareosFdPluginBaseclass")


class Base:
    level = "F"

    def __init__(self, plugindef):
        self.options = {}

    def parse_plugin_definition(self, plugindef):
        self.options.update(plugindef)

    def handle_plugin_event(self, event):
        return fd.bRC_OK


base.BareosFdPluginBaseclass = Base
sys.modules["bareosfd"], sys.modules["BareosFdPluginBaseclass"] = fd, base
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import BareosFdPluginVirtoMir as plugin  # noqa: E402

SIZE = 3 << 20
UUID = "11111111-2222-3333-4444-555555555555"


class Host(http.server.BaseHTTPRequestHandler):
    """One machine with one disk, and restore sessions kept in memory."""

    disk = bytearray()
    extents = []
    sessions = []
    ended = []
    restored = None
    finished = 0

    def log_message(self, *a):
        pass

    def answer(self, status, body=b"", ctype="application/json"):
        if not isinstance(body, bytes):
            body = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def handle_any(self):
        c = Host
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        p = self.path[len("/api/v1"):]
        if self.headers["Authorization"] != "Bearer vmt_x":
            return self.answer(401, {"error": "no"})
        if p == "/domains":
            return self.answer(200, {"domains": [{"uuid": UUID, "name": "web"}, {"uuid": "c", "name": "ct", "kind": "container"}]})
        if self.command == "POST" and p.endswith("/backup-sessions"):
            want = json.loads(body.decode()).get("from")
            c.sessions.append(want)
            inc = bool(want) and want == "cp%d" % (len(c.sessions) - 1)
            return self.answer(201, {"id": "s", "incremental": inc, "checkpoint": "cp%d" % len(c.sessions), "domainXml": "<domain/>",
                                     "disks": [{"target": "vda", "sizeBytes": SIZE}]})
        if "/extents" in p:
            first = "offset" not in p
            half = len(c.extents) // 2
            out = {"extents": c.extents[:half] if first else c.extents[half:]}
            if first:
                out["next"] = 1
            return self.answer(200, out)
        if self.command == "GET" and p.endswith("/data"):
            a, b = map(int, re.match(r"bytes=(\d+)-(\d+)", self.headers["Range"]).groups())
            return self.answer(206, bytes(c.disk[a:b + 1]), "application/octet-stream")
        if self.command == "DELETE" and "/backup-sessions/" in p:
            c.ended.append(p)
            return self.answer(204)
        if p == "/restore-sessions":
            c.spec = json.loads(body.decode())
            c.restored = bytearray(SIZE)
            return self.answer(201, {"id": "r"})
        if self.command == "PUT":
            a, b = map(int, re.match(r"bytes (\d+)-(\d+)/", self.headers["Content-Range"]).groups())
            c.restored[a:b + 1] = body
            return self.answer(200, {})
        if p.endswith("/zero"):
            e = json.loads(body.decode())
            c.restored[e["offset"]:e["offset"] + e["length"]] = bytes(e["length"])
            return self.answer(204)
        if p.endswith("/finish"):
            c.finished += 1
            return self.answer(201, {"name": "web2", "notes": []})
        self.answer(404, {"error": p})

    do_GET = do_POST = do_PUT = do_DELETE = handle_any


def pkt(**k):
    return types.SimpleNamespace(**k)


class Test(unittest.TestCase):
    def setUp(self):
        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Host)
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        Host.sessions, Host.ended, Host.finished = [], [], 0
        fd.messages.clear()

    def tearDown(self):
        self.srv.shutdown()
        self.srv.server_close()

    def plugin(self, level="F", **options):
        p = plugin.BareosFdPluginVirtoMir({})
        p.level = level
        o = {"url": "http://127.0.0.1:%d" % self.srv.server_port, "token": "vmt_x"}
        o.update(options)
        self.assertEqual(p.parse_plugin_definition(o), fd.bRC_OK, fd.messages)
        return p

    def backup(self, p):
        files, obj = [], None
        while True:
            s = pkt()
            self.assertEqual(p.start_backup_file(s), fd.bRC_OK, fd.messages)
            if s.type == fd.FT_RESTORE_FIRST:
                obj = s
            else:
                p.plugin_io(pkt(func=fd.IO_OPEN, flags=os.O_RDONLY, fname=s.fname))
                data = b""
                while True:
                    io = pkt(func=fd.IO_READ, count=65536)
                    self.assertEqual(p.plugin_io(io), fd.bRC_OK, fd.messages)
                    if not io.status:
                        break
                    data += bytes(io.buf)
                p.stream = None
                files.append((s.fname, data))
            r = p.end_backup_file()
            if r != fd.bRC_More:
                self.assertEqual(r, fd.bRC_OK, fd.messages)
                p.end_backup_job()
                return files, obj

    def restore(self, p, files, where=""):
        for name, data in files:
            r = pkt(ofname=where + name)
            self.assertEqual(p.create_file(r), fd.bRC_OK)
            p.plugin_io(pkt(func=fd.IO_OPEN, flags=os.O_CREAT | os.O_WRONLY, fname=where + name))
            for i in range(0, len(data), 70001):
                b = data[i:i + 70001]
                self.assertEqual(p.plugin_io(pkt(func=fd.IO_WRITE, buf=bytearray(b), count=len(b))), fd.bRC_OK, fd.messages)
            self.assertEqual(p.plugin_io(pkt(func=fd.IO_CLOSE)), fd.bRC_OK, fd.messages)
        return p.handle_plugin_event(fd.bEventEndRestoreJob)

    def test_chain(self):
        Host.disk = bytearray(os.urandom(SIZE))
        Host.disk[1 << 20:2 << 20] = bytes(1 << 20)
        Host.extents = [{"offset": 0, "length": 1 << 20}, {"offset": 1 << 20, "length": 1 << 20, "zero": True}, {"offset": 2 << 20, "length": 1 << 20}]
        full, obj = self.backup(self.plugin())
        self.assertEqual(len(full), 2)
        self.assertEqual(Host.ended, ["/domains/%s/backup-sessions/s" % UUID])

        Host.disk[0:65536] = bytes(65536)
        Host.disk[1 << 20:(1 << 20) + 10] = b"0123456789"
        Host.extents = [{"offset": 0, "length": 65536, "zero": True}, {"offset": 1 << 20, "length": 65536}]
        p = self.plugin("I")
        p.restore_object_data(pkt(object_name=obj.object_name, object=obj.object))
        inc, _ = self.backup(p)
        self.assertEqual(Host.sessions, [None, "cp1"])
        self.assertLess(len(inc[1][1]), 70000)

        p = self.plugin(pool="default", name="web2", networks="network:a>none")
        self.assertEqual(self.restore(p, full + inc), fd.bRC_OK, fd.messages)
        self.assertEqual(Host.spec["networks"], {"network:a": "none"})
        self.assertEqual(Host.finished, 1)
        self.assertTrue(Host.restored == Host.disk)

        with tempfile.TemporaryDirectory() as d:
            self.assertEqual(self.restore(self.plugin(), full + inc, d), fd.bRC_OK)
            with open(os.path.join(d, "web", "vda.raw"), "rb") as f:
                self.assertTrue(f.read() == bytes(Host.disk))

    def test_cut_off(self):
        Host.disk, Host.extents = bytearray(SIZE), [{"offset": 0, "length": SIZE}, {"offset": 0, "length": 512}]
        full, _ = self.backup(self.plugin())
        p = self.plugin(pool="default")
        name, data = full[1]
        with self.assertRaises(AssertionError):
            self.restore(p, [full[0], (name, data[:-100])])
        self.assertEqual(p.handle_plugin_event(fd.bEventEndRestoreJob), fd.bRC_Error)
        self.assertEqual(Host.finished, 0)

    def test_unknown_machine(self):
        p = self.plugin(machines="nope")
        self.assertEqual(p.start_backup_file(pkt()), fd.bRC_Error)


if __name__ == "__main__":
    unittest.main()
