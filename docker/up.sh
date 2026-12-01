#!/bin/sh
set -eu
umask 077
cd "$(dirname "$0")/.."

command -v docker >/dev/null || { echo "请先安装 Docker 和 Docker Compose v2。" >&2; exit 1; }
docker compose version >/dev/null
docker info >/dev/null

if [ -f config.yaml ]; then
    echo "使用已有 config.yaml 和数据目录。请确认容器内的网页监听 :8080。"
elif [ -e config.yaml ] || [ -L config.yaml ]; then
    echo "config.yaml 需要是可读的普通文件，请检查同名目录或无效链接。" >&2
    exit 1
else
    if [ -e data/mailshow.db ]; then
        echo "发现已有邮局数据，请先恢复与它配套的 config.yaml。" >&2
        exit 1
    fi
    domain=$(printf '%s' "${1:-}" | tr '[:upper:]' '[:lower:]')
    if ! MAILSHOW_DOMAIN="$domain" LC_ALL=C awk 'BEGIN {
        domain = ENVIRON["MAILSHOW_DOMAIN"]
        if (length(domain) > 248 || domain !~ /^[a-z0-9.-]+$/) exit 1
        n = split(domain, labels, /\./)
        if (n < 2) exit 1
        for (i = 1; i <= n; i++)
            if (!length(labels[i]) || length(labels[i]) > 63 || labels[i] ~ /^-|-$/) exit 1
    }'; then
        echo "首次搭建请提供邮箱域名，例如 sh docker/up.sh example.com。" >&2
        exit 1
    fi
    temp_config=$(mktemp ./config.yaml.XXXXXX)
    trap 'rm -f "$temp_config"' 0
    cat >"$temp_config" <<EOF
http_listen: ":8080"
smtp_listen: ":25"
submission_listen: ":587"
hostname: "mail.$domain"
data_dir: "/var/lib/mailshow"
web_dir: "/opt/mailshow/web/dist"
admin_email: "admin@$domain"
allow_insecure_auth: false
# 将 SMTP 证书和私钥放在宿主机的 secrets 目录内，填写容器内路径后重启服务。
# tls_cert: "/etc/mailshow/secrets/fullchain.pem"
# tls_key: "/etc/mailshow/secrets/privkey.pem"
EOF
    ln "$temp_config" config.yaml
    echo "已创建 config.yaml，管理员为 admin@$domain。"
fi

mkdir -p data secrets
if ! docker compose up -d --build --wait --wait-timeout 90; then
    echo "启动失败。请用 docker compose ps -a 和 docker compose logs --tail 50 mailshow 查看原因。" >&2
    exit 1
fi
echo "管理入口 http://127.0.0.1:8080/admin/login"
echo "查看首次密码：docker compose exec mailshow cat /var/lib/mailshow/initial-admin-password"
echo "公网访问网页需配置 HTTPS 反向代理。启用邮件客户端提交前，请在 config.yaml 填写 SMTP 证书路径。"
