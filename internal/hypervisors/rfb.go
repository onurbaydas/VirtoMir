package hypervisors

import (
	"crypto/des" //nolint:gosec // what VNC authentication is made of
	"encoding/binary"
	"io"
	"math/bits"
	"strings"
	"time"
)

// JoinScreen signs in to the VNC server of s and tells down, a VNC client, that no password is
// needed: the browser never learns it. Afterwards both sides can be copied to each other; the
// next message is the client's ClientInit.
func JoinScreen(s Screen, down io.ReadWriter) error {
	_ = s.Conn.SetDeadline(time.Now().Add(20 * time.Second))
	defer func() { _ = s.Conn.SetDeadline(time.Time{}) }()
	up := s.Conn
	hello := make([]byte, 12)
	if _, err := io.ReadFull(up, hello); err != nil {
		return refusedf("the screen does not answer: %v", err)
	}
	v := string(hello)
	if !strings.HasPrefix(v, "RFB 00") {
		return refusedf("the screen does not speak VNC")
	}
	minor := 8
	switch {
	case v < "RFB 003.007": // 3.3, and whatever calls itself 3.5
		minor = 3
	case v < "RFB 003.008":
		minor = 7
	}
	if _, err := io.WriteString(up, map[int]string{3: "RFB 003.003\n", 7: "RFB 003.007\n", 8: "RFB 003.008\n"}[minor]); err != nil {
		return err
	}
	reason := func() error {
		var n uint32
		if err := binary.Read(up, binary.BigEndian, &n); err != nil || n > 4096 {
			return refusedf("the screen refused the connection")
		}
		b := make([]byte, n)
		_, _ = io.ReadFull(up, b)
		return refusedf("the screen refused the connection: %s", b)
	}
	kind := byte(0)
	if minor == 3 {
		var t uint32
		if err := binary.Read(up, binary.BigEndian, &t); err != nil {
			return err
		}
		if t == 0 {
			return reason()
		}
		kind = byte(t)
	} else {
		n := make([]byte, 1)
		if _, err := io.ReadFull(up, n); err != nil {
			return err
		}
		if n[0] == 0 {
			return reason()
		}
		types := make([]byte, n[0])
		if _, err := io.ReadFull(up, types); err != nil {
			return err
		}
		for _, t := range types {
			if t == 2 && s.Password != "" || t == 1 && kind != 2 {
				kind = t
			}
		}
		if kind == 0 {
			if strings.IndexByte(string(types), 2) >= 0 {
				return refusedf("the screen asks for a VNC password VirtoMir does not know")
			}
			return refusedf("the screen wants a sign-in VirtoMir does not know")
		}
		if _, err := up.Write([]byte{kind}); err != nil {
			return err
		}
	}
	if kind == 2 {
		challenge := make([]byte, 16)
		if _, err := io.ReadFull(up, challenge); err != nil {
			return err
		}
		var key [8]byte
		copy(key[:], s.Password)
		for i := range key {
			key[i] = bits.Reverse8(key[i])
		}
		c, err := des.NewCipher(key[:]) //nolint:gosec // the protocol has nothing else
		if err != nil {
			return err
		}
		c.Encrypt(challenge[:8], challenge[:8])
		c.Encrypt(challenge[8:], challenge[8:])
		if _, err := up.Write(challenge); err != nil {
			return err
		}
	}
	if kind == 2 || minor == 8 {
		var result uint32
		if err := binary.Read(up, binary.BigEndian, &result); err != nil {
			return err
		}
		if result != 0 {
			return refusedf("the screen did not accept the password")
		}
	}

	if _, err := io.WriteString(down, "RFB 003.008\n"); err != nil {
		return err
	}
	if _, err := io.ReadFull(down, hello); err != nil {
		return err
	}
	if string(hello) < "RFB 003.007" {
		return invalidf("this VNC client is too old")
	}
	if _, err := down.Write([]byte{1, 1}); err != nil {
		return err
	}
	if _, err := io.ReadFull(down, hello[:1]); err != nil {
		return err
	}
	if string(hello[4:11]) == "003.007" {
		return nil
	}
	_, err := down.Write([]byte{0, 0, 0, 0})
	return err
}
