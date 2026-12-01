package deliver

import (
	"errors"
	"net/textproto"
	"testing"
)

func TestPermanentDeliveryError(t *testing.T) {
	if !permanentDeliveryError(&textproto.Error{Code: 550, Msg: "user unknown"}) {
		t.Fatal("550 应该立刻停止重试")
	}
	if permanentDeliveryError(&textproto.Error{Code: 450, Msg: "try later"}) {
		t.Fatal("450 应该继续重试")
	}
	if permanentDeliveryError(errors.New("dial tcp: timeout")) {
		t.Fatal("网络错误应该继续重试")
	}
}
