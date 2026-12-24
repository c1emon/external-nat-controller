// Lab-only PCP v2 MAP probe. Run inside the isolated client namespace.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"
)

var be = binary.BigEndian

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func number(s string, bits int) uint64 {
	n, err := strconv.ParseUint(s, 10, bits)
	check(err)
	return n
}

func nonce(path string, creating bool) []byte {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) && creating {
		b = make([]byte, 12)
		_, err = rand.Read(b)
		check(err)
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		check(e)
		_, err = f.Write(b)
		check(err)
		check(f.Close())
	} else {
		check(err)
	}
	if len(b) != 12 {
		check(fmt.Errorf("invalid nonce file"))
	}
	return b
}

func request(client, vip, ext net.IP, proto byte, port uint16, life uint32, id []byte) []byte {
	b := make([]byte, 80)
	b[0], b[1] = 2, 1
	be.PutUint32(b[4:], life)
	copy(b[8:24], client.To16())
	copy(b[24:36], id)
	b[36] = proto
	be.PutUint16(b[40:], 443)
	b[60], b[63] = 1, 16 // THIRD_PARTY
	copy(b[64:], vip.To16())
	if life != 0 {
		be.PutUint16(b[42:], port)
		copy(b[44:60], ext.To16())
		b = append(b, 2, 0, 0, 0) // PREFER_FAILURE
	}
	return b
}

func main() {
	self, err := os.Stat("/proc/self/ns/net")
	check(err)
	lab, err := os.Stat("/run/netns/client")
	check(err)
	if !os.SameFile(self, lab) {
		check(fmt.Errorf("run inside the lab client namespace"))
	}
	if len(os.Args) != 6 {
		check(fmt.Errorf("usage: probe tcp|udp VIP EXTERNAL_PORT LIFETIME NONCE_FILE"))
	}
	proto := map[string]byte{"tcp": 6, "udp": 17}[os.Args[1]]
	vip := net.ParseIP(os.Args[2])
	port, life := uint16(number(os.Args[3], 16)), uint32(number(os.Args[4], 32))
	if proto == 0 || vip == nil || (life != 0 && port == 0) {
		check(fmt.Errorf("invalid protocol, address or port"))
	}
	gw, ext := "192.0.2.1:5351", net.ParseIP("11.0.0.1")
	if vip.To4() == nil {
		gw, ext = "[2001:db8:1::1]:5351", vip
		if port != 443 {
			ext = net.ParseIP("2001:db8:2::1")
		}
	}
	c, e := net.DialTimeout("udp", gw, 2*time.Second)
	check(e)
	defer c.Close()
	client := c.LocalAddr().(*net.UDPAddr).IP
	req := request(client, vip, ext, proto, port, life, nonce(os.Args[5], life != 0))
	check(c.SetDeadline(time.Now().Add(3 * time.Second)))
	_, e = c.Write(req)
	check(e)
	b := make([]byte, 1100)
	n, e := c.Read(b)
	check(e)
	if n < 24 || b[0] != 2 || b[1] != 129 {
		check(fmt.Errorf("unexpected response"))
	}
	fmt.Printf("client=%s code=%d lifetime=%d epoch=%d", client, b[3], be.Uint32(b[4:]), be.Uint32(b[8:]))
	if n >= 60 {
		fmt.Printf(" external=%s", net.JoinHostPort(net.IP(b[44:60]).String(), strconv.Itoa(int(be.Uint16(b[42:])))))
	}
	fmt.Println()
	if b[3] != 0 {
		os.Exit(2)
	}
	if n < 60 || !bytes.Equal(b[24:42], req[24:42]) {
		check(fmt.Errorf("mismatched MAP response"))
	}
	if life == 0 && be.Uint32(b[4:]) != 0 {
		check(fmt.Errorf("nonzero deletion lifetime"))
	}
	if life > 0 && (!bytes.Equal(b[42:60], req[42:60]) || be.Uint32(b[4:]) == 0) {
		check(fmt.Errorf("unexpected assignment"))
	}
}
