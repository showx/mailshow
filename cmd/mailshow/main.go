package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"mailshow/internal/app"
	"mailshow/internal/config"
	"mailshow/internal/dkimkey"
)

func main() {
	if err := run(os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("mailshow", flag.ContinueOnError)
	configPath := fs.String("config", "config.yaml", "配置文件路径")
	noWeb := fs.Bool("no-web", false, "只启动 SMTP 和投递队列，关闭网页和 HTTP API")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "用法:")
		fmt.Fprintln(fs.Output(), "  mailshow [-config 配置文件] [-no-web]     启动邮局")
		fmt.Fprintln(fs.Output(), "  mailshow admin [-config 配置文件] ...    本机命令行管理，使用 admin -h 查看命令")
		fmt.Fprintln(fs.Output(), "  mailshow dkim-dns -h                     查看 DKIM DNS 工具用法")
	}
	if len(args) > 0 {
		switch args[0] {
		case "admin":
			return runAdmin(args[1:])
		case "dkim-dns":
			return dkimDNS(args[1:])
		case "help":
			fs.Usage()
			return nil
		}
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("未知命令 %q。运行 mailshow -h 查看用法", fs.Arg(0))
	}
	cfg, err := config.LoadForService(*configPath, *noWeb)
	if err != nil {
		return fmt.Errorf("配置不可用: %w", err)
	}
	application, err := app.Open(cfg)
	if err != nil {
		return fmt.Errorf("启动失败: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return application.Run(ctx)
}

func dkimDNS(args []string) error {
	fs := flag.NewFlagSet("dkim-dns", flag.ContinueOnError)
	keyPath := fs.String("key", "", "RSA 私钥 PEM 路径")
	domain := fs.String("domain", "", "签名域名")
	selector := fs.String("selector", "mail", "DKIM selector")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *keyPath == "" || *domain == "" {
		return fmt.Errorf("用法: mailshow dkim-dns -key 私钥.pem -domain example.com -selector mail")
	}
	key, err := dkimkey.LoadPEM(*keyPath)
	if err != nil {
		return err
	}
	name, value, err := dkimkey.TXTRecord(*selector, *domain, key)
	if err != nil {
		return err
	}
	fmt.Println("把下面这条 TXT 记录加到域名 DNS：")
	fmt.Println("主机名:", name)
	fmt.Println("类型: TXT")
	fmt.Println("记录值:", value)
	return nil
}
