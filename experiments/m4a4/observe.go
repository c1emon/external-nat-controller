// Command observe checks a complete M4A.4 checkpoint on the disposable lab-host.
// Usage: /srv/lab/m4a4-wan/observe fixed AC 40000 (or lb, empty, ...).
package main

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	observer = "/srv/lab/m4a4-wan/observe"
	console  = "/srv/lab/m4a4-gw/pf-console"
	ip       = "/usr/sbin/ip"
	src      = "10.40.0.1"
	wan      = "10.40.0.2"
	alias    = "10.40.0.3"
	vip      = "10.92.0.40"
)

type entry struct {
	name, proto, host, port string
	open                    bool
}

func plan(backend, mask string) ([]entry, error) {
	entries := []entry{
		{"A", "tcp", wan, "56301", false},
		{"B", "tcp", wan, "56302", false},
		{"C", "tcp", alias, "56301", false},
		{"D", "tcp", alias, "56302", false},
	}
	if backend == "fixed" {
		entries = append(entries, entry{"E", "tcp", wan, "56303", false}, entry{"U", "udp", wan, "56301", false})
	} else if backend != "lb" {
		return nil, errors.New("invalid backend")
	}
	if mask != "empty" {
		count := 0
		for i := range entries {
			if strings.Contains(mask, entries[i].name) {
				entries[i].open = true
				count++
			}
		}
		if count == 0 || count != len(mask) {
			return nil, errors.New("invalid expected entries")
		}
	}
	entries = append(entries, entry{"direct", "tcp", vip, "56301", false})
	if backend == "fixed" {
		entries = append(entries, entry{"direct", "udp", vip, "56301", false})
	}
	return entries, nil
}

var tagPattern = regexp.MustCompile(`^enat_[0-9a-f]{16}$`)

// Match independent rdr/pass pairs, irrespective of their order in the anchor.
func pfTags(entries []entry, rules string) ([]string, error) {
	var tags []string
	seen := make(map[string]bool)
	lines := strings.Split(strings.TrimSuffix(rules, "\n"), "\n")
	for _, e := range entries {
		if !e.open {
			continue
		}
		rdr := fmt.Sprintf("rdr on vtnet1 inet proto %s from any to %s port = %s tag ", e.proto, e.host, e.port)
		flags := ""
		if e.proto == "tcp" {
			flags = " flags S/SA"
		}
		pass := fmt.Sprintf("pass in quick on vtnet1 inet proto %s from any to %s port = 56301%s keep state label ", e.proto, vip, flags)
		tag := ""
		for _, line := range lines {
			if rest, ok := strings.CutPrefix(line, rdr); ok {
				tag = strings.TrimSuffix(rest, " -> "+vip+" port 56301")
				if tag == rest {
					return nil, fmt.Errorf("%s unexpected target", e.name)
				}
			}
		}
		if !tagPattern.MatchString(tag) || seen[tag] {
			return nil, fmt.Errorf("%s missing rdr or invalid/reused tag", e.name)
		}
		seen[tag] = true
		if !slices.Contains(lines, pass+`"`+tag+`" tagged `+tag) {
			return nil, fmt.Errorf("%s missing paired pass", e.name)
		}
		tags = append(tags, e.name+"="+tag)
	}
	if len(tags) == 0 && rules != "" || len(tags) > 0 && len(lines) != 2*len(tags) {
		return nil, errors.New("unexpected anchor size")
	}
	return tags, nil
}

func receipts(e entry, marker, data string) error {
	count := 0
	for _, line := range strings.Split(data, "\n") {
		if strings.Contains(line, marker) {
			if line != strings.ToUpper(e.proto)+"4 "+marker {
				return errors.New("malformed or misdelivered receipt")
			}
			count++
		}
	}
	if e.open && count != 1 || !e.open && count != 0 {
		return fmt.Errorf("expected open=%t, received=%d", e.open, count)
	}
	return nil
}

func isolated() bool {
	name, err := exec.Command(ip, "netns", "identify").Output()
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
	for _, a := range addrs {
		addr, _, err := net.ParseCIDR(a.String())
		if err != nil || (a.String() != src+"/24" && a.String() != "fd40::1/64" && !addr.IsLinkLocalUnicast()) {
			return false
		}
	}
	for _, f := range []string{"-4", "-6"} {
		out, err := exec.Command(ip, f, "route", "show", "default").Output()
		if err != nil || len(out) > 0 {
			return false
		}
	}
	for _, dst := range []string{wan, alias, vip} {
		prefix := dst
		if dst == vip {
			prefix += " via " + wan
		}
		out, err := exec.Command(ip, "-4", "route", "get", dst).Output()
		if err != nil || !strings.HasPrefix(string(out), prefix+" dev wan0 src "+src+" ") {
			return false
		}
	}
	return true
}

