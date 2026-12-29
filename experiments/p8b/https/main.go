// Command https runs one P8B scenario in the disposable M2 network namespace.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"slices"
	"strings"

	"external-nat.clemon.icu/controller/internal/gateway"
)

const lab = "/run/m2"

func isolated() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	self, e1 := os.Stat("/proc/self/ns/net")
	initNS, e2 := os.Stat("/proc/1/ns/net")
	if e1 != nil || e2 != nil || os.SameFile(self, initNS) {
		return false
	}
	links, err := net.Interfaces()
	if err != nil || len(links) != 2 {
		return false
	}
	for _, l := range links {
		if l.Flags&net.FlagUp == 0 {
			return false
		}
		if l.Name == "lo" && l.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := l.Addrs()
		if l.Name != "wan0" || err != nil || !slices.ContainsFunc(addrs, func(a net.Addr) bool { return a.String() == "10.40.0.1/24" }) {
			return false
		}
	}
	routes, err := os.ReadFile("/proc/net/route")
	if err != nil || !strings.HasPrefix(string(routes), "Iface") {
		return false
	}
	for _, line := range strings.Split(strings.TrimSpace(string(routes)), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 8 || fields[0] != "wan0" || fields[7] == "00000000" {
			return false
		}
	}
	return true
}

func labFile(path string) []byte {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return data
}

func connect() *gateway.Client {
	dir, err := os.Lstat(lab)
	if err != nil || !dir.IsDir() || dir.Mode().Perm() != 0700 || !isolated() {
		return nil
	}
	user, pass, ok := strings.Cut(string(labFile(lab+"/api")), ":")
	if !ok || strings.ContainsAny(user+pass, "\r\n") {
		return nil
	}
	b := gateway.Binding{Provider: "OPNsense", Host: "127.0.0.1", Port: 9443, TLSServerName: "opnsense.internal", CARef: "m2-ca"}
	c, err := gateway.New(gateway.Config{Binding: b, CAPEM: labFile(lab + "/ca.crt")}, gateway.Credentials{Binding: b, Type: "kubernetes.io/basic-auth", Username: user, Password: pass})
	if err != nil {
		return nil
	}
	return c
}

// Create before any request. On failure or interruption leave the marker
// for manual inspection, even when the gateway did not return a receipt.
func (r *run) guarded(path string) bool {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return false
	}
	_, err = fmt.Fprintf(f, "inventory=%d batch=%d rounds=%d lost_reply=%t\n", r.Inventory, r.Batch, r.Rounds, r.LostReply)
	if f.Close() != nil || err != nil || !r.execute() {
		return false
	}
	return os.Remove(path) == nil
}

func start(args []string) bool {
	var s scenario
	fs := flag.NewFlagSet("p8b", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.IntVar(&s.Inventory, "inventory", -1, "initial mappings")
	fs.IntVar(&s.Batch, "batch", 0, "operation size")
	fs.IntVar(&s.Rounds, "rounds", 1, "cycles")
	fs.BoolVar(&s.LostReply, "lost-reply", false, "simulate discarding a successful Create receipt in this process (0+8, one round)")
	if fs.Parse(args) != nil || fs.NArg() != 0 || !s.valid() {
		return false
	}
	c := connect()
	if c == nil {
		return false
	}
	defer c.Close()
	r := run{scenario: s, ctx: context.Background(), client: c, echo: echoWAN, out: os.Stdout}
	return r.guarded(lab + "/p8b.pending")
}

func main() {
	if !start(os.Args[1:]) {
		fmt.Fprintln(os.Stderr, "P8B stopped. Check arguments, isolation and pending state before any retry.")
		os.Exit(1)
	}
}
