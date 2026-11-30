package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"mailshow/internal/app"
	"mailshow/internal/config"
	"mailshow/internal/dkimkey"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "dkim-dns" {
		if err := dkimDNS(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	configPath := flag.String("config", "config.yaml", "配置文件路径")
	flag.Parse()
	cfg, err := config.Load(*configPath)
	if err != nil {
		slog.Error("配置不可用", "err", err)
		os.Exit(1)
	}
	application, err := app.Open(cfg)
	if err != nil {
		slog.Error("启动失败", "err", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := application.Run(ctx); err != nil {
		slog.Error("邮局退出", "err", err)
		os.Exit(1)
	}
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
