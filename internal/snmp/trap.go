package snmp

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/gosnmp/gosnmp"
)

// Alert is an alert as a trap.
type Alert struct {
	ID, Kind, Severity, Subject, Message string
	Resolved                             bool
}

// Receiver is where traps go.
type Receiver struct {
	Address string // host or host:port; the port is 162
	Version string // v2c or v3
	// Secret is the community (v2c), or the passphrase for authentication (SHA-256) and
	// encryption (AES) of User (v3).
	Secret string
	User   string
}

// Check tells what is wrong with a receiver.
func (r Receiver) Check() error {
	host, port, err := r.split()
	switch {
	case err != nil || host == "" || port == 0:
		return errors.New("the trap receiver is a host name or address, with :port if it is not 162")
	case r.Version != "v2c" && r.Version != "v3":
		return errors.New("the SNMP version is v2c or v3")
	case r.Version == "v2c" && r.Secret == "":
		return errors.New("give the community")
	case r.Version == "v3" && r.User == "":
		return errors.New("give the SNMPv3 user")
	case r.Version == "v3" && len(r.Secret) < 8:
		return errors.New("an SNMPv3 passphrase has at least 8 characters")
	}
	return nil
}

func (r Receiver) split() (string, uint16, error) {
	if ip := net.ParseIP(r.Address); ip != nil {
		return r.Address, 162, nil
	}
	host, p, err := net.SplitHostPort(r.Address)
	if err != nil {
		h, _, err := net.SplitHostPort(r.Address + ":162")
		return h, 162, err
	}
	port, err := strconv.ParseUint(p, 10, 16)
	return host, uint16(port), err
}

// EngineID names this host as the sender of SNMPv3 traps; the receiver has to know it.
func EngineID() string {
	host, _ := os.Hostname()
	name := "virtomir-" + host
	return "\x80\x00\x1f\x88\x04" + name[:min(len(name), 27)] // RFC 3411: Net-SNMP's number, text
}

// clock is the engine's boots and time. Together they only ever go up, without a file to
// keep them in: receivers refuse a trap that seems older than the last one.
func clock(now time.Time) (boots, seconds uint32) {
	t := max(now.Unix()-1700000000, 0)
	return uint32(t >> 20), uint32(t & (1<<20 - 1))
}

// Send sends an alert as a trap. Nobody confirms a trap; the only errors are local ones.
func Send(r Receiver, a Alert) error {
	if err := r.Check(); err != nil {
		return err
	}
	host, port, _ := r.split()
	g := &gosnmp.GoSNMP{Target: host, Port: port, Transport: "udp", Timeout: 5 * time.Second, Retries: 0, MaxOids: gosnmp.MaxOids}
	if r.Version == "v2c" {
		g.Version, g.Community = gosnmp.Version2c, r.Secret
	} else {
		boots, seconds := clock(time.Now())
		g.Version, g.SecurityModel, g.MsgFlags = gosnmp.Version3, gosnmp.UserSecurityModel, gosnmp.AuthPriv
		g.SecurityParameters = &gosnmp.UsmSecurityParameters{UserName: r.User,
			AuthoritativeEngineID: EngineID(), AuthoritativeEngineBoots: boots, AuthoritativeEngineTime: seconds,
			AuthenticationProtocol: gosnmp.SHA256, AuthenticationPassphrase: r.Secret,
			PrivacyProtocol: gosnmp.AES, PrivacyPassphrase: r.Secret}
	}
	if err := g.Connect(); err != nil {
		return fmt.Errorf("SNMP trap: %w", err)
	}
	defer g.Conn.Close()
	kind := uint32(1)
	if a.Resolved {
		kind = 2
	}
	name, _ := os.Hostname()
	severity := map[string]int{"info": 1, "warning": 2, "critical": 3}[a.Severity]
	vars := []gosnmp.SnmpPDU{{Name: ".1.3.6.1.6.3.1.1.4.1.0", Type: gosnmp.ObjectIdentifier, Value: dotted(notifications.with(kind))}}
	for i, v := range []any{name, a.ID, a.Kind, severity, a.Subject, a.Message} {
		p := gosnmp.SnmpPDU{Name: dotted(alertObjects.with(uint32(i)+1, 0)), Type: gosnmp.OctetString, Value: v}
		if n, ok := v.(int); ok {
			p.Type, p.Value = gosnmp.Integer, n
		} else if s := v.(string); len(s) > 255 {
			p.Value = s[:255]
		}
		vars = append(vars, p)
	}
	if _, err := g.SendTrap(gosnmp.SnmpTrap{Variables: vars}); err != nil {
		return fmt.Errorf("SNMP trap: %w", err)
	}
	return nil
}

func dotted(o OID) string {
	s := ""
	for _, n := range o {
		s += "." + strconv.FormatUint(uint64(n), 10)
	}
	return s
}
