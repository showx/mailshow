package spf

import (
	"context"
	"net"
	"testing"
)

type fakeDNS struct {
	txt map[string][]string
	ip  map[string][]net.IP
}

func (f fakeDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	if v, ok := f.txt[name]; ok {
		return v, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

func (f fakeDNS) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if v, ok := f.ip[host]; ok {
		out := make([]net.IPAddr, len(v))
		for i, ip := range v {
			out[i] = net.IPAddr{IP: ip}
		}
		return out, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

func (f fakeDNS) LookupMX(context.Context, string) ([]*net.MX, error) {
	return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
}

func TestSPF(t *testing.T) {
	dns := fakeDNS{
		txt: map[string][]string{
			"example.com":      {"v=spf1 ip4:192.0.2.10 -all"},
			"soft.example.com": {"v=spf1 ~all"},
			"via.example.com":  {"v=spf1 include:example.com ~all"},
		},
	}
	ip := net.ParseIP("192.0.2.10")
	if got := Check(context.Background(), dns, ip, "user@example.com"); got != Pass {
		t.Fatalf("命中 ip4 应得 pass，得到 %s", got)
	}
	if got := Check(context.Background(), dns, net.ParseIP("192.0.2.11"), "user@example.com"); got != Fail {
		t.Fatalf("未命中且 -all 应得 fail，得到 %s", got)
	}
	if got := Check(context.Background(), dns, ip, "user@soft.example.com"); got != SoftFail {
		t.Fatalf("~all 应得 softfail，得到 %s", got)
	}
	if got := Check(context.Background(), dns, ip, "user@via.example.com"); got != Pass {
		t.Fatalf("include 命中应得 pass，得到 %s", got)
	}
	if got := Check(context.Background(), dns, ip, "user@missing.example"); got != None {
		t.Fatalf("没有记录应得 none，得到 %s", got)
	}
	if got := Check(context.Background(), dns, nil, "user@example.com"); got != None {
		t.Fatalf("没有连接地址应得 none，得到 %s", got)
	}
}
