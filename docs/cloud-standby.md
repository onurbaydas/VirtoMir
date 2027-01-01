# Cloud standby

*Experimental, and it costs money.* A cloud account can be the second site of a host, in two ways. Both are under **Datacenter → Cloud standby**, for admins. Accounts are added under Servers and platforms ([Public clouds](clouds.md)).

The code follows the clouds' published APIs and is tested against stand-ins, **not yet with real accounts**. Set a spending limit at the cloud, and try it with a machine you can lose before you rely on it.

## Copies ready in a cloud

Choose a machine, an account of AWS, Azure, Google Cloud or Oracle Cloud, how often a copy is made, and how many are kept. The machine keeps running: a copy shows one moment of it.

- **AWS** gets only the blocks that changed since the last copy. The other clouds get the whole machine every time.
- A new copy is complete before the oldest is deleted. When a copy fails, the older ones stay and admins are told.
- The copies are images (AWS, Google, Oracle) or managed disks (Azure). The cloud charges for their space.

**Start there** makes a machine from the newest copy: the cheapest size that is large enough, or the one named in the plan, with SSH and the ports of the plan open. What was written here after that copy is not in it. Point your DNS names at the new address yourself.

While it runs there, no copies are made, so the one it was started from is not pushed out.

**Coming back:** switch the machine in the cloud off, choose *Copy here* on its page, and start the copy. Then *Delete it there* and delete the old machine here.

**When this host itself is lost:** the plan is lost with it, the copies are not. Add the same account to any other VirtoMir; under Servers and platforms → New machine the copies are among the images, marked as your own. So keep the account's key somewhere else too.

Try it now and then: start a copy, look whether your application works, and delete it there.

Before you rely on it, read [Before a machine changes places](clouds.md#before-a-machine-changes-places): Windows needs the cloud's drivers in it, and fixed addresses inside the machine do not work there.

## Extra machines when it is busy

A rule watches the processor or memory of this host, or of one machine. Above the upper limit for some minutes it makes one machine in the cloud, and another after the same time, up to the most you allow. Below the lower limit for as long it deletes them again, the newest first.

- The image has to have your application in it, and start it by itself: a copy of a machine from here, for example. Nothing is installed on it.
- With a TCP service of [Connections](connections.md), the rule adds the machine to it and takes it out before it is deleted. The port is opened to everybody in the cloud, so the application has to stand that.
- Anything on these machines is lost when they are deleted. They are for work that keeps its data elsewhere.
- VirtoMir writes a machine's name down before it makes it. If it stops in the middle, it finds the machine by that name and deletes it. It never touches machines it did not make.
- After an error it waits ten minutes, and tells admins once.

A rule that is switched off or deleted deletes its machines. If this host dies, they run on and are billed: delete them in the cloud's console. Their names start with the rule's.
