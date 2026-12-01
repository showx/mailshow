# Mailshow

Mailshow 是面向个人域名和小团队的自托管邮件服务器。一个 Go 服务提供 SMTP 收发、网页邮箱和管理 API，Vue 提供操作界面，SQLite 和本地文件保存账号与邮件。服务按单机部署设计，每个数据目录供一个实例使用。

成员可以用自己的账号处理多个业务邮箱，以相应的部门地址回复客户。阅读和整理邮件通过网页完成，桌面或移动邮件客户端可通过 SMTP 提交发信。当前未提供 IMAP、POP3 或附件病毒扫描。

[公网安装](#公网安装) · [DNS 与收发验证](#dns-与收发验证) · [Docker 部署](#docker-部署) · [团队邮箱](#团队邮箱) · [配置与投递](#配置与投递) · [日常维护](#日常维护) · [本地开发](#本地开发)

## 功能概览

| 使用场景 | 支持的操作 |
| --- | --- |
| 网页收发 | 撰写、回复全部、转发、添加附件、下载原始邮件（`.eml`）。停止输入 5 秒后自动保存草稿，支持搜索、星标和批量整理。 |
| 团队协作 | 按员工授予业务邮箱访问权，按邮箱设置发件别名。草稿和已发送邮件归属当前业务邮箱，代发记录可追溯到登录账号。 |
| 邮局管理 | 管理多个域名、邮箱配额、管理员和转发别名，查看各域名的 DNS 配置建议，检查外发队列并手动重试。 |
| 邮件投递 | 本域收件人直接投递，外域收件人按地址进入队列。支持直连对方 MX、使用 SMTP 中继，以及按发件域配置 DKIM 签名。 |

## 公网安装

以下步骤适用于运行 systemd 的 Debian 或 Ubuntu 公网服务器。示例使用邮箱域名 `example.com` 和邮件主机名 `mail.example.com`，执行时请替换为自己的域名。

### 1. 准备域名与网络

将 `mail.example.com` 的 A 记录指向服务器公网 IPv4，使用「仅 DNS」解析。服务器有可达的公网 IPv6 时再添加 AAAA。若正在迁移已有邮局，此时可以保留原 MX，待新服务器上的邮箱和别名就绪后再切换。

| 入站 TCP 端口 | 用途 |
| --- | --- |
| 25 | Mailshow 接收其他邮件服务器的投递。 |
| 80、443 | Nginx 通过 80 完成证书申请与续期，通过 443 提供 HTTPS 网页和 API。 |
| 587 | 邮件客户端通过 STARTTLS 加密连接，再使用邮箱账号提交邮件。 |

在云安全组和系统防火墙放行上述端口。内置网页服务监听 `127.0.0.1:8080`，由 Nginx 转发。直连外域 MX 还需要**出站 TCP 25**，若服务商限制出站连接，可配置 [SMTP 中继](#smtp-中继)。

### 2. 安装服务

用 `uname -m` 确认架构。`x86_64` 对应 `mailshow-linux-amd64.tar.gz`，`aarch64` 对应 `mailshow-linux-arm64.tar.gz`。发布包包含可执行文件和构建好的网页，服务器无需安装 Go 或 Node.js。也可以[从源码生成发布包](#构建发布包)。

将对应压缩包上传至服务器，在压缩包所在目录执行（以下以 amd64 为例）：

```sh
tar -xzf mailshow-linux-amd64.tar.gz
sudo sh mailshow/deploy/install.sh example.com
```

默认主机名为 `mail.example.com`。使用其他主机名时，将其作为安装脚本的第二个参数传入。安装脚本配置 systemd 服务、Nginx 站点和首个域名的 DKIM 密钥，使用 `admin@example.com` 向 Let's Encrypt 申请证书并接受服务条款。Certbot 续期后，网页和 SMTP 服务会加载新证书。

### 3. 登录并创建邮箱

管理后台入口为 `https://mail.example.com/admin/login`，网页邮箱入口为 `https://mail.example.com/`。首次安装会创建 `admin@example.com`，在服务器上读取初始密码：

```sh
sudo cat /var/lib/mailshow/initial-admin-password
```

使用完整邮箱地址登录，在邮箱设置中修改密码，随后可删除初始密码文件。在管理后台的「邮箱」页创建收件账号，再按下一节发布 DNS 记录。

## DNS 与收发验证

在管理后台打开「域名」，点击目标域名旁的「解析记录」。下表使用完整记录名。若 DNS 控制台会自动补全域名，根域填写 `@`，其他名称仅填写相对部分，例如 `mail._domainkey`。

| 类型 | 记录名 | 示例值或来源 |
| --- | --- | --- |
| A / AAAA | `mail.example.com` | 可达的公网 IPv4 / IPv6 地址 |
| MX | `example.com` | 优先级 `10`，目标 `mail.example.com` |
| TXT（SPF） | `example.com` | `v=spf1 mx a:mail.example.com ~all`。使用中继时，将服务商要求的授权项合并到同一条 SPF 记录。 |
| TXT（DKIM） | `mail._domainkey.example.com` | 复制安装脚本或管理后台给出的完整公钥记录。`mail` 为默认选择器。 |
| TXT（DMARC） | `_dmarc.example.com` | `v=DMARC1; p=none; rua=mailto:postmaster@example.com`。采用此示例时，创建可接收报告的 `postmaster` 邮箱或别名。 |

直连外域 MX 发信时，在服务器提供商处将发信 IP 的 PTR（反向解析）设为 `mail.example.com`，并确认该主机名能正向解析回相应 IP。

**验证收发**：用外部邮箱发一封信到刚创建的地址，在 Mailshow 网页中打开并回复。到外部邮箱确认收到回复，查看邮件原文中收件方给出的 SPF、DKIM 验证结果。若回复未到，在管理后台的「发送队列」查看对应收件人的状态和最近错误。

## Docker 部署

在装有 Docker 和 Compose v2 的 Linux 主机上，从源码目录执行：

```sh
sh docker/up.sh example.com
docker compose exec mailshow cat /var/lib/mailshow/initial-admin-password
```

首次运行会在项目根目录生成 `config.yaml`。已有配置会直接复用，需确认容器内 `http_listen` 为 `:8080`、`data_dir` 为 `/var/lib/mailshow`、`web_dir` 为 `/opt/mailshow/web/dist`，SMTP 监听地址分别为 `:25` 和 `:587`。宿主机管理入口为 `http://127.0.0.1:8080/admin/login`。

公网访问时，将 HTTPS 反向代理指向 `127.0.0.1:8080`。将 SMTP 证书链和私钥放入宿主机的 `./secrets/`，在 `config.yaml` 中填写容器内路径：

```yaml
tls_cert: "/etc/mailshow/secrets/fullchain.pem"
tls_key: "/etc/mailshow/secrets/privkey.pem"
allow_insecure_auth: false
```

更新配置或证书后，执行 `docker compose up -d --force-recreate mailshow` 以重新挂载配置并加载证书。邮件和账号保存在宿主机 `./data/`。Docker 部署的证书续期与域名 DKIM 密钥由部署者管理。

## 团队邮箱

以员工需要处理销售和客服邮件、销售邮箱对外使用 `orders@example.com` 为例：

1. 在管理后台的「邮箱」页创建员工登录邮箱，以及 `sales@example.com` 和 `support@example.com` 两个业务邮箱。
2. 在**员工账号**一行打开「授权与发件别名」，勾选销售、客服邮箱，点击「保存邮箱授权」。这一步决定员工能打开哪些邮箱。
3. 在**销售邮箱**一行打开同一面板，绑定发件别名 `orders@example.com`。对于已有转发别名，只有直接指向一个启用的本站邮箱时，才可以在面板中「开启发件」。
4. 员工登录网页，从左侧「当前邮箱」切换到销售邮箱。发往 `orders@example.com` 的邮件进入销售邮箱。回复时若原信的收件人或抄送中含有已授权别名，系统会优先选用该地址。

交接时，管理员可撤销原员工的授权，再授权给接手人。历史邮件、草稿和已发送副本保存在业务邮箱，已发送邮件详情会显示代发员工的登录地址。邮箱委托只适用于网页邮箱，密码和管理权限仍属于登录账号。登录接口按来源 IP 限流，密码使用 bcrypt 散列保存。修改密码后，此前签发的登录凭证随即失效。

## 配置与投递

完整字段见[本地开发配置](config.example.yaml)和 [Linux 部署配置](deploy/config.example.yaml)。相对路径以配置文件所在目录为基准。

| 配置项 | 作用 |
| --- | --- |
| `max_message_bytes` | 单封邮件大小上限，默认 `26214400` 字节（25 MiB），包含邮件头及编码后的附件。网页草稿正文另有 1,000,000 字节上限。 |
| `outbound_per_hour` | 每个邮箱每小时允许外发的外域收件人数，默认 `100`，设为 `0` 取消限制。别名发信计入所属主邮箱。 |
| `allow_external_forward` | 默认允许别名转发到外域。设为 `false` 可将转发目标限制为本站邮箱。 |
| `admin_email`、`admin_password` | 初始化首个管理员。已有邮箱的实例通过网页管理账号和密码。 |
| `trust_loopback_proxy` | 默认关闭。仅当本机反向代理会覆写 `X-Real-IP` 时启用，让登录限流使用真实客户端 IP。 |

### 收信与提交

25 端口只接受发往本站域名的邮件，管理员配置的转发别名可继续向外投递。Mailshow 核验外来邮件的 SPF 和 DKIM，在邮件详情显示结果。SPF 硬失败、已有 DKIM 签名但均未通过验证，或外来邮件冒用本站域名作为信头发件人时，邮件默认进入垃圾邮件。「拒收」名单中的来信默认进入垃圾邮件。用户还可按发件人、收件人或主题设置分拣规则。HTML 正文经过清理后在禁用脚本的独立框架中展示。

邮件客户端的发信服务器填写 `mail.example.com`，端口 `587`，加密方式选 **STARTTLS**，用户名为完整邮箱地址。普通账号可使用自己的地址及已启用的发件别名，管理员还可通过 SMTP 代发本站启用的邮箱。网页发信由应用直接提交。批量发送若有本地地址无法投递，本次提交整体回滚，可在编辑器中修正地址后重发。

### SMTP 中继

默认直接连接收件域的 MX。需要中继时，在配置文件中填写服务商给出的主机、端口和凭据，例如：

```yaml
relay_host: "smtp.example.net"
relay_port: 587
relay_tls: true
relay_user: "中继服务商提供的用户名"
relay_password: "中继服务商提供的密码"
```

若服务商要求 465 端口和隐式 TLS，将 `relay_port` 改为 `465` 并设置 `relay_implicit_tls: true`。修改后重启服务。

### 为其他域名启用 DKIM

公网安装已为首个域名生成密钥。以下以新增域名 `example.org` 为例，在安装服务器上为它生成独立的 RSA 私钥。如果该域名已有密钥，直接执行下一步导出公钥记录。

```sh
sudo openssl genrsa -out /etc/mailshow/dkim/example.org.pem 2048
sudo chown root:mailshow /etc/mailshow/dkim/example.org.pem
sudo chmod 0640 /etc/mailshow/dkim/example.org.pem
```

导出该密钥对应的 DNS 记录：

```sh
sudo mailshow dkim-dns -key /etc/mailshow/dkim/example.org.pem -domain example.org -selector mail
```

将输出的 TXT 记录发布到 DNS，并把新域名追加到现有 `dkim_keys` 映射，保留其他域名的条目：

```yaml
dkim_selector: mail
dkim_keys:
  example.com: "/etc/mailshow/dkim/example.com.pem"
  example.org: "/etc/mailshow/dkim/example.org.pem"
```

重启后，从网页或 SMTP 提交端口发出的邮件会按发件域签名。转入本站的外来邮件保留原有签名。

## 日常维护

### 状态与日志

使用公网安装脚本部署后，可用以下命令检查服务和本地健康接口。`"ok":true` 表示应用能访问数据库。公网收发仍需通过外部邮箱验证。

```sh
sudo systemctl status mailshow nginx
sudo journalctl -u mailshow -n 50
curl -fsS http://127.0.0.1:8080/api/health
```

### 投递失败

「发送队列」按收件人记录结果。对方确认接收邮件正文后记为成功。SMTP 5xx 永久拒绝会终止该收件人的投递，并尝试向本站发件人退信。网络故障或 4xx 临时错误会按 1 分钟到 24 小时的间隔重试，包括首次在内最多尝试 8 次，失败后按同样方式处理退信。队列最多同时投递 4 个收件人，同一收件域最多 2 个。管理员可对待处理或失败的条目执行「重试」或「移除」。成功记录保留在队列中，邮件原件在所有邮箱副本和队列项都无需引用时自动回收。

### 备份与恢复

先运行 `sudo systemctl stop mailshow`，备份整个 `/var/lib/mailshow/` 和 `/etc/mailshow/`，完成后运行 `sudo systemctl start mailshow`。前者包含 SQLite 数据库、`raw/` 邮件原件和自动生成的登录签名密钥，后者包含配置及 TLS、DKIM 密钥。整机迁移还需保留 `/etc/letsencrypt/` 和 Nginx 站点配置。Docker 部署先执行 `docker compose stop mailshow`，备份项目内的 `data/`、`config.yaml`、`secrets/` 后再启动。恢复时应成套还原对应文件及其访问权限。

### 升级

备份后，将新版发布包解压到新目录，从解压后的 `mailshow/` 目录运行 `sudo sh deploy/install.sh`。无参数升级沿用现有配置、邮件数据和 DKIM 密钥。Docker 部署更新源码后重新运行 `sh docker/up.sh`。

### 证书申请失败

核对邮件主机的 A/AAAA 是否指向本机、公网 TCP 80 是否可达，以及 Nginx 是否已有同名站点。修正后重新执行原安装命令。证书续期状态可用 `systemctl list-timers --all '*certbot*'` 查看。

## 本地开发

需要 Go 1.21+、Node.js 20+ 和 npm。从项目根目录开始，首次开发时将 [config.example.yaml](config.example.yaml) 复制为 `config.yaml`，已有配置可直接沿用。

```sh
npm --prefix web ci
npm --prefix web run build
go run ./cmd/mailshow -config config.yaml
```

按开发示例启动后，访问 `http://127.0.0.1:8080`。默认账号为 `admin@example.com`，生成的首次密码位于 `data/initial-admin-password`。SMTP 接收与提交分别监听本机 `2525` 和 `1587`。调试网页时保留后端进程，在另一个终端执行 `npm --prefix web run dev`，访问 `http://localhost:5173`，Vite 会将 `/api` 请求代理到后端。

### 测试

```sh
go test ./...
npm --prefix web test
```

后端测试覆盖邮箱授权、发件身份、事务回滚、外发队列和邮件原件回收。前端测试覆盖草稿自动保存、附件读取与发送顺序、邮箱切换和回复身份选择。

### 构建发布包

在构建机上额外安装 Python 3，从项目根目录执行：

```sh
python deploy/package.py
```

脚本在 `release/` 生成 Linux 的 amd64 和 arm64 压缩包。只需一种架构时可指定参数，例如 `python deploy/package.py arm64`。在具备 Go 和 Node.js 的 Debian 或 Ubuntu 服务器上，也可从源码目录运行 `sudo sh deploy/install.sh example.com` 直接构建并安装。

### 源码导航

| 目录 | 内容 |
| --- | --- |
| [cmd/mailshow](cmd/mailshow/) | 服务启动入口与 DKIM 命令 |
| [internal/smtpd](internal/smtpd/)、[internal/deliver](internal/deliver/) | SMTP 协议处理、本地投递与外发队列 |
| [internal/store](internal/store/)、[internal/api](internal/api/) | SQLite 数据访问与 HTTP API |
| [web](web/) | Vue 网页邮箱与管理后台 |
| [deploy](deploy/)、[docker](docker/) | Linux 安装、证书管理、打包与容器启动脚本 |

## 许可证

本项目采用 [MIT 许可证](LICENSE)。
