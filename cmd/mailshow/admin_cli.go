package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"text/tabwriter"

	"golang.org/x/term"

	"mailshow/internal/mailutil"
	"mailshow/internal/store"
)

const domainHelp = `  domain list
  domain add|enable|disable|delete 域名`

const mailboxHelp = `  mailbox list
  mailbox add [-name 显示名] [-admin] [-quota-mb MB] 邮箱
  mailbox set [-name 显示名] [-admin=true|false] [-active=true|false] [-quota-mb MB] 邮箱
  mailbox passwd|enable|disable|delete 邮箱
    add 和 passwd 从终端隐藏输入或从标准输入第一行读取密码。
    新邮箱默认容量 1024 MB，0 表示不限容量。delete 同时删除邮箱中的邮件。`

const accessHelp = `  access list 登录邮箱
  access set 登录邮箱 [目标邮箱 ...]   替换该账号的全部邮箱授权，省略目标即清空`

const adminEntitiesHelp = domainHelp + "\n" + mailboxHelp + "\n" + accessHelp

func adminEntities(st *store.Store, args []string) error {
	if len(args) == 0 {
		return errors.New(adminEntitiesHelp)
	}
	switch args[0] {
	case "domain":
		return adminDomain(st, args[1:])
	case "mailbox":
		return adminMailbox(st, args[1:])
	case "access":
		return adminAccess(st, args[1:])
	default:
		return errors.New(adminEntitiesHelp)
	}
}

func adminDomain(st *store.Store, args []string) error {
	if len(args) == 1 && args[0] == "list" {
		items, err := st.ListDomains()
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "域名\t启用")
		for _, d := range items {
			fmt.Fprintf(w, "%s\t%t\n", d.Name, d.Active)
		}
		return w.Flush()
	}
	if len(args) != 2 {
		return errors.New(domainHelp)
	}
	switch args[0] {
	case "add":
		d, err := st.CreateDomain(args[1])
		if err != nil {
			return err
		}
		fmt.Println("已添加域名", d.Name)
	case "enable", "disable", "delete":
		d, err := st.GetDomainByName(args[1])
		if err != nil {
			return err
		}
		if args[0] == "delete" {
			if err := st.DeleteDomain(d.ID); err != nil {
				return err
			}
			fmt.Println("已删除域名", d.Name)
		} else {
			if err := st.SetDomainActive(d.ID, args[0] == "enable"); err != nil {
				return err
			}
			fmt.Printf("%s 启用=%t\n", d.Name, args[0] == "enable")
		}
	default:
		return errors.New(domainHelp)
	}
	return nil
}

func adminMailbox(st *store.Store, args []string) error {
	if len(args) == 0 {
		return errors.New(mailboxHelp)
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return errors.New(mailboxHelp)
		}
		items, err := st.ListMailboxes()
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "邮箱\t显示名\t管理员\t启用\t容量(MB，0 为不限)")
		for _, box := range items {
			fmt.Fprintf(w, "%s\t%s\t%t\t%t\t%d\n", box.Email, terminalCell(box.DisplayName), box.IsAdmin, box.Active, box.QuotaBytes>>20)
		}
		return w.Flush()
	case "add", "set":
		return writeMailbox(st, args[0], args[1:])
	case "passwd", "enable", "disable", "delete":
		if len(args) != 2 {
			return errors.New(mailboxHelp)
		}
		box, err := st.GetMailboxByEmail(args[1])
		if err != nil {
			return err
		}
		if args[0] == "delete" {
			if err := st.DeleteMailbox(box.ID); err != nil {
				return err
			}
			fmt.Println("已删除邮箱", box.Email)
			return nil
		}
		patch := store.MailboxPatch{}
		if args[0] == "passwd" {
			password, err := mailboxPassword()
			if err != nil {
				return err
			}
			patch.Password = &password
		} else {
			active := args[0] == "enable"
			patch.Active = &active
		}
		if _, err := st.UpdateMailbox(box.ID, patch); err != nil {
			return err
		}
		fmt.Println("已更新邮箱", box.Email)
	default:
		return errors.New(mailboxHelp)
	}
	return nil
}

func writeMailbox(st *store.Store, action string, args []string) error {
	fs := flag.NewFlagSet("mailbox "+action, flag.ContinueOnError)
	name := fs.String("name", "", "显示名")
	admin := fs.Bool("admin", false, "管理员权限")
	quotaMB := fs.Int64("quota-mb", 1024, "邮箱容量，0 为不限制")
	var active bool
	if action == "set" {
		fs.BoolVar(&active, "active", true, "启用邮箱")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || (action == "set" && fs.NFlag() == 0) {
		return errors.New(mailboxHelp)
	}
	if *quotaMB < 0 || *quotaMB > 102400 {
		return errors.New("邮箱容量范围是 0 至 102400 MB")
	}
	quota := *quotaMB << 20
	if action == "add" {
		local, domain, err := mailutil.Split(fs.Arg(0))
		if err != nil {
			return err
		}
		d, err := st.GetDomainByName(domain)
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("请先添加域名 %s", domain)
		}
		if err != nil {
			return err
		}
		password, err := mailboxPassword()
		if err != nil {
			return err
		}
		box, err := st.CreateMailbox(d.ID, local, *name, password, *admin, quota)
		if err != nil {
			return err
		}
		fmt.Println("已添加邮箱", box.Email)
		return nil
	}
	box, err := st.GetMailboxByEmail(fs.Arg(0))
	if err != nil {
		return err
	}
	patch := store.MailboxPatch{}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "name":
			patch.DisplayName = name
		case "admin":
			patch.IsAdmin = admin
		case "quota-mb":
			patch.QuotaBytes = &quota
		case "active":
			patch.Active = &active
		}
	})
	if _, err := st.UpdateMailbox(box.ID, patch); err != nil {
		return err
	}
	fmt.Println("已更新邮箱", box.Email)
	return nil
}

func mailboxPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, "输入新密码（至少 8 位，输入时隐藏）：")
		password, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(password), err
	}
	scanner := bufio.NewScanner(os.Stdin)
	if scanner.Scan() {
		return scanner.Text(), nil
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", errors.New("请从标准输入提供一行密码")
}

func adminAccess(st *store.Store, args []string) error {
	if len(args) < 2 || (args[0] != "list" && args[0] != "set") || (args[0] == "list" && len(args) != 2) {
		return errors.New(accessHelp)
	}
	actor, err := st.GetMailboxByEmail(args[1])
	if err != nil {
		return err
	}
	if args[0] == "list" {
		ids, err := st.ListDelegatedMailboxIDs(actor.ID)
		if err != nil {
			return err
		}
		fmt.Println("已授权访问的邮箱")
		for _, id := range ids {
			box, err := st.GetMailbox(id)
			if err != nil {
				return err
			}
			fmt.Println(box.Email)
		}
		return nil
	}
	var ids []int64
	for _, email := range args[2:] {
		box, err := st.GetMailboxByEmail(email)
		if err != nil {
			return fmt.Errorf("目标邮箱 %q: %w", email, err)
		}
		ids = append(ids, box.ID)
	}
	if err := st.ReplaceDelegatedMailboxes(actor.ID, ids); err != nil {
		return err
	}
	fmt.Println("已更新邮箱授权", actor.Email)
	return nil
}
