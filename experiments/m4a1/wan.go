//go:build linux

// Command wan probes only the disposable M4A.1 WAN. Always compare the
// printed markers with backend receipts and an independent PF observation.
package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func isolated() bool {
	host, err := os.Hostname()
	if err != nil || host != "lab-host" {
		return false
	}
	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 2 {
		return false
	}
	dev, err := net.InterfaceByName("wan0")
	if err != nil || dev.Flags&net.FlagUp == 0 {
		return false
	}
	addrs, err := dev.Addrs()
	if err != nil {
		return false
	}
	seen := false
	for _, addr := range addrs {
		if addr.String() == "10.40.0.1/24" {
			seen = true
			continue
		}
		ip, _, err := net.ParseCIDR(addr.String())
		if err != nil || !ip.IsLinkLocalUnicast() {
			return false
		}
	}
	routes, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return false
	}
	lines := strings.Split(strings.TrimSpace(string(routes)), "\n")
	if len(lines) != 2 {
		return false
	}
	route := strings.Fields(lines[1])
	return seen && len(route) >= 8 && route[0] == "wan0" && route[1] == "0000280A" && route[7] == "00FFFFFF"
}

func blocked(err error) bool {
	var e net.Error
	return errors.Is(err, syscall.ECONNREFUSED) || errors.As(err, &e) && e.Timeout()
}

func probe(protocol, prefix string, port int, open bool) error {
	ip := net.ParseIP("10.40.0.1")
	dial := net.Dialer{Timeout: 2 * time.Second, LocalAddr: &net.TCPAddr{IP: ip, Port: port}}
	if protocol == "udp" {
		dial.LocalAddr = &net.UDPAddr{IP: ip, Port: port}
	}
	marker := rand.Text()[:15]
	data := marker + "\n"
	fmt.Printf("%s %d %s %x ", strings.ToUpper(protocol), port, marker, data)
	c, err := dial.Dial(protocol+"4", "10.40.0.2:56301")
	if err != nil {
		if !open && protocol == "tcp" && blocked(err) {
			fmt.Println("no-connect")
			return nil
		}
		return err
	}
	defer c.Close()
	if err = c.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	if _, err = io.WriteString(c, data); err != nil {
		return err
	}
	if protocol == "tcp" && !open {
		return errors.New("unexpected TCP connection")
	}
	want := prefix + data
	buf := make([]byte, 128)
	var n int
	if protocol == "udp" {
		n, err = c.Read(buf)
	} else {
		n, err = io.ReadFull(c, buf[:len(want)])
	}
	if !open && n == 0 && blocked(err) {
		fmt.Println("no-reply")
		return nil
	}
	if err != nil {
		return err
	}
	if !open || string(buf[:n]) != want {
		return fmt.Errorf("unexpected reply (%d bytes)", n)
	}
	fmt.Println("echo-ok")
	return nil
}

func main() {
	log.SetFlags(0)
	if len(os.Args) != 4 || !isolated() {
		log.Fatal("requires en4wan: wan fixed|lb pair|tcp|udp|empty first-source-port")
	}
	prefix, ok := map[string]string{"fixed": "", "lb": "a:"}[os.Args[1]]
	stage := os.Args[2]
	first, err := strconv.Atoi(os.Args[3])
	if !ok || err != nil || first < 40000 || first > 59996 || (stage != "pair" && stage != "tcp" && stage != "udp" && stage != "empty") {
		log.Fatal("invalid probe arguments")
	}
	for i := range 4 {
		p := []string{"tcp", "udp"}[i%2]
		if err := probe(p, prefix, first+i, stage == "pair" || stage == p); err != nil {
			log.Fatal(err)
		}
	}
}
