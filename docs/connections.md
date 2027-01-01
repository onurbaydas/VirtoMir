# Connections

*Experimental: not yet tried with real servers, name servers or certificate authorities.*
**Operations → Connections** joins [the servers VirtoMir manages](servers.md), lets phones and laptops in, makes tunnels to other firewalls and publishes sites.
It is for administrators.

## Private networks

A private network is a WireGuard network between servers. Choose two or more, and say under which address the others reach
each one; leave that empty for a server behind NAT, which then calls the others.

- **Everyone with everyone**, or **through one server** (a hub). Two servers that are both behind NAT talk through a third.
- A server can **share the networks behind it** with the others. It then forwards packets, and keeps that setting.
- Each private key is made on its server and never leaves it. **New key** replaces one.
- Every link shows when it was last heard of and how much went through.
- **A phone or laptop** gets a profile as a QR code and a file, shown once; VirtoMir keeps only its public key. Choose whether all
  its traffic goes through the network, and when it expires. VirtoMir's service has to run for a device to expire.

Linux with systemd or OpenRC and WireGuard in the kernel is needed. IPv6 is not used inside the networks.

## Tailscale

Let servers into a tailnet, of [Tailscale](https://tailscale.com) or of a [Headscale](https://headscale.net) you run yourself. VirtoMir
installs Tailscale's program, from its own repository where the distribution has no package.

- With an **auth key** the server is in at once; the key is used once and not kept. Without one you get a **link to sign in with**.
- A server can **offer the networks behind it**, or let others send all their traffic through it. Somebody has to approve that in the
  tailnet's settings; the page says what still waits.
- **It uses the networks that others offer** is off by default. When another device offers the very network this server is in, the
  server can no longer be reached from there.
- Who may talk to whom is decided in the tailnet. On a server with firewalld or ufw, what comes through the tailnet is let in. The server's name servers stay as they are.
- With your own Headscale the program is told to send no logs to Tailscale.
- Taking a server out signs it out and stops the service; the package stays. The entry in the tailnet is deleted there.

Tried with Headscale 0.29 on Debian 13 and Fedora 44; not with an account of Tailscale.

## Other firewalls

A tunnel to a firewall or router that VirtoMir does not manage (FortiGate, MikroTik, pfSense, OPNsense, Cisco, the VPN gateway of a
cloud): IPsec with IKEv2 and a shared key. VirtoMir installs strongSwan on a server of yours, which becomes the way into the tunnel.

- Choose the server, tick what is on this side, and name the networks on the other. VirtoMir makes a strong key, or takes yours.
- **Settings for the other side** has the commands for FortiGate, MikroTik and strongSwan, and a table for every other device. Names
  of interfaces in them are the usual ones; read them before you paste them.
- A device without a fixed address can **call this server**; then say what it calls itself.
- When it is not connected the page says why: no answer, another key or name, no encryption in common, other networks. **Test** calls now.
- Packets that claim to come from the other networks but did not come through the tunnel are dropped. What goes in keeps its
  address, also where the server hides its networks behind its own. A network cannot be on both sides.
- The key is kept on the server only. The device offers and accepts AES-256 with SHA-256 or GCM, never older ciphers.

The other machines of this side have to send packets for the other networks to this server: add a route on your router. Machines in
a NAT network of this host can call the other side but cannot be called from there. A server whose firewall drops what it passes on
(Docker does that) needs the networks allowed there; VirtoMir says so. Linux with systemd is needed; only IPv4 goes through.
Tried between Debian 13 and Fedora 44; not yet with a real firewall of another maker.

## Published sites

A site is served by nginx or Caddy on a server you choose, which VirtoMir installs where it is missing. It gets one file of its
own; your other sites stay as they are.

- Several back ends, shared by turns, by the fewest connections or by visitor. A machine can be a back end: VirtoMir follows its address.
- HTTPS with Let's Encrypt (Caddy by itself, nginx through certbot), with certificates that are on the server, or none.
- Own headers, a sign-in with a password, an outside sign-in service, allowed addresses, size and time limits;
  requests per second with nginx only.
- **Web application firewall** (nginx only): looks for attacks on the site itself, like SQL injection, with ModSecurity and the OWASP
  Core Rule Set from the packages of Debian, Ubuntu, Fedora, or Red Hat systems with EPEL. Let it **only watch** first: **Attacks…**
  lists what it would have stopped, and a click makes an exception where your site does something unusual by itself. Then let it
  stop them. Answers and everything after the first 12 MiB of a request are not looked at. Its log has addresses, paths and the
  piece of the request that was found, but no headers. On Fedora and Red Hat systems the rules bring the httpd package along, which stays off.
- **Preview** shows the file before anything changes. **Test** asks the site on its server and shows what it answers.

## Shared services

One port of a server for a database, mail, a game or remote desktops, with several machines behind it. HAProxy does the work,
as a service of its own (`virtomir-balance`): an HAProxy that is on the server already stays as it is. UDP goes through an Nginx of its
own in the same way (`virtomir-balance-udp`).

- **Shared** in turn, to the least busy, each client to the same machine, or **the first does the work and the others step in**. For
  databases that is the one to choose; copying the data between them is up to the database (replication), and so is making the spare
  writable.
- Each machine is tried every 3 seconds; after three failures it gets no more connections, and those it had are closed so that
  clients connect again. Machines of this host are followed when their address changes.
- Only the networks you name may come in. The port is opened in firewalld or ufw.
- The page shows who answers, and how much goes through.
- **A second server** can have the same service. The two share a free IPv4 address of a network both are in, which clients connect to;
  keepalived (`virtomir-vrrp`) moves it to the other server within a few seconds when one is gone or its service stops. It stays there
  when the first comes back, so that nobody is cut off twice. Connections that were open have to be made again.
- **UDP**: for DNS, RADIUS and the like, say that each question gets one answer; then a machine that gives none is left out for ten
  seconds. Otherwise nobody can know whether a UDP machine works, and the page does not claim to. The machines see the address of the
  server in the middle, not the client's.

Linux with systemd is needed. Without a second server the one in the middle is a single one: when it is off, so is the service. In a
network that only lets known addresses through (most public clouds), a shared address does not work.

## Ways out

A server that others send their connections through: a browser that should appear to be there, scripts, or machines without internet
of their own. One port speaks SOCKS5 and HTTP (CONNECT), so nearly every program knows it:
`curl -x socks5h://192.168.1.10:1080 https://example.com`, `https_proxy=http://192.168.1.10:1080`.

- **Who may use it** has to be said; there is no "everybody". There is no password either, since both protocols send it unprotected.
  From outside, come through a private network.
- It leads to the internet only, unless you also let it into the networks inside that the server reaches. It never leads to the
  server itself or to a cloud's data about it (169.254.169.254); a name is looked up on the server, and checked after that.
- A small program of VirtoMir's does the work (`virtomir-socks`), with the distribution's Python and without root's rights.

Only TCP goes through; an HTTP proxy for plain `http://` pages is not in it, so use SOCKS for those. Linux with systemd is needed.
Tried on Debian 13 and Fedora 44.

## Servers behind NAT

A server nobody can call can call one that is reachable. VirtoMir makes a script that is run there once, as root; it is shown
once because it holds the key. That key can open one port on the reachable server and do nothing else.
Deleting the tunnel takes the key away; the service on the far server stays until you remove it there.

## Servers behind another server

**Add a server over SSH → Reached through** signs in through a server that is already in the list, as `ssh -J` does. That server only
passes the connection on. Two servers with the same address behind different servers cannot both be added.

## If something goes wrong

Changes to a server's network, firewall or web server are made on trial: the server checks that it can still be reached and puts everything
back by itself if not. A configuration its own program refuses is never loaded.
