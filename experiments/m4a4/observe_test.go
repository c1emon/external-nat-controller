package main

import (
	"slices"
	"strings"
	"testing"
)

func TestPlan(t *testing.T) {
	fixed, err := plan("fixed", "ABCDEU")
	if err != nil || len(fixed) != 8 || !fixed[5].open || fixed[6].open || fixed[7].open {
		t.Fatal("fixed plan", err)
	}
	lb, err := plan("lb", "empty")
	if err != nil || len(lb) != 5 || lb[4].host != vip {
		t.Fatal("LB plan", err)
	}
	if _, err = pfTags(lb, ""); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "E", "U", "AA", "direct", "A!"} {
		if _, err := plan("lb", invalid); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
}

func TestAnchor(t *testing.T) {
	const rules = `rdr on vtnet1 inet proto tcp from any to 10.40.0.3 port = 56302 tag enat_1111111111111111 -> 10.92.0.40 port 56301
rdr on vtnet1 inet proto udp from any to 10.40.0.2 port = 56301 tag enat_2222222222222222 -> 10.92.0.40 port 56301
rdr on vtnet1 inet proto tcp from any to 10.40.0.2 port = 56301 tag enat_3333333333333333 -> 10.92.0.40 port 56301
pass in quick on vtnet1 inet proto tcp from any to 10.92.0.40 port = 56301 flags S/SA keep state label "enat_3333333333333333" tagged enat_3333333333333333
pass in quick on vtnet1 inet proto tcp from any to 10.92.0.40 port = 56301 flags S/SA keep state label "enat_1111111111111111" tagged enat_1111111111111111
pass in quick on vtnet1 inet proto udp from any to 10.92.0.40 port = 56301 keep state label "enat_2222222222222222" tagged enat_2222222222222222
`
	entries, err := plan("fixed", "UDA")
	if err != nil {
		t.Fatal(err)
	}
	tags, err := pfTags(entries, rules)
	want := []string{"A=enat_3333333333333333", "D=enat_1111111111111111", "U=enat_2222222222222222"}
	if err != nil || !slices.Equal(tags, want) {
		t.Fatalf("tags %v, err %v", tags, err)
	}
	for name, bad := range map[string]string{
		"wrong tuple":  strings.Replace(rules, "56302", "56303", 1),
		"wrong VIP":    strings.Replace(rules, "10.92.0.40", "10.92.0.41", 1),
		"shared tag":   strings.ReplaceAll(rules, "1111111111111111", "3333333333333333"),
		"wrong pass":   strings.Replace(rules, "tagged enat_1", "tagged enat_3", 1),
		"flags":        strings.Replace(rules, " flags S/SA", "", 1),
		"extra rule":   rules + strings.Split(rules, "\n")[0] + "\n",
		"missing pair": "",
	} {
		if _, err := pfTags(entries, bad); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestReceipts(t *testing.T) {
	entries, _ := plan("lb", "A")
	const marker = "abcdefghijklmno"
	const line = "TCP4 " + marker + "\n"
	if receipts(entries[0], marker, line) != nil || receipts(entries[1], marker, "") != nil {
		t.Fatal("valid receipts rejected")
	}
	for _, bad := range []string{"", line + line, "UDP4 " + marker, "TCP6 " + marker, line[:len(line)-1] + " extra"} {
		if receipts(entries[0], marker, bad) == nil {
			t.Fatal("accepted missing or incorrect receipt")
		}
	}
	if receipts(entries[1], marker, line) == nil {
		t.Fatal("unexpected receipt")
	}
}
