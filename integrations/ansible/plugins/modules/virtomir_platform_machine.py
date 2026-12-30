#!/usr/bin/python
# -*- coding: utf-8 -*-
# Copyright: (c) 2026, Onur Baydas
# GNU General Public License v3.0+ (see LICENSE or https://www.gnu.org/licenses/gpl-3.0.txt)

from __future__ import absolute_import, division, print_function

__metaclass__ = type

DOCUMENTATION = r'''
---
module: virtomir_platform_machine
short_description: Start, stop or delete machines of servers added to VirtoMir
description:
  - Works on the machines of Proxmox VE, VMware, Hyper-V and the other platforms whose servers were added to VirtoMir.
  - Without O(state), only reports the machine.
  - Supports check mode.
version_added: "1.4.0"
author:
  - Onur Baydaş (@onurbaydas)
options:
  name:
    description: The machine's name, or its ID on the platform.
    type: str
    required: true
  platform:
    description: The server it is on, like V(proxmox@pve-01). Needed when several servers have a machine of this name.
    type: str
  state:
    description: V(absent) deletes the machine with its disks and needs O(force=true) while it runs.
    type: str
    choices: [running, stopped, absent]
  force:
    description: Cut the power instead of asking the system to shut down.
    type: bool
    default: false
  timeout:
    description: Seconds to wait for the state.
    type: int
    default: 180
  url:
    description: VirtoMir address (or VIRTOMIR_URL).
    type: str
  token:
    description: API token (or VIRTOMIR_TOKEN).
    type: str
  validate_certs:
    description: Check the host's certificate.
    type: bool
    default: true
  host:
    description: Cluster member to manage through url.
    type: str
'''

EXAMPLES = r'''
- name: Shut a Proxmox VE machine down
  onurbaydas.virtomir.virtomir_platform_machine:
    name: web-1
    platform: proxmox@pve-01
    state: stopped
'''

RETURN = r'''
machine:
  description: The machine as the VirtoMir API returns it.
  returned: when it exists
  type: dict
'''

from ansible.module_utils.basic import AnsibleModule

try:
    from ansible_collections.onurbaydas.virtomir.plugins.module_utils.virtomir import (
        APIError, Client, common_args
    )
except ImportError:
    from ..module_utils.virtomir import APIError, Client, common_args


def main():
    args = common_args()
    args.update(
        name=dict(type='str', required=True),
        platform=dict(type='str'),
        state=dict(type='str', choices=['running', 'stopped', 'absent']),
        force=dict(type='bool', default=False),
        timeout=dict(type='int', default=180),
    )
    module = AnsibleModule(argument_spec=args, supports_check_mode=True)
    p = module.params
    c = Client(module)
    state = p.get('state')
    try:
        m = c.platform_machine(p['name'], p.get('platform'))
        if m is None:
            if state == 'absent':
                module.exit_json(changed=False)
            module.fail_json(msg='Machine %s not found on any added server' % p['name'])
        if m.get('state') == 'unknown':
            module.fail_json(msg='%s does not answer, so the state of %s is not known' % (m['hypervisor'], m['name']))
        if state is None or state == m.get('state'):
            module.exit_json(changed=False, machine=m)
        if state == 'absent' and m.get('state') != 'stopped' and not p['force']:
            module.fail_json(msg='%s is %s; stop it first or set force' % (m['name'], m.get('state')))
        if module.check_mode:
            module.exit_json(changed=True, machine=m)
        if state == 'running':
            c.platform_action(m, 'resume' if m.get('state') == 'paused' else 'start')
        elif m.get('state') != 'stopped':
            c.platform_action(m, 'poweroff' if p['force'] else 'shutdown')
        if state == 'absent':
            c.wait_platform_state(m, 'stopped', p['timeout'])
            c.delete_platform_machine(m)
            module.exit_json(changed=True)
        module.exit_json(changed=True, machine=c.wait_platform_state(m, state, p['timeout']))
    except APIError as e:
        module.fail_json(msg=str(e), status=e.status)


if __name__ == '__main__':
    main()
