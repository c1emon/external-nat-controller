// Command observe checks one fixed-backend M4A.5 checkpoint on lab-host.
// See README.md for the single-flow and batch forms.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	observer = "/srv/lab/m4a5-wan/observe"
	console  = "/srv/lab/m4a5-gw/pf-console"
	ip       = "/usr/sbin/ip"
)

type flow struct {
	proto    string
	src, dst netip.AddrPort
	open     bool
	marker   string
}

func (f flow) family() string {
	if f.src.Addr().Is4() {
		return "4"
	}
	return "6"
}

func (f flow) receipt() string {
	return strings.ToUpper(f.proto) + f.family() + " " + f.marker
}

var markerPattern = regexp.MustCompile(`^[!-~]{15}$`)

func endpoint(host, port string) (netip.AddrPort, error) {
	a, err := netip.ParseAddr(host)
	p, perr := strconv.ParseUint(port, 10, 16)
	if err != nil || !a.IsGlobalUnicast() || a.Is4In6() || a.Zone() != "" || perr != nil || p == 0 {
		return netip.AddrPort{}, errors.New("expected unicast IP literal and port")
	}
	return netip.AddrPortFrom(a, uint16(p)), nil
}

func parse(args []string) (flow, error) {
	if (len(args) != 6 && len(args) != 7) || (args[0] != "tcp" && args[0] != "udp") ||
		(args[5] != "open" && args[5] != "blocked") {
		return flow{}, errors.New("usage: observe tcp|udp SRC SPORT DST DPORT open|blocked [MARKER] or observe batch")
	}
	src, err := endpoint(args[1], args[2])
	if err != nil || src.Port() < 40000 || src.Port() > 59999 {
		return flow{}, errors.New("expected source address and fresh port 40000-59999")
	}
	dst, err := endpoint(args[3], args[4])
	if err != nil || src.Addr().BitLen() != dst.Addr().BitLen() || src.Addr() == dst.Addr() {
		return flow{}, errors.New("expected distinct same-family destination and valid port")
	}
	marker := rand.Text()[:15]
	if len(args) == 7 {
		marker = args[6]
		if !markerPattern.MatchString(marker) {
			return flow{}, errors.New("expected 15 visible ASCII characters for marker")
		}
	}
	return flow{args[0], src, dst, args[5] == "open", marker}, nil
}

func batch(r io.Reader) ([]flow, error) {
	var flows []flow
	ports, markers := map[uint16]bool{}, map[string]bool{}
	s := bufio.NewScanner(r)
	for s.Scan() {
		f, err := parse(strings.Fields(s.Text()))
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", len(flows)+1, err)
		}
		if ports[f.src.Port()] || markers[f.marker] {
			return nil, errors.New("duplicate source port or marker")
		}
		ports[f.src.Port()], markers[f.marker] = true, true
		flows = append(flows, f)
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if len(flows) == 0 {
		return nil, errors.New("empty checkpoint")
	}
	return flows, nil
}

// An unavailable route or a failed bind is never evidence of blocking.
func blocked(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ETIMEDOUT) ||
		errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)
}

// The fixed PHP listener closes after one TCP echo. The LB pod prefixes
// its reply with its generation and keeps TCP connections open.
func probe(f flow) error {
	tcp := f.proto == "tcp"
	d := net.Dialer{Timeout: 2 * time.Second, LocalAddr: net.UDPAddrFromAddrPort(f.src)}
	if tcp {
		d.LocalAddr = net.TCPAddrFromAddrPort(f.src)
	}
	c, err := d.Dial(f.proto+f.family(), f.dst.String())
	if err != nil {
		if tcp && !f.open && blocked(err) {
			return nil
		}
		return err
	}
	defer c.Close()
	if tcp && !f.open {
		return errors.New("unexpected TCP connection")
	}
	if err = c.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	want := f.marker + "\n"
	if _, err = io.WriteString(c, want); err != nil {
		return err
	}
	lb := os.Getenv("ENAT_M4A5") == "isolated"
	if lb {
		want = "a:" + want
	}
	buf := make([]byte, len(want)+1)
	if tcp && lb {
		buf = buf[:len(want)]
		_, err = io.ReadFull(c, buf)
	} else if tcp {
		buf, err = io.ReadAll(io.LimitReader(c, int64(len(buf))))
	} else {
		var n int
		n, err = c.Read(buf)
		if !f.open && n == 0 && blocked(err) {
			return nil
		}
		buf = buf[:n]
	}
	if err != nil {
		return err
	}
	if !f.open || string(buf) != want {
		return errors.New("unexpected echo")
	}
	return nil
}

