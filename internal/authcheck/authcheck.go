package authcheck

import (
	"bytes"
	"context"
	"net"
	"strings"
	"time"

	"github.com/emersion/go-msgauth/dkim"

	"mailshow/internal/spf"
)

// Summarize 核对一封外来邮件的 SPF 和 DKIM。
// suspicious 只在 SPF 硬失败，或信上有 DKIM 但签名无效时为真。
func Summarize(raw []byte, ip net.IP, mailFrom string) (string, bool) {
	var parts []string
	suspicious := false
	if ip != nil && strings.TrimSpace(mailFrom) != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		result := spf.Check(ctx, nil, ip, mailFrom)
		cancel()
		parts = append(parts, "SPF "+spfLabel(result))
		if result == spf.Fail {
			suspicious = true
		}
	}
	verifs, err := dkim.VerifyWithOptions(bytes.NewReader(raw), &dkim.VerifyOptions{
		LookupTXT: func(name string) ([]string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			return net.DefaultResolver.LookupTXT(ctx, name)
		},
		MaxVerifications: 3,
	})
	switch {
	case len(verifs) == 0:
		parts = append(parts, "DKIM 无签名")
	default:
		passed := ""
		failed := err != nil
		for _, item := range verifs {
			if item != nil && item.Err == nil {
				passed = item.Domain
				break
			}
			failed = true
		}
		if passed != "" {
			parts = append(parts, "DKIM 通过 "+passed)
		} else if failed {
			parts = append(parts, "DKIM 未通过")
			suspicious = true
		} else {
			parts = append(parts, "DKIM 无签名")
		}
	}
	if len(parts) == 0 {
		return "本站已登录提交", false
	}
	return strings.Join(parts, " · "), suspicious
}

func spfLabel(result spf.Result) string {
	switch result {
	case spf.Pass:
		return "通过"
	case spf.Fail:
		return "未通过"
	case spf.SoftFail:
		return "软失败"
	case spf.Neutral:
		return "中性"
	case spf.TempError:
		return "暂时无法核对"
	case spf.PermError:
		return "记录有误"
	default:
		return "无记录"
	}
}
