package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"mailshow/internal/mailutil"
)

// Config 是邮局进程的全部运行参数。相对路径相对于配置文件所在目录。
type Config struct {
	DisableWeb        bool              `yaml:"disable_web"`
	HTTPListen        string            `yaml:"http_listen"`
	SMTPListen        string            `yaml:"smtp_listen"`
	SubmissionListen  string            `yaml:"submission_listen"`
	Hostname          string            `yaml:"hostname"`
	DataDir           string            `yaml:"data_dir"`
	WebDir            string            `yaml:"web_dir"`
	JWTSecret         string            `yaml:"jwt_secret"`
	MaxMessageBytes   int64             `yaml:"max_message_bytes"`
	AllowInsecureAuth bool              `yaml:"allow_insecure_auth"`
	TLSCert           string            `yaml:"tls_cert"`
	TLSKey            string            `yaml:"tls_key"`
	AdminEmail        string            `yaml:"admin_email"`
	AdminPassword     string            `yaml:"admin_password"`
	AdminName         string            `yaml:"admin_name"`
	RelayHost         string            `yaml:"relay_host"`
	RelayPort         int               `yaml:"relay_port"`
	RelayUser         string            `yaml:"relay_user"`
	RelayPassword     string            `yaml:"relay_password"`
	RelayTLS          *bool             `yaml:"relay_tls"`
	RelayImplicitTLS  bool              `yaml:"relay_implicit_tls"`
	DKIMSelector      string            `yaml:"dkim_selector"`
	DKIMKeys          map[string]string `yaml:"dkim_keys"`
	// 每个邮箱每小时最多外发的收件人数。0 表示不限制。
	OutboundPerHour int `yaml:"outbound_per_hour"`
	// 未写时允许别名转到外域。设为 false 后，别名只能转到本站邮箱。
	AllowExternalForward *bool `yaml:"allow_external_forward"`
	// 仅信任来自本机代理且由代理覆写的 X-Real-IP。
	TrustLoopbackProxy bool `yaml:"trust_loopback_proxy"`
}

func defaults() *Config {
	return &Config{
		HTTPListen:        "127.0.0.1:8080",
		SMTPListen:        "127.0.0.1:2525",
		SubmissionListen:  "127.0.0.1:1587",
		Hostname:          "localhost",
		DataDir:           "./data",
		WebDir:            "./web/dist",
		MaxMessageBytes:   25 << 20,
		AllowInsecureAuth: true,
		AdminEmail:        "admin@localhost",
		AdminName:         "管理员",
		RelayPort:         587,
		DKIMSelector:      "mail",
		OutboundPerHour:   100,
	}
}

func Load(path string) (*Config, error) {
	return LoadForService(path, false)
}

func LoadForService(path string, noWeb bool) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置失败: %w", err)
	}
	cfg := defaults()
	if err := yaml.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}
	cfg.DisableWeb = cfg.DisableWeb || noWeb
	base, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	cfg.DataDir = resolve(base, cfg.DataDir)
	cfg.WebDir = resolve(base, cfg.WebDir)
	cfg.TLSCert = resolveOptional(base, cfg.TLSCert)
	cfg.TLSKey = resolveOptional(base, cfg.TLSKey)
	if cfg.DKIMKeys == nil {
		cfg.DKIMKeys = map[string]string{}
	}
	normalized := make(map[string]string, len(cfg.DKIMKeys))
	for domain, keyPath := range cfg.DKIMKeys {
		domain = strings.ToLower(strings.TrimSpace(domain))
		if domain == "" {
			continue
		}
		normalized[domain] = resolve(base, keyPath)
	}
	cfg.DKIMKeys = normalized
	cfg.AdminEmail = strings.ToLower(strings.TrimSpace(cfg.AdminEmail))
	cfg.Hostname = strings.ToLower(strings.TrimSpace(cfg.Hostname))
	cfg.RelayHost = strings.TrimSpace(cfg.RelayHost)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) Validate() error {
	if c.MaxMessageBytes <= 0 {
		c.MaxMessageBytes = 25 << 20
	}
	if c.RelayPort == 0 {
		c.RelayPort = 587
	}
	if c.DKIMSelector == "" {
		c.DKIMSelector = "mail"
	}
	if c.AdminName == "" {
		c.AdminName = "管理员"
	}
	if !c.DisableWeb && strings.TrimSpace(c.HTTPListen) == "" {
		return fmt.Errorf("启用网页时 http_listen 不能为空")
	}
	if strings.TrimSpace(c.SMTPListen) == "" || strings.TrimSpace(c.SubmissionListen) == "" {
		return fmt.Errorf("smtp_listen、submission_listen 不能为空")
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return fmt.Errorf("data_dir 不能为空")
	}
	if _, err := mailutil.CanonicalEmail(c.AdminEmail); err != nil {
		return fmt.Errorf("admin_email 不正确: %w", err)
	}
	if !mailutil.ValidDomain(c.Hostname) {
		return fmt.Errorf("hostname 必须是合法主机名，当前为 %q", c.Hostname)
	}
	if c.OutboundPerHour < 0 {
		c.OutboundPerHour = 0
	}
	if c.AdminPassword != "" && len(c.AdminPassword) < 8 {
		return fmt.Errorf("admin_password 至少 8 位；留空将在首次启动时生成密码并保存到数据目录")
	}
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return fmt.Errorf("tls_cert 和 tls_key 需要同时配置")
	}
	return nil
}

// ExternalForward 表示别名能否转到外域。配置里没写这一项时允许。
func (c *Config) ExternalForward() bool {
	if c.AllowExternalForward == nil {
		return true
	}
	return *c.AllowExternalForward
}

// RelaySTARTTLS 表示连接中继后是否必须升级到 TLS。
// 未写 relay_tls 时，只要配置了中继就默认开启。
func (c *Config) RelaySTARTTLS() bool {
	if c.RelayHost == "" || c.RelayImplicitTLS {
		return false
	}
	if c.RelayTLS == nil {
		return true
	}
	return *c.RelayTLS
}

func resolve(base, p string) string {
	p = strings.TrimSpace(p)
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(base, p)
}

func resolveOptional(base, p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	return resolve(base, p)
}
