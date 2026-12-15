# dbping —— 数据库连接测试工具

一个用 Go 写的命令行小工具，用来测试 **MySQL、PostgreSQL、ClickHouse、Redis** 能不能连通。

交互式运行，依次选择数据库类型、输入地址、端口、用户名、密码即可；也可以用命令行参数非交互运行，方便脚本调用。编译后是单个静态二进制文件，不依赖任何运行时，拷到无桌面的 Linux 服务器上就能直接跑，特别适合在内网/专网环境里排查「到底是网络不通，还是账号密码不对」。

## 功能特点

- 支持 MySQL / MariaDB、PostgreSQL、ClickHouse（原生协议与 HTTP 协议）、Redis（含 ACL 用户名与 DB 编号）
- **两阶段测试**，失败能定位卡在哪一层：
  1. 网络连通性（DNS 解析 + TCP 连接）
  2. 数据库认证与 Ping（用真实驱动登录，成功时显示服务器版本）
- 每种失败都附排查提示：连接超时提示查防火墙/白名单、认证失败提示 MySQL 账号 Host 限制等
- 密码隐藏输入，不接受明文参数，避免留在 shell 历史和进程列表里；脚本可用环境变量传密码
- 支持 TLS（含跳过证书校验，适配自签名证书）
- **连接成功后可查看数据库列表和数据表**（表名、类型/引擎、行数估算、大小），并可进一步**查看表结构**（字段、类型、是否可空、主键/索引、默认值、备注）；Redis 显示键空间概况、示例键和键详情
- 测完可连续再测下一个连接，上一轮输入自动作为默认值
- 退出码明确（0 成功 / 1 连接失败 / 2 参数错误），方便脚本判断
- 纯 Go 实现、`CGO_ENABLED=0` 静态链接，交叉编译到各平台都是单文件

## 快速开始

从源码构建（需要 Go 1.26 或更高版本，见下方「构建」）：

```bash
git clone https://github.com/onlytl/dbping.git
cd dbping
go build -o dbping .
./dbping
```

Windows 下把 `./dbping` 换成 `.\dbping.exe`。

## 使用方法

### 交互式（推荐）

直接运行，按提示逐项输入。方括号里是默认值，直接回车就用默认值；密码输入不回显：

```text
$ ./dbping
dbping 0.3.0 —— 数据库连接测试
请选择数据库类型：
  1) MySQL
  2) PostgreSQL
  3) ClickHouse
  4) Redis
请输入序号或名称 [1]: 1
主机地址（IP 或域名） [127.0.0.1]: 192.168.1.10
端口 [3306]:
用户名 [root]: appuser
密码（输入不回显，无密码直接回车）:
数据库名（可空，留空只测能否登录服务器）: mydb
是否启用 TLS？ [y/N]:

测试 MySQL 连接 192.168.1.10:3306（用户 appuser，数据库 mydb）
[1/2] 网络连通性（DNS + TCP）... ✓ 通（IP 192.168.1.10，2ms）
[2/2] 数据库认证与 Ping ... ✓ 成功（15ms）
      服务器版本：8.0.36
结果：✓ 连接成功（总耗时 17ms）

查看数据库列表和数据表？ [Y/n]: y

数据库列表（共 5 个）：
  1) information_schema（系统）
  2) mydb（当前）
  3) mysql（系统）
  4) performance_schema（系统）
  5) sys（系统）
输入序号或库名查看其数据表（输入 - 跳过） [mydb]:

数据库 mydb 的数据表（共 3 张）：
  表名        类型/引擎    行数(估算)    大小
  orders      BASE TABLE   98,765        24.5 MB
  products    BASE TABLE   1,024         512.0 KB
  users       BASE TABLE   12,345        2.3 MB

输入序号或表名查看表结构（输入 - 结束） [-]: users

表 mydb.users 的结构（共 4 列）：
  字段        类型             可空  键     默认值              备注
  id          bigint unsigned  否    主键   -                   auto_increment；主键
  name        varchar(64)      是    索引   -                   姓名
  email       varchar(128)     否    唯一   -                   -
  created_at  datetime         否    -      CURRENT_TIMESTAMP   -

输入序号或表名查看表结构（输入 - 结束） [-]: -

再测一个连接？ [y/N]:
```

各类型的提问略有不同：

