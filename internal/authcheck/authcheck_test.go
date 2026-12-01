package authcheck

import (
	"strings"
	"testing"
)

func TestUnsignedIsNotSuspicious(t *testing.T) {
	raw := []byte("From: a@b.test\r\nTo: c@d.test\r\nSubject: hi\r\n\r\nbody\r\n")
	summary, bad := Summarize(raw, nil, "")
	if bad {
		t.Fatal("没有签名也不该直接当垃圾")
	}
	if !strings.Contains(summary, "DKIM 无签名") {
		t.Fatalf("summary = %s", summary)
	}
}
