package mapping

import "testing"

func TestCooperativePolicy(t *testing.T) {
	const prefix = "defaultFamilies: [IPv4]\nvipReservation: "
	for _, tt := range []struct {
		vip  string
		want bool
	}{
		{"{}", false},
		{"{default: Independent}", false},
		{"{default: Cooperative}", true},
		{"{default: Independent, byClass: {incus-lb.clemon.icu/ovn: Cooperative}}", true},
	} {
		p := ParsePolicy(prefix + tt.vip)
		if p == nil || p.Cooperative() != tt.want || p.ClaimOwner(IncusClass, "192.0.2.10", "git") {
			t.Errorf("unexpected policy without deployments: %s", tt.vip)
		}
	}
	var p *Policy
	if p.Cooperative() || p.ClaimOwner(IncusClass, "192.0.2.10", "git") {
		t.Fatal("missing policy allowed cooperation")
	}
}

const claimPolicy = `defaultFamilies: [IPv4]
vipReservation:
  byClass: {incus-lb.clemon.icu/ovn: Cooperative}
  deployments:
`

func TestClaimOwner(t *testing.T) {
	p := ParsePolicy(claimPolicy + `
    - class: incus-lb.clemon.icu/ovn
      allowedVIPCIDRs: ["192.0.2.128/25", "2001:db8::/32"]
      watchNamespaces: [git, tools]
    - class: incus-lb.clemon.icu/ovn
      allowedVIPCIDRs: ["192.0.2.0/25"]
      watchNamespaces: [mail]`)
	if p == nil || !p.Cooperative() {
		t.Fatal("valid deployments rejected")
	}
	for _, tt := range []struct {
		class, vip, ns string
		want           bool
	}{
		{IncusClass, "192.0.2.128", "git", true},
		{IncusClass, "192.0.2.127", "mail", true},
		{IncusClass, "2001:db8::1", "tools", true},
		{IncusClass, "192.0.2.127", "git", false},
		{IncusClass, "192.0.2.128", "mail", false},
		{IncusClass, "192.0.3.128", "git", false},
		{"", "192.0.2.128", "git", false},
		{"example.org/other", "192.0.2.128", "git", false},
	} {
		if p.ClaimOwner(tt.class, tt.vip, tt.ns) != tt.want {
			t.Errorf("unexpected owner match: %+v", tt)
		}
	}
	p.VIP.Deployments = append(p.VIP.Deployments, p.VIP.Deployments[0])
	if p.ClaimOwner(IncusClass, "192.0.2.128", "git") {
		t.Fatal("ambiguous owner accepted")
	}
}

func TestClaimOwnerCountsDeployments(t *testing.T) {
	const first = claimPolicy + `
    - class: incus-lb.clemon.icu/ovn
      allowedVIPCIDRs: ["192.0.2.0/25", "192.0.2.0/24", "192.0.2.0/25"]
      watchNamespaces: [git, git]`
	p := ParsePolicy(first)
	if !p.ClaimOwner(IncusClass, "192.0.2.10", "git") || !p.ClaimOwner(IncusClass, "192.0.2.250", "git") {
		t.Fatal("overlapping ranges in one deployment should match once")
	}
	if ParsePolicy(first+`
    - class: incus-lb.clemon.icu/ovn
      allowedVIPCIDRs: ["192.0.2.128/25"]
      watchNamespaces: [mail]`) != nil {
		t.Fatal("nested local ranges masked overlap with another deployment")
	}
}

func TestClaimOwnerAllNamespaces(t *testing.T) {
	p := ParsePolicy(claimPolicy + `
    - class: incus-lb.clemon.icu/ovn
      allowedVIPCIDRs: ["::/0", "0.0.0.0/0"]
      watchNamespaces: []`)
	if !p.ClaimOwner(IncusClass, "192.0.2.10", "git") || p.ClaimOwner(IncusClass, "192.0.2.10", "") {
		t.Fatal("explicit cluster-wide scope")
	}
	for _, vip := range []string{"", "192.0.2.010", "2001:DB8::1", "2001:0db8::1", "::ffff:192.0.2.10", "fe80::1%eth0"} {
		if p.ClaimOwner(IncusClass, vip, "git") {
			t.Errorf("accepted noncanonical VIP %q", vip)
		}
	}
}

func TestInvalidClaimDeployments(t *testing.T) {
	const item = "    - {class: incus-lb.clemon.icu/ovn, "
	const first = item + "allowedVIPCIDRs: [192.0.2.0/24], watchNamespaces: [git]}\n"
	for _, d := range []string{
		item + "allowedVIPCIDRs: [192.0.2.0/24]}",
		item + "allowedVIPCIDRs: [192.0.2.0/24], watchNamespaces: ['*']}",
		item + "allowedVIPCIDRs: [192.0.2.0/24], watchNamespaces: null}",
		item + "allowedVIPCIDRs: [], watchNamespaces: []}",
		item + "allowedVIPCIDRs: [192.0.2.1/24], watchNamespaces: []}",
		item + "allowedVIPCIDRs: [192.0.2.0/33], watchNamespaces: []}",
		item + "allowedVIPCIDRs: ['::ffff:192.0.2.0/120'], watchNamespaces: []}",
		"    - {class: example.org/other, allowedVIPCIDRs: [192.0.2.0/24], watchNamespaces: []}",
		first + item + "allowedVIPCIDRs: [192.0.2.128/25], watchNamespaces: [mail]}",
		first + item + "allowedVIPCIDRs: [192.0.3.0/24], watchNamespaces: [git]}",
		first + item + "allowedVIPCIDRs: [192.0.3.0/24], watchNamespaces: []}",
	} {
		if ParsePolicy(claimPolicy+d) != nil {
			t.Errorf("accepted invalid deployment: %s", d)
		}
	}
}

func TestReservationMode(t *testing.T) {
	var p *Policy
	if p.ReservationMode(IncusClass) != "" {
		t.Fatal("missing policy")
	}
	p = ParsePolicy("defaultFamilies: [IPv4]\nvipReservation: {default: Independent, byClass: {incus-lb.clemon.icu/ovn: Cooperative}}")
	if p.ReservationMode(IncusClass) != "Cooperative" || p.ReservationMode("") != "Independent" || p.ReservationMode("example.org/test") != "Independent" {
		t.Fatal("incorrect class precedence")
	}
	p.VIP.Default = ""
	if p.ReservationMode("") != "" {
		t.Fatal("invented default")
	}
}