- **ClickHouse** 会先问协议：`native`（原生协议，默认端口 9000）或 `http`（默认端口 8123），注意别选错，选错通常会超时或被对方断开。
- **Redis** 的用户名是 Redis 6+ 的 ACL 用户，没有就直接回车；之后问 DB 编号（默认 0），不问数据库名。
- **MySQL** 数据库名可留空，留空只测能否登录服务器本身。
- 选了 TLS 后还会问是否跳过证书校验（自签名证书时选是）。

测完选择「再测一个」时，上一轮的主机、端口、用户名等会作为默认值（密码不保留），方便连续测试源库和目标库。

### 查看数据库和数据表

连接成功后，交互模式会询问是否查看数据库列表和数据表（默认是）：先列出所有数据库（标出当前库和系统库），输入序号或库名即可查看该库的数据表，包括表名、类型/引擎、行数估算和大小；输入 `-` 跳过。

- **MySQL**：查 `information_schema`，行数和大小是估算值；账号只能看到自己有权限的库和表。
- **PostgreSQL**：列出所有数据库，查看某库时会连到那个库，列出各 schema 下的表/视图（显示为 `schema.表名`，不含系统 schema）。
- **ClickHouse**：查 `system.databases` / `system.tables`，类型列显示引擎（如 MergeTree）。
- **Redis**：没有数据表的概念，改为显示键空间概况（每个 DB 有多少键、多少设了过期时间）和当前 DB 的示例键（最多 20 个，带类型，用 `SCAN` 采样，不阻塞服务端）。`INFO` 被禁用时会自动降级为只显示当前 DB。

数据表默认最多显示 100 张，超过会提示总数；可用 `--list-limit` 调整（1-10000）。

参数模式加 `--list` 即可在连接成功后自动列出数据库列表和当前库（`--database` 指定）的数据表：

```bash
./dbping --type mysql --host 192.168.1.10 --user root --database mydb --list
./dbping --type clickhouse --host 10.0.0.6 --database analytics --list --list-limit 500
./dbping --type redis --host 10.0.0.7 --list
```

未指定 `--database` 时（MySQL）只列数据库列表。查看失败（例如账号没有查看元数据的权限）时，参数模式退出码为 1；交互模式会提示原因但不影响连接测试结果。

### 查看表结构

列出数据表后，交互模式会继续询问选哪张表看结构（输入序号或表名，可连续看多张，输入 `-` 结束），显示字段名、类型、是否可空、主键/唯一/索引、默认值和备注（自增、注释等）：

- **MySQL**：查 `information_schema.COLUMNS`，主键/唯一/索引来自 `COLUMN_KEY`。
- **PostgreSQL**：查系统目录，主键有标注；表名可带 schema（如 `tenant.orders`），不带默认 `public`。
- **ClickHouse**：查 `system.columns`，标注主键/排序键，默认值显示 `DEFAULT`/`MATERIALIZED` 等表达式，`Nullable(...)` 类型显示为可空。
- **Redis**：对应查看键详情——类型、TTL、编码、占用内存、长度和内容示例（最多 10 条、长值截断；hash/list/set/zset/stream 都支持）。注意内容示例会把真实数据打到终端，敏感键慎用。

参数模式用 `--describe`（别名 `--table`）直接看指定表，可与 `--list` 组合（先列库表，再看结构）：

```bash
./dbping --type mysql --host 192.168.1.10 --user root --describe mydb.users
./dbping --type pgsql --host 10.0.0.5 --database appdb --describe tenant.orders
./dbping --type clickhouse --host 10.0.0.6 --describe analytics.events
./dbping --type redis --host 10.0.0.7 --describe 'session:abc'
```

### 参数模式（脚本调用）

```bash
# MySQL
./dbping --type mysql --host 192.168.1.10 --port 3306 --user root --database mydb

# PostgreSQL（端口、用户名、库名都有默认值，可省略）
./dbping --type pgsql --host 10.0.0.5

# ClickHouse 原生协议（默认 9000）
./dbping --type clickhouse --host 10.0.0.6

# ClickHouse HTTP 协议（默认 8123）
./dbping --type clickhouse --host 10.0.0.6 --ch-protocol http

# Redis，指定 DB 编号
./dbping --type redis --host 10.0.0.7 --redis-db 0

# 启用 TLS 并跳过证书校验（自签名证书）
./dbping --type pgsql --host 10.0.0.5 --tls-skip-verify
```

**密码怎么传**（不接受 `--password` 明文参数，避免留在 shell 历史和进程列表里）：

