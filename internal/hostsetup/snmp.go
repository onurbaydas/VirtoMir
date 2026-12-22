package hostsetup

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// SNMPAccess says who may ask the host's snmpd for VirtoMir's objects. Without a community
// the file only opens the AgentX socket, and snmpd's own rules decide.
type SNMPAccess struct {
	Community string `json:"community"`
	// From is a network or address; Listen the address snmpd answers on besides its own ones.
	From   string `json:"from"`
	Listen string `json:"listen"`
}

const snmpDropIn = "/etc/snmp/snmpd.conf.d/virtomir.conf"

var communityRE = regexp.MustCompile(`^[A-Za-z0-9_.:/+@!%=-]{1,64}$`)

func (a SNMPAccess) text(root string) (string, error) {
	b := "# Written by VirtoMir (Host settings, SNMP). Changes here are overwritten.\nmaster agentx\n"
	if a.Community == "" {
		return b, nil
	}
	if !communityRE.MatchString(a.Community) {
		return "", fmt.Errorf("%w: a community is 1 to 64 letters, digits and . _ - : / + @ ! %% =", ErrInvalid)
	}
	from, err := netip.ParsePrefix(a.From)
	if err != nil {
		ip, err := netip.ParseAddr(a.From)
		if err != nil {
			return "", fmt.Errorf("%w: say which address or network may ask, like 10.0.0.0/24", ErrInvalid)
		}
		from = netip.PrefixFrom(ip, ip.BitLen())
	}
	if from.Bits() == 0 {
		return "", fmt.Errorf("%w: a community is no real protection; allow only the network of your monitoring", ErrInvalid)
	}
	rule, listen := "rocommunity", "udp:"
	if from.Addr().Is6() {
		rule, listen = "rocommunity6", "udp6:"
	}
	b += "view virtomir included .1.3.6.1.2.1\nview virtomir included " + root + "\n" +
		fmt.Sprintf("%s %s %s -V virtomir\n", rule, a.Community, from.Masked())
	if a.Listen != "" {
		ip, err := netip.ParseAddr(a.Listen)
		if err != nil {
			return "", fmt.Errorf("%w: %q is no address of this host", ErrInvalid, a.Listen)
		}
		if ip.Is6() {
			b += "agentaddress " + listen + "[" + ip.String() + "]:161\n"
		} else {
			b += "agentaddress " + listen + ip.String() + ":161\n"
		}
	}
	return b, nil
}

// ConfigureSNMP writes the configuration and restarts snmpd; one snmpd does not start with is
// taken back.
func (s *Setup) ConfigureSNMP(ctx context.Context, a SNMPAccess, root string) error {
	text, err := a.text(root)
	if err != nil {
		return err
	}
	file, main := s.path(snmpDropIn), s.path("/etc/snmp/snmpd.conf")
	conf, err := os.ReadFile(main)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	old, oldErr := os.ReadFile(file)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(file, 0o600); err != nil { // it holds the community
		return err
	}
	include := false
	for _, l := range strings.Split(string(conf), "\n") {
		f := strings.Fields(l)
		include = include || len(f) == 2 && (f[0] == "includeDir" && filepath.Clean(f[1]) == filepath.Dir(snmpDropIn) || f[0] == "includeFile" && f[1] == snmpDropIn)
	}
	if !include {
		mode := os.FileMode(0o600)
		if st, err := os.Stat(main); err == nil {
			mode = st.Mode().Perm()
		}
		if err := os.WriteFile(main, append(conf, []byte("\nincludeFile "+snmpDropIn+"\n")...), mode); err != nil {
			return err
		}
	}
	restart := func() error {
		if _, err := s.Run.Run(ctx, "systemctl", "enable", "snmpd"); err != nil {
			return err
		}
		if _, err := s.Run.Run(ctx, "systemctl", "restart", "snmpd"); err != nil {
			return err
		}
		select { // it starts first and reads its addresses then
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
		_, err := s.Run.Run(ctx, "systemctl", "is-active", "--quiet", "snmpd")
		return err
	}
	if err := restart(); err != nil {
		if oldErr == nil {
			_ = os.WriteFile(file, old, 0o600)
		} else {
			_ = os.Remove(file)
		}
		_ = restart()
		return fmt.Errorf("snmpd does not start with these settings, so they were taken back (is %s already in use by another program?): %w", "UDP port 161", err)
	}
	return nil
}
