#!/bin/sh
# Activated by mailshow-public-tls.timer until the public certificate is live.
set -eu
exec 9>>/run/mailshow-install.lock
flock -n 9 || exit 0
pending=/etc/mailshow/pending-public-tls
[ -f "$pending" ] || exit 0
read -r host expected_ip < "$pending"
config=/etc/mailshow/config.yaml
domain=$(sed -n '1s/^# Mailshow public setup: \([^ ]*\) .*/\1/p' "$config")
if [ -z "$domain" ] || ! grep -Fxq "# Mailshow public setup: $domain $host" "$config" ||
   ! grep -Fxq "hostname: \"$host\"" "$config" ||
   ! grep -Fxq 'tls_cert: "/etc/mailshow/fullchain.pem"' "$config" ||
   ! grep -Fxq 'tls_key: "/etc/mailshow/privkey.pem"' "$config" ||
   ! grep -Fxq 'http_listen: "127.0.0.1:8080"' "$config"; then
    echo "待签发证书与当前 Mailshow 配置不一致，请检查 $config。" >&2
    exit 1
fi

# Require successful answers for both families. A timeout or SERVFAIL for AAAA
# must not be mistaken for absence of a competing IPv6 address.
answers() {
    response=$(dig +time=5 +tries=1 +noall +comments +answer "$host." "$1") || return 1
    printf '%s\n' "$response" | grep -q 'status: NOERROR,' || return 1
    printf '%s\n' "$response" | awk '!/^;/ && NF { print $4, $5 }'
}
ipv4=$(answers A) && ipv6=$(answers AAAA) && [ "$ipv4" = "A $expected_ip" ] && [ -z "$ipv6" ] || {
    echo "正在等待 $host 的 A 记录指向 $expected_ip（IPv4 单地址，无 AAAA）。"
    exit 0
}

# After a CA/network failure, keep checking DNS, but space out CA attempts.
stamp=$pending.last-attempt
if [ ! -s "/etc/letsencrypt/live/mailshow-$host/fullchain.pem" ]; then
    now=$(date +%s)
    if [ -e "$stamp" ] && [ "$((now - $(stat -c %Y "$stamp")))" -lt 21600 ]; then
        echo "距上次申请不足六小时，稍后重试。"
        exit 0
    fi
    touch "$stamp"
fi
sh /usr/local/lib/mailshow/public-tls.sh "$host" "admin@$domain"
systemctl restart mailshow
curl --noproxy '*' --retry 5 --retry-connrefused --retry-delay 1 --max-time 5 -fsS \
    --resolve "$host:443:127.0.0.1" "https://$host/api/health" | grep -q '"ok":true'
systemctl disable --now mailshow-public-tls.timer
rm -f "$pending" "$stamp"
echo "已启用 $host 的公网 HTTPS 和 SMTP 证书。"
