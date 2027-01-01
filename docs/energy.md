# Electricity

VirtoMir counts what each host draws, which machine causes how much of it, what it costs and how much
CO₂ it means. It is on **Health**, under **Electricity**. Nothing has to be switched on, and nothing is
sent anywhere.

## Where the watts come from

VirtoMir asks the best source the host has, once a minute:

| Source | Covers | Needs |
| --- | --- | --- |
| BMC | The whole server, at its power supplies | A server whose BMC can measure (IPMI with DCMI) and `ipmitool` |
| Power meter of the mainboard | The whole server | Some servers have one (ACPI) |
| Processor, for the whole board | The board | Mostly laptops (`psys`) |
| Processor, memory and graphics cards | Only those parts | Nearly every Intel and AMD processor |
| Worked out from the load | The whole host, roughly | Two numbers you enter: watts with nothing to do and under full load |

The table of hosts says which one is used. Where only parts are measured, or nothing (a host that is itself
a virtual machine), open **Price, CO₂ and hosts without a sensor** and enter the two numbers from a
power meter at the socket or from the data sheet. A sensor that covers the whole host beats them.

## Which machine causes it

There is no meter in a virtual machine, so VirtoMir shares the watts out:

- What the host draws **with nothing to do** (the least it drew for a minute in the last seven days it measured, or
  the number you entered) goes by memory.
- What the **load** adds goes by the CPU time each machine used.
- What is left over, free memory and the work of the host itself, stays with the host.

The parts never add up to more than the host. Disks, network cards and graphics cards are not shared
out separately: a machine that keeps a passed-through graphics card busy causes more than it shows.

A machine that moves is counted on each host it ran on, and shown as one row.

## Cost and CO₂

Enter the price of a kWh once; it is the same on every host of the cluster. **Cooling and the room** is the
factor that air conditioning and the like add (known as PUE).

For CO₂ pick the country whose electricity it is. The values are grams of CO₂ equivalents per kWh over the
whole life cycle, averaged over a year. If your supplier tells you its own value, enter that instead.

Data: [Ember, processed by Our World in Data](https://ourworldindata.org/grapher/carbon-intensity-electricity),
CC BY 4.0.

## What is kept

One file per month in VirtoMir's state folder, with one line per day and machine. Time the host was
off, or VirtoMir was not running, is not counted. Up to five minutes are lost when the host is cut off.

## Over the API

```
GET /api/v1/resilience/energy?month=2027-01     this host: watts now, days and machines
GET /api/v1/resilience/energy/settings          price, currency, CO2, entered watts
PUT /api/v1/resilience/energy/settings          admins only
```

Prometheus gets `virtomir_host_electricity_watts` and `virtomir_domain_electricity_watts`.
