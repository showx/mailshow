# Mailshow

Mailshow 是一个跑在 Linux 上的自建邮局。它接收你自己域名的邮件，也能把信送出去。网页用 Vue，接口和 SMTP 用 Go，账号与信件先存在 SQLite。

适合个人域名和小团队。它不是大型邮件集群，也没有 IMAP。收信和发信都在这套网页里完成，邮件客户端可以通过提交端口发信。

## 能做什么

- 按域名接收 SMTP 邮件，只收下本站域名，拒绝开放中继
- 网页里读信、回复、转发、带附件、写草稿、搜索，也可以批量处理、拒收发件人、写签名和分拣规则
- 管理员从单独的控制台登录，维护域名、邮箱、管理员账号、别名和发送队列。普通邮箱进不了后台
- 本域收件人直接投进邮箱；外域收件人进入队列，再直连对方 MX，或交给中继
- 对方永久拒收时停止重试并给发件人退信；临时失败最多再试 8 次
- 可选 DKIM 签名，并给出 MX、SPF、DMARC 的记录建议

## 目录

```text
cmd/mailshow          程序入口
internal/smtpd        收信端口和提交端口
internal/deliver      本地投递、队列和外发
internal/store        SQLite
web                   Vue 网页
deploy                systemd、Caddy、安装脚本
```

数据目录里有三样东西：`mailshow.db`、`raw/` 里的原始邮件、`jwt.secret`。备份时停掉服务，把整个数据目录拷走。

## 本地开发

需要 Go 1.21 和 Node.js 20 以上。

```powershell
copy config.example.yaml config.yaml
cd web
npm install
npm run build
cd ..
go run ./cmd/mailshow -config config.yaml
```

浏览器打开 `http://127.0.0.1:8080`。`admin_password` 留空时，第一次启动会在终端打印管理员密码，只打印一次。

前端单独调试时，另开一个终端：

```powershell
cd web
npm run dev
```

Vite 在 `http://127.0.0.1:5173`，并把 `/api` 转到 `8080`。

开发配置默认监听 `127.0.0.1:2525` 和 `127.0.0.1:1587`，避免占用系统的 25 和 587。

## Linux 部署

在项目目录构建：

```sh
make build
sudo sh deploy/install.sh
```

然后编辑 `/etc/mailshow/config.yaml`：

- `hostname` 改成真实邮件主机名，例如 `mail.example.com`
- `admin_email` 改成你的域名
- `smtp_listen` 使用 `:25`，`submission_listen` 使用 `:587`
- 配好证书后把 `allow_insecure_auth` 设为 `false`

```sh
sudo systemctl enable --now mailshow
sudo journalctl -u mailshow -n 50
```

网页不要直接暴露。用 Caddy 或 Nginx 反代 `127.0.0.1:8080`，示例在 `deploy/Caddyfile`。SMTP 仍由 Mailshow 自己做 STARTTLS，证书路径填 `tls_cert` 和 `tls_key`。

非 root 用户要听 25 和 587，单元文件里已经加了 `CAP_NET_BIND_SERVICE`。

也可以用 Docker：

```sh
docker compose up -d --build
```

容器里的网页目录是 `/opt/mailshow/web/dist`，数据目录挂到 `/var/lib/mailshow`。配置请按 `deploy/config.example.yaml` 来写。

## DNS

假设域名是 `example.com`，服务器主机名是 `mail.example.com`。

| 类型 | 主机名 | 值 |
| --- | --- | --- |
| A / AAAA | `mail.example.com` | 服务器公网地址 |
| MX | `example.com` | `10 mail.example.com` |
| TXT | `example.com` | `v=spf1 mx a:mail.example.com ~all` |
| TXT | `_dmarc.example.com` | `v=DMARC1; p=none; rua=mailto:postmaster@example.com` |

管理后台的域名页会按当前配置生成这些记录。PTR 反向解析要在机房或云厂商控制台把服务器 IP 指回 `mail.example.com`，否则很多服务商会把信丢进垃圾箱。

防火墙放行 TCP 25 和 587。443 只在你把网页放到反向代理上时需要。

很多云服务器默认禁止主动连接外网 25 端口。这时外发要填写 `relay_host`，例如服务商给的 `smtp.example.net:587`。收信不受这个限制，别人仍可连你的 25 端口。

## DKIM

```sh
mkdir -p secrets
openssl genrsa -out secrets/example.com.pem 2048
chmod 600 secrets/example.com.pem
mailshow dkim-dns -key secrets/example.com.pem -domain example.com -selector mail
```

把打印出来的 TXT 加到 DNS，并在配置里写上：

```yaml
dkim_selector: mail
dkim_keys:
  example.com: "./secrets/example.com.pem"
```

只有从网页或提交端口发出、而且发件域配了密钥的信才会签名。别人投进来的信不会用你的密钥重签。

## 端口

| 端口 | 作用 |
| --- | --- |
| 25 | 接收其他服务器投来的信。不提供认证，也不能借此转发外域 |
| 587 | 邮件客户端提交。必须先登录，发件人必须是本站邮箱 |
| 8080 | 网页和 API，建议只监听本机，由反向代理提供 HTTPS |

网页发信直接走程序内部，不需要再连一次 587。Outlook、Thunderbird 这类客户端把 SMTP 设为 `mail.example.com:587`、STARTTLS、账号就是完整邮箱。

## 安全边界

- 25 端口只接本站域名。别名可以转发到外域，但这是你自己配置的转发，不是开放中继。
- 普通用户只能用自己的地址发信。管理员可以代发本站任意邮箱。
- 密码用 bcrypt。修改密码后，旧登录凭证失效。
- 网页展示的 HTML 会去掉脚本，并放在禁止执行脚本的框架里。原始邮件仍可下载。
- 登录接口对同一地址有频率限制。

对方服务器用 5xx 永久拒绝时，队列会马上停下来，并向本站发件人投一封退信。网络故障和 4xx 临时失败仍按 1 分钟到 24 小时的间隔重试，最多 8 次，之后同样退信。管理页可以提前重试，或把失败的信从队列里去掉。

每个邮箱默认每小时最多向外域发送 100 个收件人，次数写在 `outbound_per_hour`，填 0 则不限制。外来邮件会核对 SPF 和 DKIM，结果写在信的开头。SPF 硬失败，或带着无效 DKIM 签名的信，会先进入垃圾邮件；没有 SPF 记录、软失败或没有签名的信仍进收件箱。用户可以拒收某个地址，也可以按发件人、主题写分拣规则，把误判捞回收件箱。有人在 25 端口冒充本域发件人时会被拒绝；信头写成本域地址、但不是从提交端口进来的，会进垃圾邮件。

别名默认仍可转到外域。不需要对外转发时，把 `allow_external_forward` 设为 `false`。

它还没有病毒扫描，也没有 IMAP/POP3。SQLite 适合单机；不要把同一个数据目录同时挂给两个进程。

## 测试

```sh
go test ./...
```

测试会在临时目录里走一遍登录、别名收信、拒绝中继，以及通过本地中继把信送出去。

## 许可

MIT，见 [LICENSE](LICENSE)。
