package dkimkey

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"os"
	"strings"
)

func LoadPEM(path string) (*rsa.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, fmt.Errorf("无法解析 PEM: %s", path)
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("无法解析私钥 %s: %w", path, err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("DKIM 目前只支持 RSA 私钥: %s", path)
	}
	return key, nil
}

func LoadMap(paths map[string]string) (map[string]*rsa.PrivateKey, error) {
	out := make(map[string]*rsa.PrivateKey, len(paths))
	for domain, path := range paths {
		key, err := LoadPEM(path)
		if err != nil {
			return nil, err
		}
		out[strings.ToLower(domain)] = key
	}
	return out, nil
}

// TXTRecord 返回可发布到 DNS 的 DKIM 记录。
func TXTRecord(selector, domain string, key *rsa.PrivateKey) (name, value string, err error) {
	if key == nil {
		return "", "", fmt.Errorf("缺少私钥")
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return "", "", err
	}
	p := base64.StdEncoding.EncodeToString(pub)
	value = "v=DKIM1; k=rsa; p=" + p
	name = selector + "._domainkey." + domain
	return name, quoteTXT(value), nil
}

func quoteTXT(s string) string {
	if s == "" {
		return `""`
	}
	var parts []string
	for len(s) > 255 {
		parts = append(parts, `"`+s[:255]+`"`)
		s = s[255:]
	}
	parts = append(parts, `"`+s+`"`)
	return strings.Join(parts, " ")
}