- 在终端里运行参数模式时，会隐藏输入询问密码；
- 脚本里用环境变量：

  ```bash
  DBPING_PASSWORD='你的密码' ./dbping --type redis --host 10.0.0.7
  ```

  也可以用 `--password-env 变量名` 指定其他环境变量名；
- 无密码连接加 `--no-password`，就不会询问。

**退出码**：`0` 连接成功，`1` 连接失败，`2` 参数错误。脚本里可以这样用：

```bash
if ./dbping --type mysql --host 192.168.1.10 --user appuser; then
  echo "数据库可达"
else
  echo "数据库不可达" >&2
fi
```

### 全部参数

运行 `./dbping --help` 查看。常用参数：

| 参数 | 说明 | 默认值 |
|---|---|---|
| `--type` / `-t` | 数据库类型：`mysql` \| `pgsql` \| `clickhouse` \| `redis`（也认 `postgres`、`ch` 等别名） | 无（交互模式里选） |
| `--host` | 主机地址，IP 或域名（不要带协议头和端口） | 无（交互模式里填） |
| `--port` | 端口 | 按类型：3306 / 5432 / 9000 或 8123 / 6379 |
| `--user` / `-u` | 用户名（Redis 为 ACL 用户，可空） | root / postgres / default / 空 |
| `--database` / `-d` | 数据库名（Redis 不用；MySQL 可空） | 空 / postgres / default / — |
| `--redis-db` | Redis 的 DB 编号 | 0 |
| `--ch-protocol` | ClickHouse 协议：`native` \| `http` | native |
| `--tls` | 启用 TLS 并校验服务器证书 | 关 |
| `--tls-skip-verify` | 启用 TLS 且不校验服务器证书（自签名证书） | 关 |
| `--timeout` | 每个阶段（网络、协议）的超时秒数 | 5 |
| `--no-tcp-check` | 跳过 DNS+TCP 预检，直接测协议 | 关 |
| `--list` / `--list-tables` | 连接成功后查看数据库列表和当前库的数据表（Redis 为键空间） | 关 |
| `--list-limit` | 查看数据表时最多显示多少张 | 100 |
| `--describe` / `--table` | 连接成功后查看指定表结构（可用 `库名.表名`；Redis 填键名） | 无 |
| `--password-env` | 从指定环境变量读取密码 | 读 `DBPING_PASSWORD` |
| `--no-password` | 不询问密码（无密码连接） | 关 |
| `--interactive` / `-i` | 强制进入交互式向导 | 关 |
| `--version` / `-v` | 显示版本号 | — |

### 它到底测了什么

1. **网络连通性**：DNS 解析（主机填 IP 时跳过）+ TCP 连接到 `主机:端口`。这一步失败，说明还没到数据库：多半是路由不通、防火墙或白名单没放行、服务没监听该端口。
2. **数据库认证与 Ping**：用对应数据库的官方/主流驱动真正登录并 Ping：
   - MySQL / PostgreSQL / ClickHouse：Ping 后查询服务器版本（`SELECT VERSION()` / `SELECT version()`）；
   - Redis：发 `PING`，再用 `INFO server` 读版本（INFO 被禁用也不算失败，会给出提示）。

   这一步失败而第一步成功，说明网络是通的，问题在账号、密码、库名、协议或 TLS 设置上。

注意：第一步会先建立一次裸 TCP 连接再断开，然后第二步再正式连接。极少数对连接频率敏感的服务端（fail2ban 类策略）可能会因此误判，这种情况加 `--no-tcp-check` 跳过预检。

### 常见问题

| 现象 | 多半是什么问题 |
|---|---|
| `connection refused`（拒绝连接） | 服务没启动、没监听这个端口，或端口填错。注意 ClickHouse 原生 9000、HTTP 8123 别混 |
| 连接超时（第一步） | 网络不通或防火墙/白名单没放行这台机器到目标 IP:端口，先确认白名单和路由 |
| `Access denied` / `password authentication failed` / `WRONGPASS` | 用户名或密码不对；MySQL 还要注意账号来源 Host 限制（`user@'%'` 与 `user@'具体IP'` 是不同账号）；Redis 6+ 的 ACL 用户名要填对 |
| `Unknown database` / 数据库不存在 | 库名拼写错误；MySQL 可把库名留空先测能否登录 |
| 连接被直接断开 / `invalid connection` | 端口上不是这种数据库（类型或端口选错），或对方要求 TLS / 有协议层 IP 白名单 |
| TLS 证书校验失败 | 目标是自签名证书，改用跳过校验再测；或目标端口根本没开 TLS，关掉 TLS 选项 |
| 只有 insert 权限的账号能测吗 | 能。MySQL 的版本查询不需要表权限，能登录就能测通 |
| 连接成功但看不到数据表 | 账号可能没有查看表结构的权限（元数据只显示有权限的库表），或库本身是空的；换有权限的账号再看 |

