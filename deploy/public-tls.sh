#!/bin/sh
# Called by install.sh after creating the mailshow service account.
set -eu

fail() { echo "$*" >&2; exit 1; }
host=${1:?缺少邮件主机名}
email=${2:?缺少管理员邮箱}
mode=${3:-issue}
case "$host" in .*|*.|*..*|*[!a-z0-9.-]*|'') fail "无效的主机名 $host";; esac
[ "$(id -u)" = 0 ] || fail "配置 HTTPS 需要 root 权限。"

set --
for tool in nginx certbot curl; do
    if ! command -v "$tool" >/dev/null; then set -- "$@" "$tool"; fi
done
if [ "$#" -gt 0 ]; then
    command -v apt-get >/dev/null || fail "请在 Debian 或 Ubuntu 上安装 nginx、certbot 和 curl 后重试。"
    apt-get update
    DEBIAN_FRONTEND=noninteractive apt-get install -y "$@" ca-certificates
fi

# Debian packages and the Certbot snap install different renewal units.
if systemctl cat certbot.timer >/dev/null 2>&1; then
    renewal_timer=certbot.timer
elif systemctl cat snap.certbot.renew.timer >/dev/null 2>&1; then
    renewal_timer=snap.certbot.renew.timer
else
    fail "找不到 Certbot 自动续期定时器，请通过 apt 或 snap 安装带自动续期的 Certbot 后重试。"
fi

site=/etc/nginx/conf.d/mailshow.conf
webroot=/var/www/mailshow-acme
lineage=/etc/letsencrypt/live/mailshow-$host
hook=/etc/letsencrypt/renewal-hooks/deploy/mailshow
marker="# Managed by Mailshow for $host"
for managed in "$site" "$hook"; do
    if [ -e "$managed" ] || [ -L "$managed" ]; then
        [ -f "$managed" ] && [ ! -L "$managed" ] && grep -Fxq "$marker" "$managed" ||
            fail "已有文件 $managed 不属于此域名的安装，请先确认配置。"
    fi
done
umask 077
tmp=$(mktemp -d /etc/mailshow/.public-tls-XXXXXXXXXX)
probe=
trap 'rm -rf "$tmp"; if [ -n "$probe" ]; then rm -f "$probe"; fi' EXIT
trap 'exit 1' HUP INT TERM
install -d -m 0755 "$webroot" "$webroot/.well-known" "$webroot/.well-known/acme-challenge"

# Keep the challenge path available across redirects and renewals.
{
    echo "$marker"
    echo "server {"
    echo "    listen 80;"
    if grep -q . /proc/net/if_inet6 2>/dev/null; then echo "    listen [::]:80;"; fi
    echo "    server_name $host;"
    echo "    location ^~ /.well-known/acme-challenge/ { root $webroot; }"
} > "$tmp/http"

write_site() {
    cp "$tmp/http" "$tmp/site"
    if [ -s "$lineage/fullchain.pem" ] && [ -s "$lineage/privkey.pem" ]; then
        {
            echo "    location / { return 301 https://$host\$request_uri; }"
            echo "}"
            echo "server {"
            echo "    listen 443 ssl;"
            if grep -q . /proc/net/if_inet6 2>/dev/null; then echo "    listen [::]:443 ssl;"; fi
            echo "    server_name $host;"
            echo "    ssl_certificate $lineage/fullchain.pem;"
            echo "    ssl_certificate_key $lineage/privkey.pem;"
            cat <<'NGINX'
    client_max_body_size 64m;
    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
NGINX
        } >> "$tmp/site"
    else
        printf '%s\n' '    location / { return 503; }' '}' >> "$tmp/site"
    fi
    if [ -f "$site" ]; then cp "$site" "$tmp/previous"; fi
    install -m 0644 "$tmp/site" "$site"
    if ! nginx -t > "$tmp/check" 2>&1 || grep -Fiq "conflicting server name \"$host\"" "$tmp/check"; then
        cat "$tmp/check" >&2
        if [ -f "$tmp/previous" ]; then install -m 0644 "$tmp/previous" "$site"; else rm -f "$site"; fi
        fail "请检查 Nginx 是否已为 $host 配置站点，解决冲突后重试。"
    fi
    systemctl enable --now nginx
    systemctl reload nginx
}

