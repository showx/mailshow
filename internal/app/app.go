package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"mailshow/internal/api"
	"mailshow/internal/auth"
	"mailshow/internal/config"
	"mailshow/internal/deliver"
	"mailshow/internal/dkimkey"
	"mailshow/internal/smtpd"
	"mailshow/internal/store"
)

type App struct {
	Config     *config.Config
	Store      *store.Store
	Deliver    *deliver.Service
	Inbound    *smtpd.Server
	Submission *smtpd.Server
	Handler    http.Handler
	httpServer *http.Server
}

func Open(cfg *config.Config) (*App, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		return nil, err
	}
	secret, err := ensureSecret(cfg)
	if err != nil {
		return nil, err
	}
	cfg.JWTSecret = secret
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	created, generated, err := st.BootstrapAdmin(cfg.AdminEmail, cfg.AdminPassword, cfg.AdminName)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	if created && generated != "" {
		fmt.Println("----------------------------------------")
		fmt.Println("已创建管理员", cfg.AdminEmail)
		fmt.Println("初始密码:", generated)
		fmt.Println("请登录后立即修改。此密码只显示这一次。")
		fmt.Println("----------------------------------------")
	} else if created {
		slog.Info("已按配置创建管理员", "email", cfg.AdminEmail)
	}
	keys, err := dkimkey.LoadMap(cfg.DKIMKeys)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	del := deliver.New(cfg, st, keys)
	var tlsConfig *tls.Config
	if cfg.TLSCert != "" {
		cert, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
		if err != nil {
			_ = st.Close()
			return nil, fmt.Errorf("加载证书失败: %w", err)
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	if cfg.AllowInsecureAuth {
		slog.Warn("已允许在未加密的 SMTP 连接上认证。公网环境请配置证书并关闭 allow_insecure_auth")
	}
	if cfg.Hostname == "localhost" {
		slog.Warn("hostname 仍是 localhost。正式收发请改成真实邮件主机名，例如 mail.example.com")
	}
	handler := api.New(cfg, st, del, auth.New(secret), keys).Handler()
	return &App{
		Config:  cfg,
		Store:   st,
		Deliver: del,
		Inbound: &smtpd.Server{
			Addr:              cfg.SMTPListen,
			Hostname:          cfg.Hostname,
			RequireAuth:       false,
			AllowInsecureAuth: cfg.AllowInsecureAuth,
			MaxBytes:          cfg.MaxMessageBytes,
			TLSConfig:         tlsConfig,
			Store:             st,
			Deliver:           del,
		},
		Submission: &smtpd.Server{
			Addr:              cfg.SubmissionListen,
			Hostname:          cfg.Hostname,
			RequireAuth:       true,
			AllowInsecureAuth: cfg.AllowInsecureAuth,
			MaxBytes:          cfg.MaxMessageBytes,
			TLSConfig:         tlsConfig,
			Store:             st,
			Deliver:           del,
		},
		Handler: handler,
	}, nil
}

func (a *App) Run(ctx context.Context) error {
	if err := a.Inbound.Listen(); err != nil {
		return err
	}
	if err := a.Submission.Listen(); err != nil {
		_ = a.Inbound.Close()
		return err
	}
	a.httpServer = &http.Server{
		Addr:              a.Config.HTTPListen,
		Handler:           a.Handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 3)
	go func() { errCh <- ignoreClosed(a.Inbound.Serve()) }()
	go func() { errCh <- ignoreClosed(a.Submission.Serve()) }()
	go func() { errCh <- ignoreClosed(a.httpServer.ListenAndServe()) }()
	go a.Deliver.Run(ctx)
	slog.Info("邮局已启动",
		"http", a.Config.HTTPListen,
		"smtp", a.Inbound.AddrString(),
		"submission", a.Submission.AddrString(),
		"hostname", a.Config.Hostname,
	)
	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return a.Shutdown(shutCtx)
	case err := <-errCh:
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = a.Shutdown(shutCtx)
		return err
	}
}

func (a *App) Shutdown(ctx context.Context) error {
	_ = a.Inbound.Close()
	_ = a.Submission.Close()
	if a.httpServer != nil {
		_ = a.httpServer.Shutdown(ctx)
	}
	if a.Store != nil {
		return a.Store.Close()
	}
	return nil
}

func (a *App) Close() error {
	_ = a.Inbound.Close()
	_ = a.Submission.Close()
	if a.Store != nil {
		return a.Store.Close()
	}
	return nil
}

func ensureSecret(cfg *config.Config) (string, error) {
	if cfg.JWTSecret != "" {
		if len(cfg.JWTSecret) < 16 {
			return "", fmt.Errorf("jwt_secret 至少 16 位，或留空让程序自动生成")
		}
		return cfg.JWTSecret, nil
	}
	path := filepath.Join(cfg.DataDir, "jwt.secret")
	if b, err := os.ReadFile(path); err == nil && len(b) >= 16 {
		return string(b), nil
	}
	secret, err := randomHex(32)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(secret), 0600); err != nil {
		return "", err
	}
	return secret, nil
}

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := readFull(buf); err != nil {
		return "", err
	}
	const hexdigits = "0123456789abcdef"
	out := make([]byte, n*2)
	for i, b := range buf {
		out[i*2] = hexdigits[b>>4]
		out[i*2+1] = hexdigits[b&0x0f]
	}
	return string(out), nil
}

func ignoreClosed(err error) error {
	if err == nil || errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}
