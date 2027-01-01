# Lets others connect through this server: SOCKS5 and HTTP CONNECT on one port. Nothing leads to
# the server itself, which trusts its own, or to a cloud's data about it (169.254.169.254).
import asyncio
import ipaddress
import os
import pwd
import socket

ALLOW = [ipaddress.ip_network(n) for n in ALLOW]
NAT64 = ipaddress.ip_network("64:ff9b::/96")
open_now = 0


class Refused(Exception):
    pass


def may_go(text):
    a = ipaddress.ip_address(text.split("%")[0])
    if a.version == 6:
        if a.ipv4_mapped:
            a = a.ipv4_mapped
        elif a in NAT64:
            a = ipaddress.ip_address(a.packed[12:])
    if a.is_loopback or a.is_link_local or a.is_multicast or a.is_unspecified:
        return False
    if not INSIDE and not a.is_global:
        return False
    # An address of this server is reached from that address itself. Nothing is sent.
    with socket.socket(socket.AF_INET6 if a.version == 6 else socket.AF_INET, socket.SOCK_DGRAM) as s:
        try:
            s.connect((str(a), 9))
        except OSError:
            return False
        return ipaddress.ip_address(s.getsockname()[0].split("%")[0]) != a


async def reach(host, port):
    """Connects to what the name says now; the address that was checked is the one that is used."""
    found = await asyncio.get_running_loop().getaddrinfo(host, port, type=socket.SOCK_STREAM)
    good = [f[4][0] for f in found if may_go(f[4][0])]
    if not good:
        raise Refused()
    for i, a in enumerate(good[:4]):
        try:
            return await asyncio.wait_for(asyncio.open_connection(a, port), 10)
        except (OSError, asyncio.TimeoutError):
            if i == len(good[:4]) - 1:
                raise


async def socks(r, w):
    if 0 not in await r.readexactly((await r.readexactly(1))[0]):
        w.write(b"\x05\xff")
        return None
    w.write(b"\x05\x00")
    _, command, _, kind = await r.readexactly(4)
    if kind == 1:
        host = str(ipaddress.IPv4Address(await r.readexactly(4)))
    elif kind == 4:
        host = str(ipaddress.IPv6Address(await r.readexactly(16)))
    elif kind == 3:
        host = (await r.readexactly((await r.readexactly(1))[0])).decode("ascii")
    else:
        return None
    port = int.from_bytes(await r.readexactly(2), "big")
    answer = lambda code: w.write(bytes([5, code, 0, 1, 0, 0, 0, 0, 0, 0]))
    if command != 1:
        answer(7)
        return None
    try:
        there = await reach(host, port)
    except Refused:
        answer(2)
    except (OSError, UnicodeError, asyncio.TimeoutError):
        answer(4)
    else:
        answer(0)
        return there


async def connect(r, w):
    head = (await r.readuntil(b"\r\n\r\n")).decode("latin-1").split("\r\n")[0].split(" ")
    answer = lambda text: w.write(("HTTP/1.1 " + text + "\r\n\r\n").encode())
    host, colon, port = head[1].rpartition(":") if len(head) == 3 else ("", "", "")
    if head[0] != "ONNECT" or not colon or not port.isdigit() or int(port) > 65535:
        answer("405 Only CONNECT\r\nConnection: close\r\nContent-Length: 0")
        return None
    try:
        there = await reach(host.strip("[]"), int(port))
    except Refused:
        answer("403 Not through here\r\nConnection: close\r\nContent-Length: 0")
    except (OSError, UnicodeError, asyncio.TimeoutError):
        answer("502 No answer from there\r\nConnection: close\r\nContent-Length: 0")
    else:
        answer("200 Connected")
        return there


async def begin(r, w):
    first = await r.readexactly(1)
    return await (socks(r, w) if first == b"\x05" else connect(r, w) if first == b"C" else nothing())


async def nothing():
    return None


async def pump(r, w):
    while True:
        b = await r.read(65536)
        if not b:
            break
        w.write(b)
        await w.drain()
    w.write_eof()


async def serve(r, w):
    global open_now
    other = None
    open_now += 1
    try:
        peer = ipaddress.ip_address(w.get_extra_info("peername")[0].split("%")[0])
        if open_now > 8000 or not any(peer in n for n in ALLOW):
            return
        there = await asyncio.wait_for(begin(r, w), 60)
        await w.drain()
        if not there:
            return
        other = there[1]
        for x in (w, other):
            x.get_extra_info("socket").setsockopt(socket.SOL_SOCKET, socket.SO_KEEPALIVE, 1)
        both = [asyncio.ensure_future(pump(r, other)), asyncio.ensure_future(pump(there[0], w))]
        try:
            await asyncio.gather(*both)
        finally:
            for x in both:
                x.cancel()
    except (OSError, EOFError, ValueError, asyncio.TimeoutError, asyncio.LimitOverrunError):
        pass
    finally:
        open_now -= 1
        for x in (w, other):
            if x:
                x.close()


async def main():
    sockets = []
    for family, any_address in ((socket.AF_INET, "0.0.0.0"), (socket.AF_INET6, "::")):
        try:
            s = socket.socket(family, socket.SOCK_STREAM)
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            if family == socket.AF_INET6:
                s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
            s.bind((any_address, PORT))
        except OSError:
            if family == socket.AF_INET:
                raise
            continue  # no IPv6 here
        sockets.append(s)
    if os.getuid() == 0:  # root was for the port only
        nobody = pwd.getpwnam("nobody")
        os.setgroups([])
        os.setgid(nobody.pw_gid)
        os.setuid(nobody.pw_uid)
    servers = [await asyncio.start_server(serve, sock=s, backlog=512) for s in sockets]
    await asyncio.gather(*(s.serve_forever() for s in servers))


asyncio.run(main())