func receipts(f flow, data string, before bool) error {
	count := 0
	for line := range strings.SplitSeq(data, "\n") {
		if strings.Contains(line, f.marker) {
			if line != f.receipt() {
				return errors.New("malformed or misdelivered receipt")
			}
			count++
		}
	}
	want := 0
	if !before && f.open {
		want = 1
	}
	if count != want {
		return fmt.Errorf("expected %d receipts, got %d", want, count)
	}
	return nil
}

var wanDevice = regexp.MustCompile(`^(wan0|ppp[0-9]+)$`)

func isolated(flows []flow) error {
	name, err := exec.Command(ip, "netns", "identify").Output()
	if err != nil || strings.TrimSpace(string(name)) != "en6wan" {
		return errors.New("requires isolated en6wan")
	}
	ifs, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, iface := range ifs {
		if iface.Name != "lo" && !wanDevice.MatchString(iface.Name) {
			return errors.New("unexpected WAN interface")
		}
	}
	for _, family := range []string{"-4", "-6"} {
		out, err := exec.Command(ip, family, "route", "show", "default").Output()
		if err != nil || len(out) > 0 {
			return errors.New("could not verify absence of default routes")
		}
	}
	for _, f := range flows {
		out, err := exec.Command(ip, "-j", "-"+f.family(), "route", "get", f.dst.Addr().String(), "from", f.src.Addr().String()).Output()
		var routes []struct{ Dev string }
		if err != nil || json.Unmarshal(out, &routes) != nil || len(routes) != 1 || !wanDevice.MatchString(routes[0].Dev) {
			return fmt.Errorf("no isolated route from %s to %s", f.src, f.dst)
		}
	}
	return nil
}

func read(action string) string {
	body, err := exec.Command(console, action).Output()
	if err != nil {
		log.Fatal("pf-console ", action, " failed: ", err)
	}
	return string(body)
}

func main() {
	log.SetFlags(0)
	host, err := os.Hostname()
	if err != nil || host != "lab-host" || os.Args[0] != observer {
		log.Fatal("requires lab-host and ", observer)
	}
	worker := len(os.Args) == 2 && os.Args[1] == "wan"
	var flows []flow
	if worker || len(os.Args) == 2 && os.Args[1] == "batch" {
		flows, err = batch(os.Stdin)
	} else {
		var f flow
		f, err = parse(os.Args[1:])
		flows = []flow{f}
	}
	if err != nil {
		log.Fatal(err)
	}
	if worker {
		if err := isolated(flows); err != nil {
			log.Fatal(err)
		}
		for _, f := range flows {
			if err := probe(f); err != nil {
				log.Fatalf("%s %s -> %s: %v", f.proto, f.src, f.dst, err)
			}
		}
		return
	}
	before := read("rules")
	initial := read("receipts")
	var input bytes.Buffer
	for _, f := range flows {
		if err := receipts(f, initial, true); err != nil {
			log.Fatal("stale marker: ", err)
		}
		expect := "blocked"
		if f.open {
			expect = "open"
		}
		fmt.Fprintln(&input, f.proto, f.src.Addr(), f.src.Port(), f.dst.Addr(), f.dst.Port(), expect, f.marker)
	}
	child := exec.Command(ip, "netns", "exec", "en6wan", observer, "wan")
	child.Stdin, child.Stderr = &input, os.Stderr
	if err := child.Run(); err != nil {
		log.Fatal("WAN probes failed: ", err)
	}
	time.Sleep(time.Second)
	data := read("receipts")
	if !strings.HasPrefix(data, initial) || read("rules") != before {
		log.Fatal("receipt history lost or anchor changed during checkpoint")
	}
	for _, f := range flows {
		if err := receipts(f, data, false); err != nil {
			log.Fatalf("%s %s -> %s: %v", f.proto, f.src, f.dst, err)
		}
	}
	for _, f := range flows {
		fmt.Printf("%s %s -> %s open=%t\n", f.receipt(), f.src, f.dst, f.open)
	}
}
