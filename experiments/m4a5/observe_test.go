package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	tcp4 = "tcp 10.40.0.1 40000 10.40.0.2 56301 open ABCDEFGHIJKLMNO"
	udp6 = "udp fd40::1 40001 3ffe:6e61:7404::3 56301 blocked"
)

func TestCheckpoint(t *testing.T) {
	fs, err := batch(strings.NewReader(tcp4 + "\n" + udp6 + "\n"))
	if err != nil || len(fs) != 2 || fs[0].receipt() != "TCP4 ABCDEFGHIJKLMNO" || fs[1].family() != "6" ||
		fs[1].open || !markerPattern.MatchString(fs[1].marker) {
		t.Fatalf("checkpoint: %v %v", fs, err)
	}
	for _, bad := range []string{
		"", "tcp", "sctp 10.40.0.1 40000 10.40.0.2 56301 open",
		"tcp fd40::1 40000 10.40.0.2 56301 open",
		"tcp ::ffff:10.40.0.1 40000 fd40::2 56301 open",
		"udp fd40::1 40000 fd40::2%wan0 56301 blocked",
		"tcp 10.40.0.1 40000 localhost 56301 open",
		"tcp 10.40.0.1 40000 10.40.0.1 56301 open",
		"tcp 10.40.0.1 0 10.40.0.2 56301 open",
		"tcp 10.40.0.1 40000 10.40.0.2 65536 open",
		"tcp 10.40.0.1 40000 10.40.0.2 56301 unknown",
		udp6 + " short", tcp4 + "\n" + strings.Replace(udp6, "40001", "40000", 1),
		tcp4 + "\n" + udp6 + " ABCDEFGHIJKLMNO",
	} {
		if _, err := batch(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestReceiptAndBlockage(t *testing.T) {
	f, err := parse(strings.Fields(tcp4))
	if err != nil {
		t.Fatal(err)
	}
	line := f.receipt() + "\n"
	if receipts(f, line, true) == nil || receipts(f, line, false) != nil {
		t.Fatal("unexpected before/after result")
	}
	for _, wrong := range []string{"", line + line, "UDP4 " + f.marker, "TCP6 " + f.marker, line[:len(line)-1] + "!"} {
		if receipts(f, wrong, false) == nil {
			t.Errorf("accepted %q", wrong)
		}
	}
	f.open = false
	if receipts(f, line, false) == nil || receipts(f, "", false) != nil {
		t.Fatal("blocked receipt")
	}
	if !blocked(os.ErrDeadlineExceeded) || !blocked(syscall.ECONNREFUSED) || blocked(syscall.EADDRINUSE) ||
		!blocked(context.DeadlineExceeded) || !blocked(syscall.ETIMEDOUT) ||
		blocked(syscall.EAGAIN) || blocked(syscall.ENETUNREACH) || blocked(io.EOF) {
		t.Fatal("incorrect error classification")
	}
}

// Exercise the wire format only on loopback, without invoking lab-host tools.
func TestFixedEcho(t *testing.T) {
	t.Setenv("ENAT_M4A5", "")
	checkEcho(t, "")
}

func TestLBEcho(t *testing.T) {
	t.Setenv("ENAT_M4A5", "isolated")
	checkEcho(t, "a:")
}

func checkEcho(t *testing.T, prefix string) {
	for _, host := range []string{"127.0.0.1", "::1"} {
		for _, proto := range []string{"tcp", "udp"} {
			t.Run(proto+"/"+host, func(t *testing.T) {
				f := flow{proto: proto, src: netip.AddrPortFrom(netip.MustParseAddr(host), 0), open: true, marker: "ABCDEFGHIJKLMNO"}
				network := proto + f.family()
				deadline := time.Now().Add(4 * time.Second)
				done := make(chan error, 1)
				check := func(data []byte, err error) error {
					if err == nil && string(data) != f.marker+"\n" {
						return errors.New("incorrect echo payload")
					}
					return err
				}
				if proto == "tcp" {
					ln, err := net.ListenTCP(network, net.TCPAddrFromAddrPort(f.src))
					if err != nil {
						t.Fatal(err)
					}
					defer ln.Close()
					ln.SetDeadline(deadline)
					f.dst = ln.Addr().(*net.TCPAddr).AddrPort()
					go func() {
						c, err := ln.Accept()
						if err != nil {
							done <- err
							return
						}
						defer c.Close()
						c.SetDeadline(deadline)
						b := make([]byte, 16)
						_, err = io.ReadFull(c, b)
						if err = check(b, err); err == nil {
							_, err = io.WriteString(c, prefix+string(b))
							if err == nil && prefix != "" {
								// Like the LB pod, wait for the client to close.
								_, err = io.Copy(io.Discard, c)
							}
						}
						done <- err
					}()
				} else {
					c, err := net.ListenUDP(network, net.UDPAddrFromAddrPort(f.src))
					if err != nil {
						t.Fatal(err)
					}
					defer c.Close()
					c.SetDeadline(deadline)
					f.dst = c.LocalAddr().(*net.UDPAddr).AddrPort()
					go func() {
						b := make([]byte, 17)
						n, peer, err := c.ReadFromUDP(b)
						if err = check(b[:n], err); err == nil {
							_, err = c.WriteToUDP(append([]byte(prefix), b[:n]...), peer)
						}
						done <- err
					}()
				}
				if err := probe(f); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
