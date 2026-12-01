package spf

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"
)

// Result 是 SPF 核对结果，取值与 RFC 7208 一致。
type Result string

const (
	None      Result = "none"
	Neutral   Result = "neutral"
	Pass      Result = "pass"
	Fail      Result = "fail"
	SoftFail  Result = "softfail"
	TempError Result = "temperror"
	PermError Result = "permerror"
)

// Resolver 是 SPF 需要的 DNS 查询。测试可以换成固定答案。
type Resolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
}

type netResolver struct{}

func (netResolver) LookupTXT(ctx context.Context, name string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupTXT(ctx, name)
}

func (netResolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

func (netResolver) LookupMX(ctx context.Context, name string) ([]*net.MX, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupMX(ctx, name)
}

// Check 按信封发件域核对连接地址。空发件人或没有地址时返回 none。
func Check(ctx context.Context, r Resolver, ip net.IP, mailFrom string) Result {
	if r == nil {
		r = netResolver{}
	}
	if ip == nil || strings.TrimSpace(mailFrom) == "" {
		return None
	}
	domain := domainOf(mailFrom)
	if domain == "" {
		return None
	}
	return evalDomain(ctx, r, ip, domain, &budget{left: 10})
}

type budget struct{ left int }

func (b *budget) take() bool {
	if b.left <= 0 {
		return false
	}
	b.left--
	return true
}

func evalDomain(ctx context.Context, r Resolver, ip net.IP, domain string, b *budget) Result {
	domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if domain == "" {
		return PermError
	}
	if !b.take() {
		return PermError
	}
	txts, err := r.LookupTXT(ctx, domain)
	if err != nil {
		if dnsNotFound(err) {
			return None
		}
		return TempError
	}
	var record string
	for _, txt := range txts {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(txt)), "v=spf1") {
			if record != "" {
				return PermError
			}
			record = strings.TrimSpace(txt)
		}
	}
	if record == "" {
		return None
	}
	return evalRecord(ctx, r, ip, domain, record, b)
}

func evalRecord(ctx context.Context, r Resolver, ip net.IP, domain, record string, b *budget) Result {
	parts := strings.Fields(record)
	redirect := ""
	for _, term := range parts[1:] {
		lower := strings.ToLower(term)
		if strings.HasPrefix(lower, "redirect=") {
			redirect = term[len("redirect="):]
			continue
		}
		if strings.Contains(term, "=") {
			continue
		}
		qual, mech := splitQualifier(term)
		hit, stop := matchMech(ctx, r, ip, domain, mech, b)
		if stop != "" {
			return stop
		}
		if hit {
			return qual
		}
	}
	if redirect != "" {
		return evalDomain(ctx, r, ip, strings.TrimSuffix(redirect, "."), b)
	}
	return Neutral
}

func matchMech(ctx context.Context, r Resolver, ip net.IP, domain, mech string, b *budget) (bool, Result) {
	lower := strings.ToLower(mech)
	switch {
	case lower == "all":
		return true, ""
	case strings.HasPrefix(lower, "ip4:"), strings.HasPrefix(lower, "ip6:"):
		spec := mech[strings.Index(mech, ":")+1:]
		n, err := parseSpec(spec, strings.HasPrefix(lower, "ip4:"))
		if err != nil {
			return false, PermError
		}
		return n.Contains(ip), ""
	case lower == "include" || strings.HasPrefix(lower, "include:"):
		name := strings.TrimPrefix(mech, mech[:strings.Index(mech, ":")+1])
		if !strings.Contains(mech, ":") || name == "" {
			return false, PermError
		}
		res := evalDomain(ctx, r, ip, strings.TrimSuffix(name, "."), b)
		switch res {
		case Pass:
			return true, ""
		case TempError, PermError:
			return false, res
		default:
			return false, ""
		}
	case lower == "a" || strings.HasPrefix(lower, "a:") || strings.HasPrefix(lower, "a/"):
		host, prefix, ok := mechHost(mech, domain, ip)
		if !ok {
			return false, PermError
		}
		ips, res := lookupIPs(ctx, r, host, b)
		if res != "" {
			return false, res
		}
		return containsIP(ip, ips, prefix), ""
	case lower == "mx" || strings.HasPrefix(lower, "mx:") || strings.HasPrefix(lower, "mx/"):
		host, prefix, ok := mechHost(mech, domain, ip)
		if !ok {
			return false, PermError
		}
		if !b.take() {
			return false, PermError
		}
		mxs, err := r.LookupMX(ctx, host)
		if err != nil {
			if dnsNotFound(err) {
				return false, ""
			}
			return false, TempError
		}
		var ips []net.IP
		for i, mx := range mxs {
			if i == 5 {
				break
			}
			found, res := lookupIPs(ctx, r, strings.TrimSuffix(mx.Host, "."), b)
			if res != "" {
				return false, res
			}
			ips = append(ips, found...)
		}
		return containsIP(ip, ips, prefix), ""
	default:
		return false, PermError
	}
}

