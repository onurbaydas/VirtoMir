# Workflows

*Experimental. Found under Operations → Workflows, for administrators.*

A workflow is a list of steps VirtoMir does one after the other. Press **New workflow** and start from a template
(update safely, start a machine again when it is down, back up with a service stopped) or from nothing.

## What starts it

- **By hand**: the button **Run now**. Every workflow has it, unless it works on the machine of an alert.
- **At a time**: daily, weekly or every few hours, in the host's time. A time that passed while VirtoMir was off is not made up for.
- **On an alert**: when one of the chosen alerts opens, for any machine or only for some. The alert has to be switched on under Alerts. The same alert starts a workflow at most once in ten minutes, so a restart that does not help does not go round in circles.
- **When another system calls**: VirtoMir makes a secret and shows the `curl` command, once.

Only one run of a workflow goes on at a time.

## Steps

| Step | What it does |
|---|---|
| Switch a machine on or off | Start, restart, cut the power, or shut down and wait until it is off |
| Take a snapshot | And keep only the newest few of this workflow; your own snapshots are never touched |
| Back up | A full backup to the usual place, and wait until it is done |
| Run a command in a machine | A `/bin/sh` script as root in a Linux machine, through its guest agent. It may take as long as you allow. `VIRTOMIR_MACHINE`, `VIRTOMIR_WORKFLOW` and `VIRTOMIR_ALERT` are set |
| Wait until something is ready | Until the system answers, a port answers, or the machine is off |
| Wait some time | Seconds |
| Call another system | A POST with JSON; an answer other than 2xx is a failure |
| Send a message | To the channels of the Alerts page |
| Ask a person | The run waits until an administrator presses **Go on** |

A step that works on several machines does them one after the other. In messages `{workflow}`, `{alert}` and `{error}`
are filled in.

## When a step fails

The rest is not done, and the steps under **When a step fails** run instead. Without a message among them, VirtoMir
tells the alert channels itself. **Go on even if this fails** makes a step count as done either way. Each step fails by
itself after the time you set; a script may then still run in the machine, and the run says so.

**Stop** ends a run without the steps for failures. When VirtoMir itself ends in the middle, the run is marked as
stopped and nothing is repeated. The last 20 runs are kept with what each step said.

## Safety

- Only administrators see, change and start workflows: a step can run anything as root in a machine.
- Nothing runs on the host itself.
- What needs [a second administrator's approval](approvals.md) is refused in a workflow.
- Do not write passwords into scripts or messages: they are kept in VirtoMir's state folder and shown to every administrator.
- Every change a step makes is in the activity log under the workflow's name.
