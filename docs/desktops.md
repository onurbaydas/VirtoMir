# Desktops

*Experimental.* A pool makes desktops from one template and keeps some of them ready. People open theirs in the browser, under **My desktops**.

## Setting up a pool

1. Install a machine the way everybody should get it, and turn it into a template on its page. Prepare Windows with Sysprep first, so that each desktop has an identity of its own.
2. **Self-service → Desktops → New pool**: a name, the template, how many desktops at most, and how many always wait ready.
3. Choose who may use it: users or groups, from this host, a directory or single sign-on. They can sign in with that alone, and see their desktop and nothing else.

There are two kinds:

- **Personal**: whoever gets a desktop keeps it, with everything on it. Only an admin deletes it.
- **As new every time**: a desktop is deleted when its user gives it back, when they shut it down from inside, or some time after they closed its screen. What was saved on it is gone.

Desktops are linked clones: they are made in seconds and only take the space of what changes on them. They stay on the host that has the template.

## Good to know

- **When nobody uses them.** After the minutes you choose, a closed personal desktop is shut down, and starts again when its user comes back. Only screens opened in VirtoMir count. If people connect with a remote desktop program instead, set the minutes to 0.
- **Remote desktop programs.** *RDP file* opens the desktop in the program of your own computer. Remote desktop has to be switched on inside, and your computer has to reach the desktop's network.
- **A new template.** Choose another template in the pool: desktops nobody has are made again from it, those in use stay as they are.
- **Memory.** A pool is refused when all of its desktops together need more memory than the host has.
- **Permissions.** Roles do not open the pools: viewers and operators need the permission too, only admins do not. Taking it away closes the desktop to its user at once; the desktop itself stays until an admin deletes it.
- **Clusters.** Each host has its own pools. People see those of all hosts in one list.
