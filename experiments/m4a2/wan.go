//go:build linux

// Command wan verifies fresh connections from the isolated M4A.2 WAN.
// The independent observer also checks PF and the receiver's own receipts.
package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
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
	name, err := exec.Command("/usr/sbin/ip", "netns", "identify").Output()
	if err != nil || strings.TrimSpace(string(name)) != "en6wan" {
		return false
	}
	ifs, err := net.Interfaces()
	if err != nil || len(ifs) != 2 {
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
	var v4, v6 bool
	for _, a := range addrs {
		switch a.String() {
		case "10.40.0.1/24":
			v4 = true
		case "fd40::1/64":
			v6 = true
		default:
			ip, _, err := net.ParseCIDR(a.String())
			if err != nil || !ip.IsLinkLocalUnicast() {
				return false
			}
		}
	}
	for _, f := range []string{"-4", "-6"} {
		routes, err := exec.Command("/usr/sbin/ip", f, "route", "show", "default").Output()
		if err != nil || len(routes) != 0 {
			return false
		}
	}
	return v4 && v6
}

func blocked(err error) bool {
	var e net.Error
	return errors.Is(err, syscall.ECONNREFUSED) || errors.As(err, &e) && e.Timeout()
}

func echo(network, src, dest, prefix, data string, port int, open bool) error {
	ip := net.ParseIP(src)
	tcp := strings.HasPrefix(network, "tcp")
	d := net.Dialer{Timeout: 2 * time.Second, LocalAddr: &net.UDPAddr{IP: ip, Port: port}}
	if tcp {
		d.LocalAddr = &net.TCPAddr{IP: ip, Port: port}
	}
	c, err := d.Dial(network, net.JoinHostPort(dest, "56301"))
	if err != nil {
		if tcp && !open && blocked(err) {
			return nil
		}
		return err
	}
	defer c.Close()
	if tcp && !open {
		return errors.New("unexpected TCP connection")
	}
	if err = c.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	if _, err = io.WriteString(c, data); err != nil {
		return err
	}
	want := prefix + data
	buf := make([]byte, 128)
	var n int
	if tcp {
		n, err = io.ReadFull(c, buf[:len(want)])
	} else {
		n, err = c.Read(buf)
	}
	if !open && n == 0 && blocked(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !open || string(buf[:n]) != want {
		return errors.New("unexpected response")
	}
	return nil
}

func main() {
	log.SetFlags(0)
	if (len(os.Args) != 4 && len(os.Args) != 5) || !isolated() {
		log.Fatal("requires isolated en6wan")
	}
	prefix, ok := map[string]string{"fixed": "", "lb": "a:"}[os.Args[1]]
	// Masks are in the order TCP4 UDP4 TCP6 UDP6.
	mask, known := map[string]string{"all": "1111", "no6udp": "1110", "v4": "1100", "v6": "0011", "empty": "0000"}[os.Args[2]]
	first, err := strconv.Atoi(os.Args[3])
	direct := len(os.Args) == 5
	if !ok || !known || err != nil || first < 40000 || first > 59980 || direct && os.Args[4] != "direct" {
		log.Fatal("invalid stage")
	}
	targets := []string{"10.92.0.40", "fd92::40"}
	if os.Args[1] == "lb" {
		targets[1] = "fd88:92::40"
	}
	count := 8
	if direct {
		count += 4
	}
	for i := range count {
		idx := i % 4
		f := idx / 2
		dest := []string{"10.40.0.2", "fd40::2"}[f]
		kind := "wan"
		if i >= 8 {
			dest = targets[f]
			kind = "direct"
		}
		src := []string{"10.40.0.1", "fd40::1"}[f]
		network := []string{"tcp4", "udp4", "tcp6", "udp6"}[idx]
		marker := rand.Text()[:15]
		open := i < 8 && mask[idx] == '1'
		if err := echo(network, src, dest, prefix, marker+"\n", first+i, open); err != nil {
			log.Fatal(kind, " ", network, " ", first+i, " ", err)
		}
		fmt.Println(strings.ToUpper(network), first+i, marker, kind, open)
	}
}
