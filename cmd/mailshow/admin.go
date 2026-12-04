package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

	"mailshow/internal/config"
	"mailshow/internal/store"
)

const adminOperationsHelp = `  status                                     查看数据库中的邮箱和队列统计
  inbox [-folder inbox|spam] [-offset N] 邮箱 [latest|ID]
                                             列出最近 20 封来信，或查看最新一封或指定编号的正文
  alias list                                 列出转发别名
  alias add [-send-as] ADDRESS TARGET ...    创建别名，支持 '*@域名'
  alias send-as ADDRESS on|off               设置别名发件权限
  alias delete ADDRESS                       删除别名
  queue list                                 显示最近 100 条外发记录
  queue retry ID                             将待投递或失败的记录设为待重试
  queue delete ID                            移除待投递或失败的记录`

func runAdmin(args []string) error {
	fs := flag.NewFlagSet("admin", flag.ContinueOnError)
	path := fs.String("config", "config.yaml", "邮局服务使用的配置文件")
	help := "用法：mailshow admin [-config 配置文件] 命令\n\n" + adminEntitiesHelp + "\n" + adminOperationsHelp
	fs.Usage = func() { fmt.Fprintln(fs.Output(), help) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	args = fs.Args()
	if len(args) == 0 || (len(args) == 1 && args[0] == "help") {
		fmt.Println(help)
		return nil
	}
	switch args[0] {
	case "status", "inbox", "alias", "queue", "domain", "mailbox", "access":
	default:
		return fmt.Errorf("未知管理命令 %q，请用 mailshow admin -h 查看用法", args[0])
	}
	if (len(args) == 2 || len(args) == 3) && (args[len(args)-1] == "-h" || args[len(args)-1] == "--help") {
		fmt.Println(help)
		return nil
	}
	cfg, err := config.LoadForService(*path, true)
	if err != nil {
		return err
	}
	st, err := store.OpenExisting(cfg.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	switch args[0] {
	case "inbox":
		return adminInbox(st, args[1:])
	case "alias":
		return adminAlias(st, args[1:])
	case "queue":
		return adminQueue(st, args[1:])
	case "status":
		if len(args) != 1 {
			return fmt.Errorf("用法：status")
		}
		stats, err := st.Stats()
		if err == nil {
			fmt.Printf("主机 %s\n数据目录 %s\n域名 %d  邮箱 %d  邮件 %d  待投递 %d  投递失败 %d\n",
				cfg.Hostname, terminalCell(cfg.DataDir), stats.Domains, stats.Mailboxes, stats.Messages, stats.QueuePending, stats.QueueFailed)
		}
		return err
	default:
		return adminEntities(st, args)
	}
}

// Remote SMTP responses and user-supplied fields can contain terminal controls.
func terminalCell(value string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, value)
}

func aliasAddress(st *store.Store, address string) (*store.Domain, string, error) {
	source, name, ok := strings.Cut(strings.ToLower(strings.TrimSpace(address)), "@")
	if !ok || source == "" || name == "" {
		return nil, "", fmt.Errorf("请提供完整别名地址，如 sales@example.com")
	}
	domain, err := st.GetDomainByName(name)
	return domain, source, err
}

func adminAlias(st *store.Store, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("用法：alias list|add|send-as|delete")
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return fmt.Errorf("用法：alias list")
		}
		items, err := st.ListAliases()
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "别名\t转发目标\t可用作发件地址")
		for _, a := range items {
			fmt.Fprintf(w, "%s@%s\t%s\t%t\n", a.Source, a.Domain, strings.Join(a.Destinations, ", "), a.SendAs)
		}
		return w.Flush()
	case "add":
		fs := flag.NewFlagSet("alias add", flag.ContinueOnError)
		sendAs := fs.Bool("send-as", false, "允许目标邮箱用此别名发件")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() < 2 {
			return fmt.Errorf("用法：alias add [-send-as] ADDRESS TARGET ...")
		}
		domain, source, err := aliasAddress(st, fs.Arg(0))
		if err != nil {
			return err
		}
		a, err := st.CreateAliasWithSendAs(domain.ID, source, fs.Args()[1:], *sendAs)
		if err != nil {
			return err
		}
		fmt.Printf("已创建别名 %s@%s → %s\n", a.Source, a.Domain, strings.Join(a.Destinations, ", "))
		return nil
	case "delete", "send-as":
		if args[0] == "delete" && len(args) != 2 {
			return fmt.Errorf("用法：alias delete ADDRESS")
		}
		if args[0] == "send-as" && (len(args) != 3 || (args[2] != "on" && args[2] != "off")) {
			return fmt.Errorf("用法：alias send-as ADDRESS on|off")
		}
		domain, source, err := aliasAddress(st, args[1])
		if err != nil {
			return err
		}
		a, err := st.FindAlias(domain.ID, source)
		if err != nil {
			return err
		}
		if args[0] == "delete" {
			if err := st.DeleteAlias(a.ID); err != nil {
				return err
			}
			fmt.Printf("已删除别名 %s@%s\n", a.Source, a.Domain)
			return nil
		}
		if err := st.SetAliasSendAs(a.ID, args[2] == "on"); err != nil {
			return err
		}
		fmt.Printf("已更新 %s@%s 的发件权限\n", a.Source, a.Domain)
		return nil
	default:
		return fmt.Errorf("未知别名命令 %q", args[0])
	}
}

func adminQueue(st *store.Store, args []string) error {
	if len(args) == 1 && args[0] == "list" {
		items, err := st.ListQueue(100)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\t发件人\t收件人\t状态\t尝试次数\t最近错误")
		for _, item := range items {
			fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%d\t%s\n", item.ID, terminalCell(item.MailFrom),
				terminalCell(item.RcptTo), item.Status, item.Attempts, terminalCell(item.LastError))
		}
		return w.Flush()
	}
	if len(args) != 2 || (args[0] != "retry" && args[0] != "delete") {
		return fmt.Errorf("用法：queue list、queue retry ID 或 queue delete ID")
	}
	id, err := strconv.ParseInt(args[1], 10, 64)
	if err != nil || id < 1 {
		return fmt.Errorf("队列 ID 必须为正整数")
	}
	if args[0] == "retry" {
		if err := st.RetryQueue(id); err != nil {
			return err
		}
		fmt.Printf("队列记录 %d 已设为待重试\n", id)
		return nil
	}
	if err := st.DeleteQueue(id); err != nil {
		return err
	}
	fmt.Printf("已移除队列记录 %d\n", id)
	return nil
}