## 构建

### 环境要求

- Go **1.26 或更高版本**（所用驱动的最低要求）。查看版本：`go version`
- 无其他依赖，纯 Go 实现，不需要 C 编译器

### 本机构建与测试

```bash
git clone https://github.com/onlytl/dbping.git
cd dbping

go build -o dbping .   # Windows 下产物加 .exe：go build -o dbping.exe .
go test ./...          # 运行测试
go vet ./...           # 静态检查
```

也可以用 Makefile（Linux/macOS）：

```bash
make build   # 构建当前平台到 ./dbping
make test    # 运行测试
make dist    # 交叉编译全部平台到 dist/
```

### 交叉编译到不同平台

Go 自带交叉编译，在任何一台机器上都能编出其他平台的二进制。关键是设置 `GOOS`（目标系统）和 `GOARCH`（目标架构），并用 `CGO_ENABLED=0` 保证静态链接、拷到目标机器直接能跑：

```bash
# Linux x86_64（最常见的服务器）
GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/dbping-linux-amd64 .

# Linux ARM64（鲲鹏、飞腾、树莓派等）
GOOS=linux   GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/dbping-linux-arm64 .

# Windows x86_64
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/dbping-windows-amd64.exe .

# Windows ARM64
GOOS=windows GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/dbping-windows-arm64.exe .

# macOS Apple Silicon（M 系列）
GOOS=darwin  GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/dbping-darwin-arm64 .

# macOS Intel
GOOS=darwin  GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/dbping-darwin-amd64 .
```

参数说明：`-trimpath` 去掉产物里的本地路径信息；`-ldflags="-s -w"` 去掉符号表和调试信息，减小体积（约 17MB，主要是 ClickHouse 驱动）。

目标机器是什么架构，在目标机器上执行 `uname -m` 查看：`x86_64` 对应 `amd64`，`aarch64` 对应 `arm64`。

### 一键构建全部平台

仓库自带脚本，一次产出上面全部 6 个平台的二进制到 `dist/`，并生成 `SHA256SUMS.txt` 校验和：

```bash
# Linux / macOS
bash build.sh
```

```powershell
# Windows PowerShell
.\build.ps1
```

手动交叉编译单个平台时，在 PowerShell 里这样写（环境变量语法不同）：

```powershell
$env:GOOS="linux"; $env:GOARCH="amd64"; $env:CGO_ENABLED="0"
go build -trimpath -ldflags="-s -w" -o dist/dbping-linux-amd64 .
```

### 部署到目标服务器

把对应平台的二进制拷过去即可，没有其他文件依赖：

```bash
scp dist/dbping-linux-amd64 user@服务器:/tmp/dbping
ssh user@服务器 'chmod +x /tmp/dbping && /tmp/dbping'
```

## 项目结构

```
.
├── main.go        # 入口、参数解析、两阶段连接测试、四种数据库的驱动调用
├── prompt.go      # 交互式向导（提问、隐藏输入密码、输入校验）
├── list.go        # 查看数据库列表/数据表、Redis 键空间
├── describe.go    # 查看表结构（字段/类型/主键）、Redis 键详情
├── main_test.go   # 单元测试（类型解析、默认值、提示逻辑、Redis 认证、向导流程）
├── list_test.go   # 列表功能测试（SQL 模拟、Redis 键空间、格式化）
├── describe_test.go # 表结构测试（SQL 模拟、Redis 键详情）
├── build.sh       # Linux/macOS 一键交叉编译全部平台
├── build.ps1      # Windows PowerShell 一键交叉编译全部平台
├── Makefile       # make build / test / dist
├── go.mod / go.sum
└── README.md
```

## 使用的驱动

- MySQL：[go-sql-driver/mysql](https://github.com/go-sql-driver/mysql)
- PostgreSQL：[jackc/pgx](https://github.com/jackc/pgx)
- ClickHouse：[ClickHouse/clickhouse-go](https://github.com/ClickHouse/clickhouse-go)
- Redis：[redis/go-redis](https://github.com/redis/go-redis)

Redis 连接使用 RESP2 协议，兼容旧版 Redis 和各类代理。

## 许可证

[MIT](LICENSE)
