package deliver

import (
	"bytes"
	"errors"
	"net/mail"
	"slices"
	"strings"

	"mailshow/internal/mailutil"
	"mailshow/internal/store"
)

// SenderAddress resolves a web sender selection in the currently opened mailbox.
func (d *Service) SenderAddress(box *store.Mailbox, selected string) (string, error) {
	if selected == "" {
		selected = box.Email
	}
	return senderAddress(d.store.DeliveryQueries, box, selected)
}

func senderAddress(q *store.DeliveryQueries, box *store.Mailbox, address string) (string, error) {
	from, err := mailutil.CanonicalEmail(address)
	if err != nil {
		return "", smtpErr(501, "5.1.7 invalid sender", "发件人地址格式不正确")
	}
	if from == box.Email {
		return from, nil
	}
	aliases, err := q.SenderAliases(box.ID)
	if err != nil {
		return "", err
	}
	if !slices.Contains(aliases, from) {
		return "", smtpErr(550, "5.7.1 unauthorized sender", "此邮箱没有该发件地址的授权，请重新选择发件人")
	}
	return from, nil
}

// Use the address owner for the return path and hourly accounting, including alias submissions.
func envelopeOwner(q *store.DeliveryQueries, user *store.Mailbox, address string) (*store.Mailbox, error) {
	if user == nil {
		return nil, smtpErr(530, "5.7.0 authentication required", "请先登录")
	}
	if !user.Active {
		return nil, smtpErr(550, "5.7.1 mailbox disabled", "邮箱已停用")
	}
	if user.IsAdmin && !strings.EqualFold(address, user.Email) {
		box, err := q.GetMailboxByEmail(address)
		if err == nil && box.Active {
			return box, nil
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	_, err := senderAddress(q, user, address)
	return user, err
}

func authorAddress(raw []byte) (string, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err == nil && len(msg.Header["From"]) == 1 {
		author, err := mail.ParseAddress(msg.Header.Get("From"))
		if err == nil {
			if from, err := mailutil.CanonicalEmail(author.Address); err == nil {
				return from, nil
			}
		}
	}
	return "", smtpErr(550, "5.6.0 one From address required", "提交的邮件必须有一个有效的发件地址")
}
