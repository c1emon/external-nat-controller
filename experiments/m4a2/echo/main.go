package main

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"time"
)

func note(proto string, ip net.IP, b []byte) {
	if len(b) != 16 || b[15] != '\n' || bytes.IndexFunc(b[:15], func(r rune) bool { return r < 32 || r > 126 }) >= 0 {
		return
	}
	family := "6"
	if ip.To4() != nil {
		family = "4"
	}
	fmt.Fprintf(os.Stdout, "%s%s %s\n", proto, family, b[:15])
}
func main() {
	t, err := net.Listen("tcp", ":56301")
	if err != nil {
		log.Fatal(err)
	}
	u, err := net.ListenPacket("udp", ":56301")
	if err != nil {
		log.Fatal(err)
	}
	id := os.Getenv("GEN") + ":"
	go func() {
		b := make([]byte, 2048)
		for {
			n, a, err := u.ReadFrom(b)
			if err != nil {
				log.Fatal(err)
			}
			note("UDP", a.(*net.UDPAddr).IP, b[:n])
			u.WriteTo([]byte(id+string(b[:n])), a)
		}
	}()
	for {
		c, err := t.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go func(c net.Conn) {
			defer c.Close()
			c.SetDeadline(time.Now().Add(10 * time.Second))
			io.WriteString(c, id)
			b := make([]byte, 16)
			n, err := io.ReadFull(c, b)
			if err == nil {
				note("TCP", c.RemoteAddr().(*net.TCPAddr).IP, b)
			}
			if n > 0 {
				c.Write(b[:n])
			}
			if err == nil {
				io.Copy(c, c)
			}
		}(c)
	}
}
