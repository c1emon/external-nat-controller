// Serve identified lab endpoints or check fresh and established TCP/UDP flows.
package main

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"time"
)

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serve(a, tag string) {
	l, e := net.Listen("tcp", a)
	must(e)
	u, e := net.ListenPacket("udp", a)
	must(e)
	go func() {
		for {
			c, e := l.Accept()
			must(e)
			go func(c net.Conn) {
				defer c.Close()
				var b [1]byte
				for {
					if _, err := c.Read(b[:]); err != nil {
						return
					}
					if _, err := c.Write([]byte(tag)); err != nil {
						return
					}
				}
			}(c)
		}
	}()
	var b [1]byte
	for {
		_, a, e := u.ReadFrom(b[:])
		must(e)
		_, e = u.WriteTo([]byte(tag), a)
		must(e)
	}
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "echo serve | tcp|udp host:port [seconds] [local IP]")
		os.Exit(1)
	}
	ns := "wan"
	if os.Args[1] == "serve" {
		ns = "vip"
	} else if os.Args[1] != "tcp" && os.Args[1] != "udp" {
		must(fmt.Errorf("invalid protocol"))
	}
	self, err := os.Stat("/proc/self/ns/net")
	must(err)
	lab, err := os.Stat("/run/netns/" + ns)
	must(err)
	if !os.SameFile(self, lab) {
		must(fmt.Errorf("run inside the lab %s namespace", ns))
	}
	if os.Args[1] == "serve" {
		for i, ip := range os.Args[2:] {
			go serve(net.JoinHostPort(ip, "443"), string(rune('A'+i)))
		}
		select {}
	}
	d := net.Dialer{Timeout: 2 * time.Second}
	if len(os.Args) > 4 {
		ip := net.ParseIP(os.Args[4])
		if ip == nil {
			os.Exit(1)
		}
		if os.Args[1] == "tcp" {
			d.LocalAddr = &net.TCPAddr{IP: ip}
		} else {
			d.LocalAddr = &net.UDPAddr{IP: ip}
		}
	}
	c, e := d.Dial(os.Args[1], os.Args[2])
	must(e)
	defer c.Close()
	secs := 0
	if len(os.Args) > 3 {
		secs, e = strconv.Atoi(os.Args[3])
		must(e)
	}
	end := time.Now().Add(time.Duration(secs) * time.Second)
	for {
		must(c.SetDeadline(time.Now().Add(2 * time.Second)))
		_, e = c.Write([]byte{1})
		must(e)
		var b [1]byte
		_, e = c.Read(b[:])
		must(e)
		fmt.Printf("%s %s %s\n", time.Now().UTC().Format("15:04:05"), os.Args[1], b[:])
		if !time.Now().Before(end) {
			return
		}
		time.Sleep(time.Second)
	}
}
