#!/bin/sh
set -eu

if [ "$(id -u)" -ne 0 ]; then
  echo "请用 root 执行：sudo sh deploy/install.sh"
  exit 1
fi

ROOT="$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)"
install -d -m 0755 /etc/mailshow /opt/mailshow/web
if ! id mailshow >/dev/null 2>&1; then
  useradd --system --create-home --home-dir /var/lib/mailshow --shell /usr/sbin/nologin mailshow
fi
install -d -m 0750 -o mailshow -g mailshow /var/lib/mailshow

if [ -x "$ROOT/bin/mailshow" ]; then
  install -m 0755 "$ROOT/bin/mailshow" /usr/local/bin/mailshow
fi
if [ -d "$ROOT/web/dist" ]; then
  rm -rf /opt/mailshow/web/dist
  cp -a "$ROOT/web/dist" /opt/mailshow/web/dist
fi
if [ ! -f /etc/mailshow/config.yaml ]; then
  install -m 0640 -o root -g mailshow "$ROOT/deploy/config.example.yaml" /etc/mailshow/config.yaml
  echo "已生成 /etc/mailshow/config.yaml，请先改域名、管理员邮箱和证书路径。"
fi
install -m 0644 "$ROOT/deploy/mailshow.service" /etc/systemd/system/mailshow.service
systemctl daemon-reload
echo "编辑配置后执行：systemctl enable --now mailshow"
echo "首次管理员密码在：journalctl -u mailshow -n 50"
