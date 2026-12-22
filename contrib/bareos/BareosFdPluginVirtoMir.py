"""Backs up and restores the machines of a VirtoMir host with Bareos.

It uses VirtoMir's backup API (docs/backup-api.md): a job opens a backup session per machine,
reads what the machine's disks hold (an incremental job: what changed since the last good
one) and ends the session. Needs Python 3.6 and nothing outside the standard library.
"""

import hashlib
import http.client
import json
import os
import ssl
import struct
import time
import urllib.parse

import bareosfd
from BareosFdPluginBaseclass import BareosFdPluginBaseclass

ROOT = "/@VIRTOMIR"
MAGIC = b"VMBK1\n"
RECORD = struct.Struct(">QQB")  # offset, length, 1 for zeros (no data follows)
PIECE = 4 << 20
OBJECT = ROOT + "/checkpoints"


class ApiError(Exception):
    pass


class Api:
    """The few requests the plugin needs."""

    def __init__(self, url, token, cafile=None, fingerprint=None, timeout=300):
        u = urllib.parse.urlsplit(url)
        if u.scheme not in ("http", "https") or not u.hostname:
            raise ApiError("url is like https://host:8420")
        self.u, self.token, self.timeout = u, token, timeout
        self.fingerprint = (fingerprint or "").replace(":", "").lower()
        self.ctx = None
        if u.scheme == "https":
            self.ctx = ssl.create_default_context(cafile=cafile)
            if self.fingerprint:  # self-signed: the certificate itself is checked instead
                self.ctx.check_hostname = False
                self.ctx.verify_mode = ssl.CERT_NONE

    def _connect(self):
        if self.ctx is None:
            c = http.client.HTTPConnection(self.u.hostname, self.u.port, timeout=self.timeout)
            c.connect()
            return c
        c = http.client.HTTPSConnection(self.u.hostname, self.u.port, timeout=self.timeout, context=self.ctx)
        c.connect()
        if self.fingerprint:
            got = hashlib.sha256(c.sock.getpeercert(True)).hexdigest()
            if got != self.fingerprint:
                c.close()
                raise ApiError("the certificate of %s is not the expected one (SHA-256 %s)" % (self.u.hostname, got))
        return c

    def open(self, method, path, body=None, headers=None):
        h = {"Authorization": "Bearer " + self.token}
        h.update(headers or {})
        c = self._connect()
        try:
            c.request(method, self.u.path.rstrip("/") + "/api/v1" + path, body=body, headers=h)
            r = c.getresponse()
        except Exception:
            c.close()
            raise
        if r.status >= 300:
            text = r.read(4096)
            c.close()
            try:
                text = json.loads(text.decode())["error"]
            except (ValueError, KeyError):
                pass
            raise ApiError("%s %s: %s %s" % (method, path, r.status, text))
        r.connection = c
        return r

    def json(self, method, path, body=None):
        headers = {"Content-Type": "application/json"} if body is not None else None
        r = self.open(method, path, None if body is None else json.dumps(body), headers)
        try:
            data = r.read()
        finally:
            r.connection.close()
        return json.loads(data.decode()) if data else None


def q(s):
    return urllib.parse.quote(s, safe="")


class DiskSource:
    """A disk of a backup session as a stream of records."""

    def __init__(self, api, base):
        self.api, self.base = api, base
        self.chunks = self._chunks()
        self.rest = b""

    def _extents(self):
        path = self.base + "/extents"
        while True:
            page = self.api.json("GET", path)
            for e in page["extents"]:
                yield e
            if page.get("next") is None:
                return
            path = self.base + "/extents?offset=%d" % page["next"]

    def _chunks(self):
        yield MAGIC
        for e in self._extents():
            off, length = e["offset"], e["length"]
            yield RECORD.pack(off, length, 1 if e.get("zero") else 0)
            if e.get("zero"):
                continue
            end = off + length
            while off < end:  # one request per GiB, so a broken connection costs little
                last = min(end, off + (1 << 30)) - 1
                r = self.api.open("GET", self.base + "/data", headers={"Range": "bytes=%d-%d" % (off, last)})
                try:
                    if r.status != 206:
                        raise ApiError("the server ignored the range")
                    while off <= last:
                        b = r.read(min(1 << 20, last + 1 - off))
                        if not b:
                            raise ApiError("the disk ended early")
                        off += len(b)
                        yield b
                finally:
                    r.connection.close()

    def read(self, n):
        out = []
        while n > 0:
            if not self.rest:
                self.rest = next(self.chunks, b"")
                if not self.rest:
                    break
            out.append(self.rest[:n])
            n -= len(out[-1])
            self.rest = self.rest[len(out[-1]):]
        return b"".join(out)


