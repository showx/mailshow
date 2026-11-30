package mailutil

import (
	"errors"
	"strings"
)

// CanonicalEmail 把邮箱整理成小写的 local@domain。
func CanonicalEmail(s string) (string, error) {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "<>")
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return "", errors.New("邮箱格式不正确")
	}
	at := strings.LastIndex(s, "@")
	if at <= 0 || at == len(s)-1 {
		return "", errors.New("邮箱格式不正确")
	}
	local, domain := s[:at], s[at+1:]
	if !ValidLocal(local) || !ValidDomain(domain) {
		return "", errors.New("邮箱格式不正确")
	}
	return local + "@" + domain, nil
}

func Split(email string) (local, domain string, err error) {
	canonical, err := CanonicalEmail(email)
	if err != nil {
		return "", "", err
	}
	at := strings.LastIndex(canonical, "@")
	return canonical[:at], canonical[at+1:], nil
}

func ValidLocal(s string) bool {
	if len(s) < 1 || len(s) > 64 {
		return false
	}
	if strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") || strings.Contains(s, "..") {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '+' || r == '-':
		default:
			return false
		}
	}
	return true
}

func ValidDomain(s string) bool {
	if s == "localhost" {
		return true
	}
	if len(s) < 3 || len(s) > 253 || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") {
		return false
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if len(label) < 1 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			switch {
			case r >= 'a' && r <= 'z':
			case r >= '0' && r <= '9':
			case r == '-':
			default:
				return false
			}
		}
	}
	return true
}

// NormalizeAliasSource 接受 *、本地部分，或属于该域名的完整邮箱。
func NormalizeAliasSource(domain, source string) (string, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	source = strings.ToLower(strings.TrimSpace(source))
	if source == "*" || source == "@" || source == "*@"+domain {
		return "*", nil
	}
	if strings.Contains(source, "@") {
		email, err := CanonicalEmail(source)
		if err != nil {
			return "", err
		}
		local, got, err := Split(email)
		if err != nil {
			return "", err
		}
		if got != domain {
			return "", errors.New("别名必须属于所选域名")
		}
		return local, nil
	}
	if !ValidLocal(source) {
		return "", errors.New("别名格式不正确")
	}
	return source, nil
}
