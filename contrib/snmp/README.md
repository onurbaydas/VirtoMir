# SNMP

For monitoring that polls SNMP: LibreNMS, Observium, PRTG, SolarWinds, WhatsUp Gold, Checkmk …

VirtoMir opens no SNMP port of its own. It joins the host's `snmpd` (Net-SNMP) as an AgentX sub-agent, so
its values sit next to the usual ones (interfaces, load, disks). [`VIRTOMIR-MIB.txt`](VIRTOMIR-MIB.txt)
describes them: host CPU and memory, libvirt, a table of machines (state, CPU, memory, disk and network
rates), of storage pools and of cluster members, and whether high availability has its majority.

## Turn it on

*Host settings → SNMP*. VirtoMir installs `snmpd` if it is missing. Then either

- enter a community and the address of the monitoring server: VirtoMir writes
  `/etc/snmp/snmpd.conf.d/virtomir.conf`, which lets that address read `.1.3.6.1.2.1` and VirtoMir's objects; or
- leave the community empty and give access in your own `snmpd.conf`, for example with SNMPv3:

  ```
  createUser monitor SHA-256 "passphrase one" AES "passphrase two"
  view   vm  included .1.3.6.1.2.1
  view   vm  included .1.3.6.1.4.1.8072.9999.9999.8420
  rouser monitor priv -V vm
  ```

Every member of a cluster answers for itself. Try it from the monitoring server:

```bash
snmpwalk -v2c -c COMMUNITY -m +VIRTOMIR-MIB -M +. HOST VIRTOMIR-MIB::virtomirObjects
```

The numbers are below Net-SNMP's area for local use, because VirtoMir has no enterprise number yet. When it
gets one, the MIB changes once; the names stay.

## Traps

*Alerts → Channels → SNMP trap*, v2c or v3 (SHA-256 and AES). `virtomirAlertRaised` and
`virtomirAlertResolved` carry the same objects; `virtomirAlertId` ties the two together. A v3 receiver has to
know the sender's engine ID: the channel's form shows the line for `snmptrapd.conf`.

## LibreNMS

Copy `VIRTOMIR-MIB.txt` to `mibs/virtomir/VIRTOMIR-MIB`, `librenms/os_detection/virtomir.yaml` to
`resources/definitions/os_detection/` and `librenms/os_discovery/virtomir.yaml` to
`resources/definitions/os_discovery/` (older versions: `includes/definitions/` and
`includes/definitions/discovery/`), then discover the host again: `lnms device:discover HOST`. Machines and
pools appear as sensors. Not tried on a real LibreNMS yet; tell us in
[#91](https://github.com/onurbaydas/VirtoMir/issues/91) how it went.

## PRTG

Import `VIRTOMIR-MIB.txt` with Paessler's *MIB Importer* and save the result as an `.oidlib` in PRTG's
`snmplibs` folder. Then add an *SNMP Library* sensor for the tables, or *SNMP Custom* sensors for single
values:

| Value | OID below `1.3.6.1.4.1.8072.9999.9999.8420` | Unit |
| --- | --- | --- |
| Host CPU | `.1.1.4.0` | %, division 100 |
| Memory in use | `.1.1.6.0` | MiB |
| libvirt (1 yes, 2 no) | `.1.1.3.0` | |
| Machines running | `.1.1.8.0` | |
| Critical alerts | `.1.1.10.0` | |
| HA majority (1 yes, 2 no, 3 off) | `.1.1.12.0` | |

For traps, an *SNMP Trap Receiver* sensor on the probe is enough.