class RecordParser:
    """Turns the stream back into writes: sink.data(offset, bytes), sink.zero(offset, n)."""

    def __init__(self, sink):
        self.sink, self.buf, self.started = sink, bytearray(), False
        self.at = self.left = 0

    def feed(self, b):
        self.buf += b
        while True:
            if not self.started:
                if len(self.buf) < len(MAGIC):
                    return
                if bytes(self.buf[: len(MAGIC)]) != MAGIC:
                    raise ApiError("this is no disk the plugin wrote")
                del self.buf[: len(MAGIC)]
                self.started = True
            elif self.left:
                n = min(self.left, PIECE)
                if len(self.buf) < n:
                    return
                self.sink.data(self.at, bytes(self.buf[:n]))
                del self.buf[:n]
                self.at += n
                self.left -= n
            else:
                if len(self.buf) < RECORD.size:
                    return
                off, length, zero = RECORD.unpack(bytes(self.buf[: RECORD.size]))
                del self.buf[: RECORD.size]
                if zero:
                    self.sink.zero(off, length)
                else:
                    self.at, self.left = off, length

    def close(self):
        if not self.started or self.left or self.buf:
            raise ApiError("the backup of the disk ends too early")


class ApiSink:
    def __init__(self, api, base):
        self.api, self.base = api, base

    def data(self, off, b):
        r = self.api.open("PUT", self.base + "/data", body=b, headers={"Content-Range": "bytes %d-%d/*" % (off, off + len(b) - 1)})
        r.read()
        r.connection.close()

    def zero(self, off, n):
        self.api.json("POST", self.base + "/zero", {"offset": off, "length": n})

    def close(self):
        pass


class FileSink:
    """A raw image on the client."""

    def __init__(self, path, size):
        self.f = os.fdopen(os.open(path, os.O_RDWR | os.O_CREAT, 0o600), "r+b")
        if os.fstat(self.f.fileno()).st_size < size:
            self.f.truncate(size)

    def data(self, off, b):
        self.f.seek(off)
        self.f.write(b)

    def zero(self, off, n):
        self.f.seek(off)
        empty = bytes(1 << 20)
        while n > 0:
            here = self.f.read(min(n, len(empty)))
            if not here:
                return
            if here.count(0) != len(here):  # keep holes
                self.f.seek(-len(here), os.SEEK_CUR)
                self.f.write(empty[: len(here)])
            n -= len(here)

    def close(self):
        self.f.close()


