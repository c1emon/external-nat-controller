package main

import (
	"bytes"
	"net"
	"testing"
)

func TestLabMAP(t *testing.T) {
	for _, tc := range []struct {
		client, vip, external string
		port                  uint16
	}{
		{"192.0.2.2", "198.51.100.10", "11.0.0.1", 8443},
		{"2001:db8:1::2", "2001:db8:4::10", "2001:db8:4::10", 443},
		{"2001:db8:1::2", "2001:db8:4::10", "2001:db8:2::1", 8443},
	} {
		c, v, ext := net.ParseIP(tc.client), net.ParseIP(tc.vip), net.ParseIP(tc.external)
		id := bytes.Repeat([]byte{17}, 12)
		for _, proto := range []byte{6, 17} {
			create := request(c, v, ext, proto, tc.port, 90, id)
			if len(create) != 84 || create[0] != 2 || create[1] != 1 || be.Uint32(create[4:]) != 90 ||
				!net.IP(create[8:24]).Equal(c) || !bytes.Equal(create[24:36], id) || create[36] != proto ||
				be.Uint16(create[40:]) != 443 || be.Uint16(create[42:]) != tc.port || !net.IP(create[44:60]).Equal(ext) {
				t.Fatalf("invalid MAP header or tuple: %+v proto=%d", tc, proto)
			}
			if !bytes.Equal(create[60:64], []byte{1, 0, 0, 16}) || !net.IP(create[64:80]).Equal(v) ||
				!bytes.Equal(create[80:], []byte{2, 0, 0, 0}) {
				t.Fatalf("invalid THIRD_PARTY or PREFER_FAILURE: %+v", tc)
			}
			del := request(c, v, ext, proto, tc.port, 0, id)
			if len(del) != 80 || be.Uint32(del[4:]) != 0 || !bytes.Equal(del[8:42], create[8:42]) ||
				!bytes.Equal(del[42:60], make([]byte, 18)) || !bytes.Equal(del[60:], create[60:80]) {
				t.Fatalf("invalid precise delete: %+v proto=%d", tc, proto)
			}
		}
	}
}