func blocked(err error) bool {
	var e net.Error
	return errors.Is(err, syscall.ECONNREFUSED) || errors.As(err, &e) && e.Timeout()
}

// Reuse the M4A.2 echo protocol. A failed TCP dial sends no marker.
func probe(e entry, port int, data, prefix string) error {
	local := net.ParseIP(src)
	d := net.Dialer{Timeout: 2 * time.Second, LocalAddr: &net.UDPAddr{IP: local, Port: port}}
	tcp := e.proto == "tcp"
	if tcp {
		d.LocalAddr = &net.TCPAddr{IP: local, Port: port}
	}
	c, err := d.Dial(e.proto+"4", net.JoinHostPort(e.host, e.port))
	if err != nil {
		if tcp && !e.open && blocked(err) {
			return nil
		}
		return err
	}
	defer c.Close()
	if tcp && !e.open {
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
	if !e.open && n == 0 && blocked(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !e.open || string(buf[:n]) != want {
		return errors.New("unexpected response")
	}
	return nil
}

func read(cmd *exec.Cmd) string {
	body, err := cmd.Output()
	if err != nil {
		log.Fatal(cmd.Path, " ", cmd.Args[1], " failed: ", err)
	}
	return string(body)
}

func main() {
	log.SetFlags(0)
	host, err := os.Hostname()
	if err != nil || host != "lab-host" || os.Args[0] != observer || len(os.Args) < 4 || len(os.Args) > 5 {
		log.Fatal("requires lab-host, backend, entries and first source port")
	}
	backend, mask := os.Args[1], os.Args[2]
	entries, err := plan(backend, mask)
	if err != nil {
		log.Fatal(err)
	}
	first, err := strconv.Atoi(os.Args[3])
	if err != nil || first < 40000 || first > 59980 {
		log.Fatal("invalid first source port")
	}
	markers := make([]byte, 16*len(entries))
	if len(os.Args) == 5 {
		if os.Args[4] != "wan" || !isolated() {
			log.Fatal("requires isolated en6wan")
		}
		if _, err := io.ReadFull(os.Stdin, markers); err != nil {
			log.Fatal("missing probe markers")
		}
		prefix := ""
		if backend == "lb" {
			prefix = "a:"
		}
		for i, e := range entries {
			if err := probe(e, first+i, string(markers[i*16:i*16+16]), prefix); err != nil {
				log.Fatal(e.name, " ", e.proto, " ", first+i, " ", err)
			}
		}
		return
	}
	before := read(exec.Command(console, "rules"))
	tags, err := pfTags(entries, before)
	if err != nil {
		log.Fatal(err)
	}
	if mask == "empty" && read(exec.Command(console, "empty")) != "{\"emptyVerified\":true,\"anchorRisk\":false}\n" {
		log.Fatal("empty anchor not verified")
	}
	for i := range entries {
		copy(markers[i*16:], rand.Text()[:15]+"\n")
	}
	child := exec.Command(ip, "netns", "exec", "en6wan", observer, backend, mask, os.Args[3], "wan")
	child.Stdin, child.Stderr = bytes.NewReader(markers), os.Stderr
	if err := child.Run(); err != nil {
		log.Fatal("WAN probes failed: ", err)
	}
	time.Sleep(time.Second)
	cmd := exec.Command(console, "receipts")
	if backend == "lb" {
		cmd = exec.Command("/usr/bin/incus", "exec", "m6k3s", "--project", "m4a2", "--", "k3s", "kubectl", "-n", "lb-test", "logs", "dual-a", "--tail=80")
	}
	data := read(cmd)
	for i, e := range entries {
		if err := receipts(e, string(markers[i*16:i*16+15]), data); err != nil {
			log.Fatal(e.name, " ", e.proto, " ", first+i, " ", err)
		}
	}
	if read(exec.Command(console, "rules")) != before {
		log.Fatal("anchor changed during probes")
	}
	fmt.Printf("%s %s ports=%d-%d received=%d blocked=%d %s\n", backend, mask, first, first+len(entries)-1, len(tags), len(entries)-len(tags), strings.Join(tags, " "))
}
