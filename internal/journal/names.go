package journal

import "regexp"

// targetRE are the disk names libvirt gives: vda, sdb, hdc, nvme0n1.
var targetRE = regexp.MustCompile(`^[a-z][a-z0-9]{1,15}$`)
