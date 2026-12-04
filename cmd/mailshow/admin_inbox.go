package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

	"mailshow/internal/mailutil"
	"mailshow/internal/store"
)

func adminInbox(st *store.Store, args []string) error {
	fs := flag.NewFlagSet("inbox", flag.ContinueOnError)
	folder := fs.String("folder", "inbox", "inbox（收件箱）或 spam（垃圾邮件）")
	offset := fs.Int("offset", 0, "列出邮件时跳过的封数")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 || fs.NArg() > 2 {
		return errors.New("用法：inbox [-folder inbox|spam] [-offset N] 邮箱 [latest|ID]")
	}
	if *folder != "inbox" && *folder != "spam" {
		return errors.New("文件夹请选择 inbox 或 spam")
	}
	if *offset < 0 || (*offset != 0 && fs.NArg() == 2) {
		return errors.New("-offset 只用于列出邮件，且必须为非负整数")
	}
	box, err := st.GetMailboxByEmail(fs.Arg(0))
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("邮箱 %q %w", fs.Arg(0), err)
	}
	if err != nil {
		return err
	}
	if fs.NArg() == 1 {
		return listInbox(st, box, *folder, *offset)
	}

	var id int64
	if fs.Arg(1) == "latest" {
		messages, _, err := st.ListMessages(box.ID, *folder, false, "", 1, 0)
		if err != nil {
			return err
		}
		if len(messages) == 0 {
			fmt.Println("此文件夹没有邮件")
			return nil
		}
		id = messages[0].ID
	} else {
		id, err = strconv.ParseInt(fs.Arg(1), 10, 64)
		if err != nil || id < 1 {
			return errors.New("请使用 latest 或正整数邮件 ID")
		}
	}
	msg, err := st.GetMessage(box.ID, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && msg.Folder != *folder) {
		return fmt.Errorf("%s 的 %s 中邮件 %d %w", box.Email, *folder, id, store.ErrNotFound)
	}
	if err != nil {
		return err
	}
	printInboxMessage(msg)
	return nil
}

func listInbox(st *store.Store, box *store.Mailbox, folder string, offset int) error {
	const pageSize = 20
	messages, more, err := st.ListMessages(box.ID, folder, false, "", pageSize, offset)
	if err != nil {
		return err
	}
	if len(messages) == 0 {
		fmt.Println("此页没有邮件")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\t时间\t状态\t发件人\t主题")
	for _, msg := range messages {
		state := "未读"
		if msg.IsRead {
			state = "已读"
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n", msg.ID, msg.CreatedAt.Local().Format("2006-01-02 15:04:05"),
			state, terminalCell(msg.FromAddr), terminalCell(msg.Subject))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if more {
		fmt.Printf("下一页：inbox -folder %s -offset %d %s\n", folder, offset+pageSize, box.Email)
	}
	return nil
}

func printInboxMessage(msg *store.Message) {
	fmt.Printf("ID：%d\n时间：%s\n发件人：%s\n收件人：%s\n主题：%s\n", msg.ID,
		msg.CreatedAt.Local().Format("2006-01-02 15:04:05"), terminalCell(msg.FromAddr),
		terminalCell(msg.ToAddrs), terminalCell(msg.Subject))
	for _, att := range msg.Attachments {
		fmt.Printf("附件：%s（%d 字节）\n", terminalCell(att.Filename), att.Size)
	}
	body := msg.BodyText
	if strings.TrimSpace(body) == "" {
		body = mailutil.HTMLToText(msg.BodyHTML)
	}
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, body)
	fmt.Printf("\n%s\n", body)
	if msg.Truncated {
		fmt.Println("（正文已截断）")
	}
}
