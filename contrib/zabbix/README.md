# Zabbix template

`virtomir_template.yaml` is for Zabbix 7.0 LTS and newer. It needs no agent: the Zabbix server (or a proxy)
asks VirtoMir over HTTPS, twice a minute, and takes every value from that one answer.

What you get:

- **Host**: CPU, memory, disk and network rates, open alerts, version, and whether libvirt, the state
  directory and (with high availability) the cluster quorum are fine.
- **Machines**, found by themselves: state, CPU, memory, and the rates of each disk and adapter.
- **Storage pools**, found by themselves: active, capacity, used and free.
- **Triggers**: no data for 5 minutes, libvirt not answering, state directory not writable, quorum lost, host
  CPU or memory above 90 % for 10 minutes, critical alerts open, a machine that starts with the host is not
  running, a machine's CPU above 95 % for 15 minutes, a pool that is not active or has less than 10 % free.
- A dashboard on the host.

## Set it up

1. In VirtoMir: **Account → API tokens**, create a token with the **viewer** role and copy it.
2. In Zabbix: **Data collection → Templates → Import**, choose `virtomir_template.yaml`.
3. **Data collection → Hosts → Create host**: any name, any host group, template **VirtoMir by HTTP**, no
   interface. On the **Macros** tab set
   - `{$VIRTOMIR.URL}`: the address you open VirtoMir at, for example `https://hv-01.example.org:8420`
   - `{$VIRTOMIR.TOKEN}`: the token (keep its type at *Secret text*)
4. With VirtoMir's own, self-signed certificate, let the Zabbix server trust it. Copy `cert.pem` from the `tls`
   folder of VirtoMir's state directory to the Zabbix server, then on Debian and Ubuntu:

   ```sh
   sudo cp cert.pem /usr/local/share/ca-certificates/virtomir.crt && sudo update-ca-certificates
   ```

   and on RHEL and its relatives:

   ```sh
   sudo cp cert.pem /etc/pki/ca-trust/source/anchors/virtomir.crt && sudo update-ca-trust
   ```

The first values come within a minute. If they do not, the **Metrics** item of the host shows the reason.

In a cluster, add one Zabbix host per member, each with its own address and token: a member that is down is
then reported as itself.

## Adjust

Limits, the interval and the machines to watch are macros; set them on the host.
`{$VIRTOMIR.MACHINE.NOT_MATCHES}` is a regular expression of machine names to leave out, for example `^test-`.

Tested with Zabbix 7.0.9.
