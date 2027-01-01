# Approvals and limited rights

*New and experimental: tried with tests, not yet in a large installation.*

## A second person for powerful actions

An administrator chooses under **Approvals → Rules** what needs a second person: deleting machines, disks or backups, going back over a machine, switching firewalls off or changing them, ways into servers (private networks, published sites), users and permissions, raw definitions and commands, and where logs and alerts go. Changing these rules then always needs one, too.

- The request is kept exactly as it was sent, encrypted on the host. Whoever approves sees the method, the path and the body with secrets blanked out, and a fingerprint of all of it. Only the request with that fingerprint runs.
- It runs **once**, as the person who asked, with the rights they have **at that moment**. If they lost a role, or their API token was revoked, it fails. If VirtoMir stops while it runs, it is not run again; its state is then "unknown" and you look for yourself.
- Nobody approves their own request, and API tokens approve nothing. The approver signs in to the web UI as an administrator.
- A request that nobody answers lapses after the time in the rules, 1 hour to 7 days.
- With a single administrator the rules cannot be switched on: nobody could approve. `root` does not count, because people share it.
- **It cannot wait** lets an administrator run their own request at once, with a reason. It goes to every alert channel and to the activity log, and stays on the page until another administrator has taken note.

A held request is answered with HTTP status `428` and `{"code": "approval", "approval": "<id>"}`, so a script sees that nothing was done yet. Ask `GET /api/v1/approvals/<id>` for what became of it.

### What it does not do

- The rules belong to one host. In a cluster, set them on each. What needs approval on another member has to be asked for while signed in there.
- Letting a device into a private network and making a tunnel are not held: the answer shows a key once, and a held request has no answer to show it in.
- Shells and consoles are not held, and neither are file uploads to servers. Somebody with root on the host can get around everything here.
- Requests of more than 256 KiB that would need approval are refused.

## Rights for a limited time

Under **Approvals → Limited rights** an administrator gives somebody rights on one machine until a time at most 30 days away. Others ask for a right on a machine they can see, for at most 7 days, with a reason; an administrator gives or refuses it, but not to themselves.

A right that has ended no longer counts from that second, and VirtoMir removes it and writes that to the activity log. The holder can end it earlier. A console that is already open stays open until it is closed. Through the API the same works for a server, project, pool or network, never for the whole cluster.