func mechHost(mech, domain string, ip net.IP) (string, int, bool) {
	body := mech
	if i := strings.Index(mech, ":"); i >= 0 {
		body = mech[i+1:]
	} else if i := strings.Index(mech, "/"); i >= 0 {
		body = mech[i:]
	} else {
		body = ""
	}
	host := domain
	prefix := 0
	if ip.To4() != nil {
		prefix = 32
	} else {
		prefix = 128
	}
	if body == "" {
		return host, prefix, true
	}
	part := body
	if i := strings.Index(part, "/"); i >= 0 {
		n, err := atoi(part[i+1:])
		if err != nil || n < 0 || n > prefix {
			return "", 0, false
		}
		prefix = n
		part = part[:i]
	}
	if part != "" && !strings.HasPrefix(body, "/") {
		host = strings.TrimSuffix(part, ".")
	}
	return host, prefix, host != ""
}

func lookupIPs(ctx context.Context, r Resolver, host string, b *budget) ([]net.IP, Result) {
	if !b.take() {
		return nil, PermError
	}
	addrs, err := r.LookupIPAddr(ctx, host)
	if err != nil {
		if dnsNotFound(err) {
			return nil, ""
		}
		return nil, TempError
	}
	out := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		out = append(out, addr.IP)
	}
	return out, ""
}

func containsIP(ip net.IP, list []net.IP, prefix int) bool {
	bits := 128
	if ip.To4() != nil {
		bits = 32
		ip = ip.To4()
	}
	if prefix <= 0 || prefix > bits {
		prefix = bits
	}
	mask := net.CIDRMask(prefix, bits)
	for _, other := range list {
		if bits == 32 {
			other = other.To4()
			if other == nil {
				continue
			}
		} else if other.To4() != nil {
			continue
		}
		if ip.Mask(mask).Equal(other.Mask(mask)) {
			return true
		}
	}
	return false
}

func parseSpec(spec string, v4 bool) (*net.IPNet, error) {
	if !strings.Contains(spec, "/") {
		if v4 {
			spec += "/32"
		} else {
			spec += "/128"
		}
	}
	ip, n, err := net.ParseCIDR(spec)
	if err != nil || ip == nil {
		return nil, errors.New("bad cidr")
	}
	if v4 && ip.To4() == nil {
		return nil, errors.New("not v4")
	}
	if !v4 && ip.To4() != nil {
		return nil, errors.New("not v6")
	}
	return n, nil
}

func splitQualifier(term string) (Result, string) {
	if term == "" {
		return PermError, ""
	}
	switch term[0] {
	case '+':
		return Pass, term[1:]
	case '-':
		return Fail, term[1:]
	case '~':
		return SoftFail, term[1:]
	case '?':
		return Neutral, term[1:]
	default:
		return Pass, term
	}
}

func domainOf(email string) string {
	email = strings.Trim(strings.TrimSpace(email), "<>")
	at := strings.LastIndex(email, "@")
	if at < 0 || at == len(email)-1 {
		return ""
	}
	return strings.ToLower(email[at+1:])
}

func dnsNotFound(err error) bool {
	var de *net.DNSError
	return errors.As(err, &de) && de.IsNotFound
}

func atoi(s string) (int, error) {
	n := 0
	if s == "" {
		return 0, errors.New("empty")
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errors.New("nan")
		}
		n = n*10 + int(c-'0')
	}
	return n, nil
}
