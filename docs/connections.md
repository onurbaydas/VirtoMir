# Connections

*Experimental: not yet tried with real servers, name servers or certificate authorities.*
**Operations → Connections** joins [the servers VirtoMir manages](servers.md), lets phones and laptops in and publishes sites.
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
