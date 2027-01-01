# Customers, metering and invoices

For whoever runs machines for others. Everything here is for admins, under **Customers** and **Invoices**.

## A customer

A customer owns one or more projects. The members of those projects are its people: they sign in as usual and see only
the machines of their projects. A project belongs to one customer at most.

A customer can have a title, a colour, a logo and a domain name of its own. The colour is made darker or lighter where text
could not be read on it. Logos are PNG files of at most 512 KiB; the page converts JPEG and WebP, and SVG is refused because it
can carry scripts. The domain has to point to the host, and a proxy in front needs a certificate for it. Before signing in, the
domain shows the title, the colour and the logo, and nothing else about the customer.

## Metering

Every minute VirtoMir writes down what the machines of each project have: processors, memory, disks, backups, traffic, GPUs
and public IPv4 addresses. A machine that is off counts with its disks and backups. When VirtoMir did not run, those hours are
not charged; the Invoices page says how many they were.

- Months, days and hours are in UTC.
- Only libvirt machines of VirtoMir hosts are metered, not machines of other platforms or clouds.
- The hours are kept in `billing/usage/` of the state folder, one file per month, and come out as CSV:
  `GET /api/v1/business/usage?month=2026-12&format=csv`.

## Prices

A price list has one currency and versions, each valid from a day. New prices begin on a new day, so invoices of earlier months
still add up. Amounts are exact decimal numbers, never floating point; each line is rounded once, halves away from zero.

## Invoices

A month can be invoiced when it is over. An issued invoice gets the next number without gaps and cannot be changed or deleted,
only corrected with a credit note. Each document carries the checksum of the one before, so a changed or missing one is noticed
and shown. Documents can be printed, or fetched as HTML, CSV and JSON.

VirtoMir takes no payments. The documents are **not** electronic invoices in the sense of a law, such as e-Fatura, XRechnung or
Factur-X; ask whoever does your taxes what is needed where you are.

In a cluster, customers, prices and invoices are kept on the host where they were entered. That host asks the others for their
usage, and issues nothing while one of them does not answer.

## Budgets

A project can have a budget per month. Admins are told at 50, 80 and 100 %. On request new catalogue orders are refused once it
is used up. Machines that exist are never switched off by a budget.