class BareosFdPluginVirtoMir(BareosFdPluginBaseclass):
    def __init__(self, plugindef):
        super().__init__(plugindef)
        bareosfd.RegisterEvents([bareosfd.bEventRestoreObject, bareosfd.bEventEndRestoreJob, bareosfd.bEventCancelCommand])
        self.api = None
        self.saved = {}  # machine id -> {"checkpoint", "disks"} of the last good job
        self.items = None
        self.item = None
        self.session = None  # of the machine being backed up
        self.now = {}
        self.stream = None
        self.restores = {}  # machine folder -> {"id", "disks", "dir"}
        self.failed = False

    # ---- Options ------------------------------------------------------------------------

    def parse_plugin_definition(self, plugindef):
        super().parse_plugin_definition(plugindef)
        o = self.options
        try:
            if "token_file" in o:
                with open(o["token_file"]) as f:
                    o["token"] = f.read().strip()
            if not o.get("url") or not o.get("token"):
                raise ApiError("url and token_file are needed")
            if self.api is None:
                self.api = Api(o["url"], o["token"], o.get("cafile"), o.get("fingerprint"))
        except (OSError, ApiError) as e:
            return self._fatal(e)
        return bareosfd.bRC_OK

    def _fatal(self, e):
        self.failed = True
        bareosfd.JobMessage(bareosfd.M_FATAL, "virtomir: %s\n" % e)
        return bareosfd.bRC_Error

    def _info(self, text):
        bareosfd.JobMessage(bareosfd.M_INFO, "virtomir: %s\n" % text)

    # ---- Backup -------------------------------------------------------------------------

    def restore_object_data(self, ROP):
        # Bareos hands over the objects of the jobs this one builds on, oldest first. They come
        # from the catalogue, so a job that failed leaves none.
        if ROP.object_name == OBJECT:
            self.saved.update(json.loads(bytes(ROP.object).decode()))
        return bareosfd.bRC_OK

    def _machines(self):
        want = [m.strip() for m in self.options.get("machines", "*").split(",") if m.strip()]
        skip = [m.strip() for m in self.options.get("exclude", "").split(",") if m.strip()]
        r = self.api.json("GET", "/domains")
        have = r["domains"] if isinstance(r, dict) else r
        out = []
        for name in want:
            hit = [d for d in have if name == "*" or d["name"] == name or d["uuid"] == name]
            if not hit:
                raise ApiError("there is no machine %s" % name)
            out += [d for d in hit if d not in out and d["name"] not in skip and d.get("kind") != "container"]
        return out

    def _files(self):
        level = self.level if isinstance(self.level, str) else chr(self.level)
        stamp = time.strftime("%Y%m%d-%H%M%S", time.gmtime())
        for d in self._machines():
            old = self.saved.get(d["uuid"], {}) if level == "I" else {}
            base = "/domains/" + q(d["uuid"]) + "/backup-sessions"
            s = self.api.json("POST", base, {"from": old["checkpoint"]} if old.get("checkpoint") else {})
            if s["incremental"] and old["disks"] != s["disks"]:
                # A disk was added or grew: the earlier jobs do not have all of it.
                self.api.json("DELETE", base + "/" + q(s["id"]) + "?result=failed")
                s = self.api.json("POST", base, {})
            self.session = base + "/" + q(s["id"])
            if s.get("fullReason"):
                self._info("%s is read in full: %s" % (d["name"], s["fullReason"]))
            if s.get("checkpoint"):
                self.now[d["uuid"]] = {"checkpoint": s["checkpoint"], "disks": s["disks"]}
            elif s["incremental"] or old.get("checkpoint"):
                self.now[d["uuid"]] = old  # it was off: changes since then stay recorded
            folder = "%s/%s" % (ROOT, d["name"])
            meta = {"machine": d["name"], "domainXml": s["domainXml"], "disks": s["disks"], "incremental": s["incremental"]}
            yield "%s/%s-machine.json" % (folder, stamp), _Bytes(json.dumps(meta).encode()), None
            for disk in s["disks"]:
                yield "%s/%s-%s.disk" % (folder, stamp, disk["target"]), DiskSource(self.api, self.session + "/disks/" + q(disk["target"])), disk["sizeBytes"]
            self.api.json("DELETE", self.session)
            self.session = None
        yield OBJECT, None, None

    def start_backup_file(self, savepkt):
        try:
            if self.items is None:
                self.items = self._files()
                self.item = next(self.items)
            name, self.stream, size = self.item
        except (OSError, ApiError, http.client.HTTPException, StopIteration) as e:
            return self._fatal(e)
        savepkt.statp = bareosfd.StatPacket()
        savepkt.fname = name
        if self.stream is None:
            data = bytearray(json.dumps(self.now).encode())
            savepkt.type = bareosfd.FT_RESTORE_FIRST
            savepkt.object_name = name
            savepkt.object = data
            savepkt.object_len = len(data)
            savepkt.object_index = int(time.time())
            return bareosfd.bRC_OK
        savepkt.type = bareosfd.FT_REG
        if size:
            savepkt.statp.st_size = size
        return bareosfd.bRC_OK

    def end_backup_file(self):
        if self.failed:
            return bareosfd.bRC_Error
        try:
            self.item = next(self.items)
            return bareosfd.bRC_More
        except StopIteration:
            return bareosfd.bRC_OK
        except (OSError, ApiError, http.client.HTTPException) as e:
            return self._fatal(e)

    def _give_up(self):
        if self.session:
            try:
                self.api.json("DELETE", self.session + "?result=failed")
            except (OSError, ApiError, http.client.HTTPException):
                pass  # it ends by itself after half an hour
            self.session = None

    def end_backup_job(self):
        self._give_up()
        return bareosfd.bRC_OK

    # ---- Restore ------------------------------------------------------------------------

    def _begin(self, folder, meta, where):
        r = self.restores.get(folder)
        if r:
            if r["disks"] == meta["disks"]:
                return
            # A disk was added or grew: this later job read the machine in full, start again.
            if r["id"]:
                self.api.json("DELETE", "/restore-sessions/" + q(r["id"]))
            del self.restores[folder]
        o = self.options
        if o.get("pool"):
            networks = dict(p.split(">", 1) for p in o.get("networks", "").split(",") if ">" in p)
            s = self.api.json("POST", "/restore-sessions", {
                "domainXml": meta["domainXml"], "disks": meta["disks"], "pool": o["pool"], "name": o.get("name", ""),
                "networks": networks, "keepIdentity": o.get("keep_identity", "no") == "yes"})
            self.restores[folder] = {"id": s["id"], "disks": meta["disks"], "dir": None}
            return
        path = os.path.join(where or "/tmp/bareos-restores", os.path.basename(folder))
        os.makedirs(path, mode=0o700, exist_ok=True)
        with open(os.path.join(path, "machine.xml"), "w") as f:
            f.write(meta["domainXml"])
        self.restores[folder] = {"id": None, "disks": meta["disks"], "dir": path}

    def create_file(self, restorepkt):
        at = restorepkt.ofname.find(ROOT + "/")
        if at < 0:
            return self._fatal("%s is not from this plugin" % restorepkt.ofname)
        self.where = restorepkt.ofname[:at]
        restorepkt.create_status = bareosfd.CF_EXTRACT
        return bareosfd.bRC_OK

    def _sink(self, name):
        folder, file = os.path.split(name[name.index(ROOT + "/"):])
        if file.endswith("-machine.json"):
            return _Meta(lambda b: self._begin(folder, json.loads(b.decode()), self.where))
        target = file[: -len(".disk")].rsplit("-", 1)[1]
        r = self.restores.get(folder)
        if r is None:
            raise ApiError("restore the whole machine: its machine.json has to come before the disks")
        size = next((d["sizeBytes"] for d in r["disks"] if d["target"] == target), None)
        if size is None:
            raise ApiError("the machine had no disk %s in its full backup" % target)
        if r["id"]:
            return _Disk(ApiSink(self.api, "/restore-sessions/%s/disks/%s" % (q(r["id"]), q(target))))
        return _Disk(FileSink(os.path.join(r["dir"], target + ".raw"), size))

    def handle_plugin_event(self, event):
        if event == bareosfd.bEventEndRestoreJob:
            return self.end_restore_job()
        if event == bareosfd.bEventCancelCommand:
            self.failed = True
            self._give_up()
            self._drop_restores()
            return bareosfd.bRC_OK
        return super().handle_plugin_event(event)

    def _drop_restores(self):
        for r in self.restores.values():
            if r["id"]:
                try:
                    self.api.json("DELETE", "/restore-sessions/" + q(r["id"]))
                except (OSError, ApiError, http.client.HTTPException):
                    pass
        self.restores = {}

    def end_restore_job(self):
        if self.failed:
            self._drop_restores()
            return bareosfd.bRC_Error
        for folder in list(self.restores):
            r = self.restores.pop(folder)
            if not r["id"]:
                self._info("%s is in %s: raw disks and machine.xml" % (os.path.basename(folder), r["dir"]))
                continue
            try:
                m = self.api.json("POST", "/restore-sessions/" + q(r["id"]) + "/finish")
            except (OSError, ApiError, http.client.HTTPException) as e:
                self._drop_restores()
                return self._fatal(e)
            self._info(" ".join(["machine %s is back; it is not started." % m["name"]] + m.get("notes", [])))
        return bareosfd.bRC_OK

    # ---- Input and output ----------------------------------------------------------------

    def plugin_io(self, IOP):
        IOP.status, IOP.io_errno = 0, 0
        try:
            if IOP.func == bareosfd.IO_OPEN:
                if IOP.flags & (os.O_CREAT | os.O_WRONLY | os.O_RDWR):
                    self.stream = self._sink(IOP.fname)
            elif IOP.func == bareosfd.IO_READ:
                b = self.stream.read(IOP.count)
                IOP.buf = bytearray(b)
                IOP.status = len(b)
            elif IOP.func == bareosfd.IO_WRITE:
                self.stream.write(bytes(IOP.buf))
                IOP.status = IOP.count
            elif IOP.func == bareosfd.IO_CLOSE:
                if hasattr(self.stream, "finish"):
                    self.stream.finish()
                self.stream = None
        except (OSError, ApiError, http.client.HTTPException, ValueError, KeyError) as e:
            IOP.status, IOP.io_errno = -1, getattr(e, "errno", None) or 5
            return self._fatal(e)
        return bareosfd.bRC_OK


class _Bytes:
    def __init__(self, b):
        self.b = b

    def read(self, n):
        out, self.b = self.b[:n], self.b[n:]
        return out


class _Meta:
    def __init__(self, done):
        self.b, self.done = bytearray(), done

    def write(self, b):
        self.b += b

    def finish(self):
        self.done(bytes(self.b))


class _Disk:
    def __init__(self, sink):
        self.sink, self.parser = sink, RecordParser(sink)

    def write(self, b):
        self.parser.feed(b)

    def finish(self):
        self.sink.close()
        self.parser.close()
