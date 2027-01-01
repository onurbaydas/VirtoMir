package power

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

const wakeMagic = 1 << 5 // WAKE_MAGIC

// wolInfo is struct ethtool_wolinfo.
type wolInfo struct {
	cmd, supported, opts uint32
	password             [6]byte
	_                    [2]byte
}

func wol(name string, info *wolInfo) error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var req struct {
		name [unix.IFNAMSIZ]byte
		data unsafe.Pointer
		_    [16]byte
	}
	copy(req.name[:unix.IFNAMSIZ-1], name)
	req.data = unsafe.Pointer(info)
	_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCETHTOOL, uintptr(unsafe.Pointer(&req)))
	runtime.KeepAlive(info)
	if e != 0 {
		return e
	}
	return nil
}

// Cards lists this host's network cards with a cable that can switch it on.
func Cards() []Card {
	ifs, _ := net.Interfaces()
	var out []Card
	for _, i := range ifs {
		if _, err := os.Stat(filepath.Join("/sys/class/net", i.Name, "device")); err != nil || len(i.HardwareAddr) != 6 || i.Flags&net.FlagRunning == 0 {
			continue
		}
		info := wolInfo{cmd: unix.ETHTOOL_GWOL}
		if wol(i.Name, &info) != nil || info.supported&wakeMagic == 0 {
			continue
		}
		mac := i.HardwareAddr
		if perm := permanent(i.Name); perm != nil {
			mac = perm // in a bond the cards share an address; they wake for their own
		}
		out = append(out, Card{Name: i.Name, MAC: mac.String()})
	}
	return out
}

// permanent is the address a bonded card was made with.
func permanent(name string) net.HardwareAddr {
	raw, err := os.ReadFile(filepath.Join("/sys/class/net", name, "bonding_slave", "perm_hwaddr"))
	if err != nil {
		return nil
	}
	hw, _ := net.ParseMAC(string(trim(raw)))
	if len(hw) != 6 {
		return nil
	}
	return hw
}

func trim(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return b
}

// Arm makes the cards wake the host for a magic packet, next to what they already wake for.
func Arm(cards []Card) error {
	var last error
	ok := false
	for _, c := range cards {
		info := wolInfo{cmd: unix.ETHTOOL_GWOL}
		if last = wol(c.Name, &info); last != nil {
			continue
		}
		if info.opts&wakeMagic == 0 {
			info.cmd = unix.ETHTOOL_SWOL
			info.opts |= wakeMagic
			if last = wol(c.Name, &info); last != nil {
				continue
			}
		}
		ok = true
	}
	if ok {
		return nil
	}
	return last
}