write_site
probe=$(mktemp "$webroot/.well-known/acme-challenge/mailshow-XXXXXXXXXX")
token=${probe##*/}
echo "$token" > "$probe"
chmod 0644 "$probe"
tries=0
until [ "$(curl -fsS --noproxy '*' --max-time 5 -H "Host: $host" "http://127.0.0.1/.well-known/acme-challenge/$token")" = "$token" ]; do
    tries=$((tries + 1))
    [ "$tries" -lt 5 ] || fail "Nginx 未能提供域名验证文件，请检查 conf.d 是否已启用。"
    sleep 1
done

if [ "$mode" = --prepare ]; then
    # Keep the temporary certificate out of nginx. The SMTP listener requires a
    # keypair at startup. The deploy hook atomically replaces these symlinks.
    if [ ! -s /etc/mailshow/privkey.pem ] || [ ! -s /etc/mailshow/fullchain.pem ]; then
        bootstrap=/etc/mailshow/bootstrap-tls
        for name in privkey.pem fullchain.pem; do
            dest=/etc/mailshow/$name
            if [ -e "$dest" ] || [ -L "$dest" ]; then
                [ "$(readlink "$dest")" = "$bootstrap/$name" ] || fail "已有不完整的 SMTP 证书，请检查 $dest。"
            fi
        done
        if [ ! -d "$bootstrap" ]; then
            mkdir "$tmp/bootstrap"
            openssl req -new -x509 -newkey rsa:2048 -nodes -days 365 \
                -subj "/CN=$host" -addext "subjectAltName=DNS:$host" \
                -keyout "$tmp/bootstrap/privkey.pem" -out "$tmp/bootstrap/fullchain.pem"
            chown -R root:mailshow "$tmp/bootstrap"
            chmod 0750 "$tmp/bootstrap"
            chmod 0640 "$tmp/bootstrap/"*.pem
            mv -T "$tmp/bootstrap" "$bootstrap"
        fi
        for name in privkey.pem fullchain.pem; do
            [ -s "$bootstrap/$name" ] || fail "本机证书不完整，请检查 $bootstrap。"
            [ -e "/etc/mailshow/$name" ] || ln -s "$bootstrap/$name" "/etc/mailshow/$name"
        done
    fi
    exit 0
fi

echo "正在为 $host 申请或复用 Let's Encrypt 证书。"
(umask 022; certbot certonly --webroot -w "$webroot" --cert-name "mailshow-$host" -d "$host" \
    --email "$email" --agree-tos --non-interactive --keep-until-expiring) ||
    fail "证书申请失败。请确认域名直接解析到本机，公网可访问 TCP 80，然后重新运行安装命令。"

# Certbot's directory hook also sees renewals for other sites on this server.
install -d -m 0755 "$(dirname "$hook")"
{
    echo '#!/bin/sh'
    echo "$marker"
    echo 'set -eu'
    echo "[ \"\${RENEWED_LINEAGE:-}\" = '$lineage' ] || exit 0"
    cat <<'HOOK'
umask 077
stage=$(mktemp -d /etc/mailshow/.tls-XXXXXXXXXX)
trap 'rm -rf "$stage"' EXIT
install -o root -g mailshow -m 0640 "$RENEWED_LINEAGE/privkey.pem" "$stage/privkey.pem"
install -o root -g mailshow -m 0640 "$RENEWED_LINEAGE/fullchain.pem" "$stage/fullchain.pem"
mv -f "$stage/privkey.pem" /etc/mailshow/privkey.pem
mv -f "$stage/fullchain.pem" /etc/mailshow/fullchain.pem
# The installer starts both services itself. A scheduled renewal applies the
# changed certificate to services that are already running.
if [ "${1:-}" != "--install" ]; then
    systemctl reload nginx
    if systemctl is-active --quiet mailshow; then systemctl restart mailshow; fi
fi
HOOK
} > "$tmp/hook"
install -m 0755 "$tmp/hook" "$hook"
write_site
RENEWED_LINEAGE="$lineage" "$hook" --install
systemctl enable --now "$renewal_timer"
