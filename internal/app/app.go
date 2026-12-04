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
	if !cfg.DisableWeb {
		secret, err := ensureSecret(cfg)
		if err != nil {
			return nil, err
		}
		cfg.JWTSecret = secret
	}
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
		slog.Info("已创建管理员。请读取初始密码文件，登录修改密码后删除该文件", "email", cfg.AdminEmail,
			"file", filepath.Join(cfg.DataDir, store.InitialPasswordFile))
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
	var handler http.Handler
	if !cfg.DisableWeb {
		handler = api.New(cfg, st, del, auth.New(cfg.JWTSecret), keys).Handler()
	}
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
		return fmt.Errorf("SMTP 收信端口监听失败: %w", err)
	}
	if err := a.Submission.Listen(); err != nil {
		_ = a.Inbound.Close()
		return fmt.Errorf("SMTP 提交端口监听失败: %w", err)
	}
	errCh := make(chan error, 3)
	httpAddr := "已关闭"
	if !a.Config.DisableWeb {
		webListener, err := net.Listen("tcp", a.Config.HTTPListen)
		if err != nil {
			_ = a.Submission.Close()
			_ = a.Inbound.Close()
			return fmt.Errorf("网页端口监听失败: %w", err)
		}
		a.httpServer = &http.Server{
			Addr:              a.Config.HTTPListen,
			Handler:           a.Handler,
			ReadHeaderTimeout: 10 * time.Second,
		}
		httpAddr = webListener.Addr().String()
		go func() { errCh <- ignoreClosed(a.httpServer.Serve(webListener)) }()
	}
	go func() { errCh <- ignoreClosed(a.Inbound.Serve()) }()
	go func() { errCh <- ignoreClosed(a.Submission.Serve()) }()
	workerCtx, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		a.Deliver.Run(workerCtx)
	}()
	slog.Info("邮局已启动",
		"http", httpAddr,
		"smtp", a.Inbound.AddrString(),
		"submission", a.Submission.AddrString(),
		"hostname", a.Config.Hostname,
	)
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-errCh:
	}
	stopWorker()
	<-workerDone
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return errors.Join(serveErr, a.Shutdown(shutCtx))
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
	secret, err := randomHex(32)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if len(b) < 16 {
			return "", fmt.Errorf("登录密钥文件 %s 内容不完整，请从备份恢复或移走后重新启动", path)
		}
		return string(b), nil
	}
	if err != nil {
		return "", err
	}
	if _, err = f.WriteString(secret); err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(path)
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
