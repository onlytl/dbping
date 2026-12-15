// dbping 是一个数据库连接测试工具，支持 MySQL、PostgreSQL、ClickHouse、Redis。
//
// 无参数运行时进入交互式向导，依次提示选择数据库类型并输入地址、端口、
// 用户名、密码等信息，然后分两步测试：先测网络连通性（DNS + TCP），
// 再测数据库协议认证与 Ping。也可以用命令行参数非交互运行，方便脚本调用。
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	chDriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"
	"golang.org/x/term"
)

var version = "0.3.0"

// DBType 是支持的数据库类型。
type DBType string

const (
	TypeMySQL      DBType = "mysql"
	TypePostgres   DBType = "pgsql"
	TypeClickHouse DBType = "clickhouse"
	TypeRedis      DBType = "redis"
)

// Config 是一次连接测试的全部参数。
type Config struct {
	Type          DBType
	Host          string
	Port          int
	User          string
	Password      string
	Database      string // MySQL / PostgreSQL / ClickHouse 使用，可空
	RedisDB       int    // 仅 Redis 使用
	CHProtocol    string // 仅 ClickHouse 使用：native 或 http
	TLS           bool
	TLSSkipVerify bool
	Timeout       time.Duration // 每个阶段（网络、协议）的超时
	NoTCPCheck    bool          // 跳过 DNS+TCP 预检，直接测协议
	ListLimit     int           // 查看数据表时最多显示多少张
}

func (c *Config) addr() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}

// displayName 返回类型的人类可读名称。
func (t DBType) displayName() string {
	switch t {
	case TypeMySQL:
		return "MySQL"
	case TypePostgres:
		return "PostgreSQL"
	case TypeClickHouse:
		return "ClickHouse"
	case TypeRedis:
		return "Redis"
	}
	return string(t)
}

// parseType 把用户输入（序号或名称/别名）解析为 DBType。
func parseType(s string) (DBType, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "mysql", "mariadb":
		return TypeMySQL, true
	case "2", "pgsql", "postgres", "postgresql", "pg":
		return TypePostgres, true
	case "3", "clickhouse", "ch":
		return TypeClickHouse, true
	case "4", "redis":
		return TypeRedis, true
	}
	return "", false
}

// defaultsFor 返回某类型的默认端口、用户名、数据库名。
func defaultsFor(t DBType, chProtocol string) (port int, user, database string) {
	switch t {
	case TypeMySQL:
		return 3306, "root", ""
	case TypePostgres:
		return 5432, "postgres", "postgres"
	case TypeClickHouse:
		if chProtocol == "http" {
			return 8123, "default", "default"
		}
		return 9000, "default", "default"
	case TypeRedis:
		return 6379, "", ""
	}
	return 0, "", ""
}

func main() {
	os.Exit(run(os.Args[1:]))
}

// options 是命令行参数解析结果；visited 记录用户显式传了哪些参数，
// 以便区分「没传，用默认值/交互询问」和「传了空值」。
type options struct {
	cfg           Config
	interactive   bool
	list          bool   // 连接成功后查看数据库/数据表列表
	describe      string // 连接成功后查看指定表结构（Redis 为键名）
	passwordEnv   string
	noPassword    bool
	showVersion   bool
	visited       map[string]bool
	connFlagGiven bool // 是否传了任何连接类参数
}

func run(args []string) int {
	opts, err := parseFlags(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(os.Stderr, "参数错误：", err)
		return 2
	}
	if opts.showVersion {
		fmt.Println("dbping", version)
		return 0
	}

	stdinTTY := term.IsTerminal(int(os.Stdin.Fd()))
	p := &prompter{r: bufio.NewReader(os.Stdin), tty: stdinTTY}

	// 交互模式：显式要求，或在终端里无连接参数直接运行。
	if opts.interactive || (stdinTTY && !opts.connFlagGiven) {
		return runInteractive(p, opts)
	}
	return runOnce(p, opts, stdinTTY)
}

func parseFlags(args []string) (*options, error) {
	fs := flag.NewFlagSet("dbping", flag.ContinueOnError)
	o := &options{visited: map[string]bool{}}
	var typeStr string
	var timeoutSec int

	fs.StringVar(&typeStr, "type", "", "数据库类型：mysql | pgsql | clickhouse | redis")
	fs.StringVar(&typeStr, "t", "", "同 --type")
	fs.StringVar(&o.cfg.Host, "host", "", "主机地址（IP 或域名）")
	fs.IntVar(&o.cfg.Port, "port", 0, "端口（不填用各类型默认值）")
	fs.StringVar(&o.cfg.User, "user", "", "用户名")
	fs.StringVar(&o.cfg.User, "u", "", "同 --user")
	fs.StringVar(&o.cfg.Database, "database", "", "数据库名（Redis 不用）")
	fs.StringVar(&o.cfg.Database, "d", "", "同 --database")
	fs.IntVar(&o.cfg.RedisDB, "redis-db", 0, "Redis 的 DB 编号")
	fs.StringVar(&o.cfg.CHProtocol, "ch-protocol", "native", "ClickHouse 协议：native（9000）| http（8123）")
	fs.BoolVar(&o.cfg.TLS, "tls", false, "启用 TLS")
	fs.BoolVar(&o.cfg.TLSSkipVerify, "tls-skip-verify", false, "启用 TLS 且不校验服务器证书")
	fs.IntVar(&timeoutSec, "timeout", 5, "每阶段超时秒数")
	fs.BoolVar(&o.cfg.NoTCPCheck, "no-tcp-check", false, "跳过 DNS+TCP 预检")
	fs.BoolVar(&o.list, "list", false, "连接成功后查看数据库列表和当前库的数据表")
	fs.BoolVar(&o.list, "list-tables", false, "同 --list")
	fs.IntVar(&o.cfg.ListLimit, "list-limit", 100, "查看数据表时最多显示多少张")
	fs.StringVar(&o.describe, "describe", "", "连接成功后查看指定表结构（可用 库名.表名；Redis 填键名）")
	fs.StringVar(&o.describe, "table", "", "同 --describe")
	fs.StringVar(&o.passwordEnv, "password-env", "", "从指定环境变量读取密码（默认读 DBPING_PASSWORD）")
	fs.BoolVar(&o.noPassword, "no-password", false, "不询问密码（无密码连接）")
	fs.BoolVar(&o.interactive, "interactive", false, "强制进入交互式向导")
	fs.BoolVar(&o.interactive, "i", false, "同 --interactive")
	fs.BoolVar(&o.showVersion, "version", false, "显示版本号")
	fs.BoolVar(&o.showVersion, "v", false, "同 --version")

	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), `dbping %s —— 数据库连接测试工具（MySQL / PostgreSQL / ClickHouse / Redis）

用法：
  dbping                      交互式向导，逐项提示输入
  dbping --type mysql --host 192.168.1.10 --port 3306 --user root
                              参数模式（密码会在终端里隐藏输入）
  dbping --type mysql --host 192.168.1.10 --user root --database mydb --list
                              连接成功后查看数据库列表和 mydb 里的数据表
  dbping --type mysql --host 192.168.1.10 --user root --describe mydb.users
                              连接成功后查看 users 表的字段结构

密码不接受明文参数，避免留在 shell 历史和进程列表里；
可用环境变量传入：DBPING_PASSWORD=xxx dbping --type redis --host 127.0.0.1

退出码：0 连接成功，1 连接失败，2 参数错误。

参数：
`, version)
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("不认识的位置参数：%s", strings.Join(fs.Args(), " "))
	}
	fs.Visit(func(f *flag.Flag) { o.visited[f.Name] = true })

	if typeStr != "" {
		t, ok := parseType(typeStr)
		if !ok {
			return nil, fmt.Errorf("不支持的数据库类型 %q（可选 mysql、pgsql、clickhouse、redis）", typeStr)
		}
		o.cfg.Type = t
	}
	o.cfg.CHProtocol = strings.ToLower(strings.TrimSpace(o.cfg.CHProtocol))
	if o.cfg.CHProtocol != "native" && o.cfg.CHProtocol != "http" {
		return nil, fmt.Errorf("--ch-protocol 只能是 native 或 http")
	}
	if o.cfg.TLSSkipVerify {
		o.cfg.TLS = true
	}
	if timeoutSec <= 0 {
		return nil, fmt.Errorf("--timeout 必须大于 0")
	}
	o.cfg.Timeout = time.Duration(timeoutSec) * time.Second
	if o.cfg.Port < 0 || o.cfg.Port > 65535 {
		return nil, fmt.Errorf("端口不合法：%d", o.cfg.Port)
	}
	if o.cfg.RedisDB < 0 {
		return nil, fmt.Errorf("--redis-db 不能为负数")
	}
	if o.cfg.ListLimit < 1 || o.cfg.ListLimit > 10000 {
		return nil, fmt.Errorf("--list-limit 必须在 1-10000 之间")
	}

	for _, name := range []string{"type", "t", "host", "port", "user", "u", "database", "d", "redis-db", "ch-protocol", "tls", "tls-skip-verify"} {
		if o.visited[name] {
			o.connFlagGiven = true
			break
		}
	}
	return o, nil
}

// passwordFromEnv 按 --password-env 或默认的 DBPING_PASSWORD 读取密码。
func (o *options) passwordFromEnv() (string, bool) {
	name := o.passwordEnv
	if name == "" {
		name = "DBPING_PASSWORD"
	}
	v, ok := os.LookupEnv(name)
	return v, ok
}

// runOnce 是参数模式：补齐默认值后测一次。
func runOnce(p *prompter, o *options, stdinTTY bool) int {
	cfg := o.cfg
	if cfg.Type == "" {
		fmt.Fprintln(os.Stderr, "参数错误：缺少 --type（mysql | pgsql | clickhouse | redis），或直接运行 dbping 进入交互向导")
		return 2
	}
	if strings.TrimSpace(cfg.Host) == "" {
		fmt.Fprintln(os.Stderr, "参数错误：缺少 --host，或直接运行 dbping 进入交互向导")
		return 2
	}
	if err := validateHost(cfg.Host); err != nil {
		fmt.Fprintln(os.Stderr, "参数错误：", err)
		return 2
	}
	defPort, defUser, defDB := defaultsFor(cfg.Type, cfg.CHProtocol)
	if cfg.Port == 0 {
		cfg.Port = defPort
	}
	if !o.visited["user"] && !o.visited["u"] {
		cfg.User = defUser
	}
	if !o.visited["database"] && !o.visited["d"] && cfg.Database == "" {
		cfg.Database = defDB
	}

	if pw, ok := o.passwordFromEnv(); ok {
		cfg.Password = pw
	} else if !o.noPassword && stdinTTY {
		pw, err := p.askPassword(fmt.Sprintf("%s@%s 的密码（输入不回显，无密码直接回车）", displayUser(cfg), cfg.addr()))
		if err != nil {
			fmt.Fprintln(os.Stderr, "读取密码失败：", err)
			return 2
		}
		cfg.Password = pw
	}

	if !checkAndReport(&cfg) {
		return 1
	}
	if o.list {
		if err := listAndReport(&cfg); err != nil {
			fmt.Fprintln(os.Stderr, "查看列表失败：", err)
			return 1
		}
	}
	if o.describe != "" {
		if o.list {
			fmt.Println()
		}
		if err := describeAndReport(&cfg, o.describe); err != nil {
			fmt.Fprintln(os.Stderr, "查看表结构失败：", err)
			return 1
		}
	}
	return 0
}

func displayUser(cfg Config) string {
	if cfg.User == "" {
		return "(无用户名)"
	}
	return cfg.User
}

// runInteractive 是交互向导，可连续测多个连接。
func runInteractive(p *prompter, o *options) int {
	fmt.Printf("dbping %s —— 数据库连接测试\n", version)
	seed := o.cfg // 命令行传的值作为第一轮的默认值
	lastOK := true
	for {
		cfg, err := p.promptConfig(seed)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		lastOK = checkAndReport(cfg)
		if lastOK {
			if err := p.promptList(cfg, o.list, o.describe); err != nil {
				fmt.Println("查看列表失败：", err)
			}
		}

		again, err := p.askYesNo("\n再测一个连接？", false)
		if err != nil || !again {
			break
		}
		fmt.Println()
		// 下一轮沿用上一轮的输入作默认值，但不保留密码。
		seed = *cfg
		seed.Password = ""
	}
	if lastOK {
		return 0
	}
	return 1
}

// checkAndReport 执行两阶段测试并打印结果，返回是否成功。
func checkAndReport(cfg *Config) bool {
	fmt.Printf("\n测试 %s 连接 %s", cfg.Type.displayName(), cfg.addr())
	if cfg.Type == TypeRedis {
		fmt.Printf("（用户 %s，DB %d）", displayUser(*cfg), cfg.RedisDB)
	} else if cfg.Database != "" {
		fmt.Printf("（用户 %s，数据库 %s）", displayUser(*cfg), cfg.Database)
	} else {
		fmt.Printf("（用户 %s）", displayUser(*cfg))
	}
	if cfg.TLS {
		fmt.Print("，TLS")
	}
	fmt.Println()

	totalStart := time.Now()
	stage, total := 1, 2
	if cfg.NoTCPCheck {
		total = 1
	} else {
		fmt.Printf("[%d/%d] 网络连通性（DNS + TCP）... ", stage, total)
		start := time.Now()
		detail, err := checkNetwork(cfg)
		if err != nil {
			fmt.Printf("✗ 失败（%s）\n", roundMS(time.Since(start)))
			fmt.Printf("      原因：%v\n", err)
			if hint := hintFor("network", err); hint != "" {
				fmt.Printf("      提示：%s\n", hint)
			}
			fmt.Printf("结果：✗ 连接失败（卡在网络层，还没到数据库认证）\n")
			return false
		}
		fmt.Printf("✓ 通（%s，%s）\n", detail, roundMS(time.Since(start)))
		stage++
	}

	fmt.Printf("[%d/%d] 数据库认证与 Ping ... ", stage, total)
	start := time.Now()
	ver, note, err := checkProtocol(cfg)
	if err != nil {
		fmt.Printf("✗ 失败（%s）\n", roundMS(time.Since(start)))
		fmt.Printf("      原因：%v\n", err)
		if hint := hintFor("protocol", err); hint != "" {
			fmt.Printf("      提示：%s\n", hint)
		}
		if cfg.NoTCPCheck {
			fmt.Printf("结果：✗ 连接失败\n")
		} else {
			fmt.Printf("结果：✗ 网络通，但数据库层没通过（多半是账号、密码、库名或协议不对）\n")
		}
		return false
	}
	fmt.Printf("✓ 成功（%s）\n", roundMS(time.Since(start)))
	if ver != "" {
		fmt.Printf("      服务器版本：%s\n", ver)
	}
	if note != "" {
		fmt.Printf("      注意：%s\n", note)
	}
	fmt.Printf("结果：✓ 连接成功（总耗时 %s）\n", roundMS(time.Since(totalStart)))
	return true
}

func roundMS(d time.Duration) string {
	if d < time.Millisecond {
		return "<1ms"
	}
	return d.Round(time.Millisecond).String()
}

// checkNetwork 做 DNS 解析和 TCP 连接预检，返回展示用的细节（如解析到的 IP）。
func checkNetwork(cfg *Config) (string, error) {
	detail := ""
	if ip := net.ParseIP(cfg.Host); ip != nil {
		detail = "IP " + cfg.Host
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
		defer cancel()
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, cfg.Host)
		if err != nil {
			return "", fmt.Errorf("DNS 解析 %s 失败：%w", cfg.Host, err)
		}
		if len(addrs) == 0 {
			return "", fmt.Errorf("DNS 解析 %s 无结果", cfg.Host)
		}
		ips := make([]string, 0, len(addrs))
		for _, a := range addrs {
			ips = append(ips, a.IP.String())
		}
		detail = "解析到 " + strings.Join(ips, ", ")
	}

	d := net.Dialer{Timeout: cfg.Timeout}
	conn, err := d.DialContext(context.Background(), "tcp", cfg.addr())
	if err != nil {
		return "", fmt.Errorf("TCP 连接 %s 失败：%w", cfg.addr(), err)
	}
	_ = conn.Close()
	return detail, nil
}

// checkProtocol 做真正的数据库认证与 Ping，成功时尽量带回服务器版本。
// 版本查询失败不算连接失败，只通过 note 提示。
func checkProtocol(cfg *Config) (version string, note string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	defer cancel()

	switch cfg.Type {
	case TypeMySQL, TypePostgres:
		return checkSQL(ctx, cfg)
	case TypeClickHouse:
		return checkClickHouse(ctx, cfg)
	case TypeRedis:
		return checkRedis(ctx, cfg)
	}
	return "", "", fmt.Errorf("不支持的类型 %q", cfg.Type)
}

// openSQL 按配置打开 MySQL/PostgreSQL 连接（尚未真正拨号，Ping 或查询时才连）。
func openSQL(cfg *Config) (*sql.DB, string, error) {
	var driverName, dsn, versionSQL string
	switch cfg.Type {
	case TypeMySQL:
		// 驱动默认把协议警告打到 stderr，会污染测试输出，关掉它，错误统一由我们报告。
		mysql.SetLogger(log.New(io.Discard, "", 0))
		mc := mysql.NewConfig()
		mc.User = cfg.User
		mc.Passwd = cfg.Password
		mc.Net = "tcp"
		mc.Addr = cfg.addr()
		mc.DBName = cfg.Database
		mc.Timeout = cfg.Timeout
		mc.ReadTimeout = cfg.Timeout
		mc.WriteTimeout = cfg.Timeout
		mc.AllowNativePasswords = true
		if cfg.TLS {
			if cfg.TLSSkipVerify {
				mc.TLSConfig = "skip-verify"
			} else {
				mc.TLSConfig = "true"
			}
		}
		driverName, dsn, versionSQL = "mysql", mc.FormatDSN(), "SELECT VERSION()"
	case TypePostgres:
		sslmode := "disable"
		if cfg.TLS {
			if cfg.TLSSkipVerify {
				sslmode = "require"
			} else {
				sslmode = "verify-full"
			}
		}
		u := &url.URL{Scheme: "postgres", Host: cfg.addr(), Path: "/" + cfg.Database}
		if cfg.Password != "" {
			u.User = url.UserPassword(cfg.User, cfg.Password)
		} else {
			u.User = url.User(cfg.User)
		}
		q := url.Values{}
		q.Set("sslmode", sslmode)
		q.Set("connect_timeout", strconv.Itoa(int(cfg.Timeout.Seconds())+1))
		u.RawQuery = q.Encode()
		driverName, dsn, versionSQL = "pgx", u.String(), "SELECT version()"
	}

	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, "", err
	}
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(cfg.Timeout + time.Second)
	return db, versionSQL, nil
}

func checkSQL(ctx context.Context, cfg *Config) (string, string, error) {
	db, versionSQL, err := openSQL(cfg)
	if err != nil {
		return "", "", err
	}
	defer db.Close()

	if err := db.PingContext(ctx); err != nil {
		return "", "", err
	}
	var ver string
	if err := db.QueryRowContext(ctx, versionSQL).Scan(&ver); err != nil {
		return "", fmt.Sprintf("Ping 成功，但版本查询失败：%v", err), nil
	}
	return strings.TrimSpace(ver), "", nil
}

// openClickHouse 按配置打开 ClickHouse 连接。
func openClickHouse(cfg *Config) (chDriver.Conn, error) {
	protocol := clickhouse.Native
	if cfg.CHProtocol == "http" {
		protocol = clickhouse.HTTP
	}
	opts := &clickhouse.Options{
		Addr:     []string{cfg.addr()},
		Protocol: protocol,
		Auth: clickhouse.Auth{
			Database: cfg.Database,
			Username: cfg.User,
			Password: cfg.Password,
		},
		DialTimeout: cfg.Timeout,
		ReadTimeout: cfg.Timeout,
	}
	if cfg.TLS {
		opts.TLS = tlsConfigFor(cfg)
	}
	return clickhouse.Open(opts)
}

func checkClickHouse(ctx context.Context, cfg *Config) (string, string, error) {
	conn, err := openClickHouse(cfg)
	if err != nil {
		return "", "", err
	}
	defer conn.Close()

	if err := conn.Ping(ctx); err != nil {
		return "", "", err
	}
	var ver string
	if err := conn.QueryRow(ctx, "SELECT version()").Scan(&ver); err != nil {
		return "", fmt.Sprintf("Ping 成功，但版本查询失败：%v", err), nil
	}
	return strings.TrimSpace(ver), "", nil
}

// openRedis 按配置创建 Redis 客户端（尚未真正拨号，执行命令时才连）。
func openRedis(cfg *Config) *redis.Client {
	opts := &redis.Options{
		Addr:         cfg.addr(),
		Username:     cfg.User,
		Password:     cfg.Password,
		DB:           cfg.RedisDB,
		DialTimeout:  cfg.Timeout,
		ReadTimeout:  cfg.Timeout,
		WriteTimeout: cfg.Timeout,
		MaxRetries:   -1, // 测试工具不重试，失败就如实报告
		PoolSize:     1,
		Protocol:     2, // 用 RESP2，兼容旧版 Redis 和各类代理（RESP3 的 HELLO 老服务端不支持）
	}
	if cfg.TLS {
		opts.TLSConfig = tlsConfigFor(cfg)
	}
	return redis.NewClient(opts)
}

func checkRedis(ctx context.Context, cfg *Config) (string, string, error) {
	client := openRedis(cfg)
	defer client.Close()

	pong, err := client.Ping(ctx).Result()
	if err != nil {
		return "", "", err
	}
	if !strings.EqualFold(pong, "PONG") {
		return "", fmt.Sprintf("PING 返回了意外结果：%q", pong), nil
	}
	info, err := client.Info(ctx, "server").Result()
	if err != nil {
		return "", fmt.Sprintf("PING 成功，但 INFO 查询失败（可能被禁用）：%v", err), nil
	}
	for _, line := range strings.Split(info, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "redis_version:") {
			return "Redis " + strings.TrimSpace(strings.TrimPrefix(line, "redis_version:")), "", nil
		}
	}
	return "", "", nil
}

func tlsConfigFor(cfg *Config) *tls.Config {
	tc := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: cfg.TLSSkipVerify, //nolint:gosec // 用户显式选择时才跳过校验
	}
	if net.ParseIP(cfg.Host) == nil {
		tc.ServerName = cfg.Host
	}
	return tc
}

// validateHost 拦截明显填错的主机（带协议头、带端口、带空格等）。
func validateHost(host string) error {
	h := strings.TrimSpace(host)
	if h == "" {
		return fmt.Errorf("主机地址不能为空")
	}
	if strings.Contains(h, "://") {
		return fmt.Errorf("主机地址不要带协议头，只填 IP 或域名，例如 192.168.1.10")
	}
	if strings.ContainsAny(h, " \t/") {
		return fmt.Errorf("主机地址 %q 不合法，只填 IP 或域名", host)
	}
	// IPv6 地址本身带冒号是合法的；但 host:port 形式要拦下来提示分开填。
	if net.ParseIP(h) == nil {
		if _, _, err := net.SplitHostPort(h); err == nil {
			return fmt.Errorf("主机和端口请分开填，主机只填 IP 或域名")
		}
	}
	return nil
}

// hintFor 根据阶段和错误内容给出排查提示。
func hintFor(stage string, err error) string {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "no such host"), strings.Contains(msg, "server misbehaving"),
		strings.Contains(msg, "name or service not known"), strings.Contains(msg, "temporary failure in name resolution"):
		return "域名解析不了：检查主机名拼写，或这台机器的 DNS / hosts 配置；也可以直接填 IP 试试。"
	case strings.Contains(msg, "connection refused"):
		return "端口拒绝连接：服务可能没启动、没监听这个端口，或端口填错了（注意 ClickHouse 原生协议 9000、HTTP 8123）。"
	case strings.Contains(msg, "i/o timeout"), strings.Contains(msg, "deadline exceeded"),
		strings.Contains(msg, "context deadline"), strings.Contains(msg, "timed out"):
		if stage == "network" {
			return "连接超时：多半是网络不通或防火墙/白名单没放行这台机器到目标 IP:端口，先确认白名单和路由。"
		}
		return "数据库响应超时：网络可能通但服务繁忙/卡住，或协议不对（例如对 HTTP 端口用了原生协议）。"
	case strings.Contains(msg, "no route to host"), strings.Contains(msg, "network is unreachable"):
		return "没有到目标的路由：检查这台机器与目标是否在同一网络区、网关和路由配置。"
	case strings.Contains(msg, "access denied"), strings.Contains(msg, "password authentication failed"),
		strings.Contains(msg, "authentication failed"), strings.Contains(msg, "wrongpass"),
		strings.Contains(msg, "noauth"), strings.Contains(msg, "invalid password"),
		strings.Contains(msg, "user not found"), strings.Contains(msg, "unknown user"):
		return "认证没通过：核对用户名和密码；MySQL 还要注意账号的来源 Host 限制（如 user@'%' 与 user@'具体IP'），Redis 6+ 的 ACL 用户名也要填对。"
	case strings.Contains(msg, "unknown database"), strings.Contains(msg, "does not exist"),
		strings.Contains(msg, "no such database"):
		return "数据库不存在：核对库名拼写；MySQL 可以把库名留空先测服务器本身能否登录。"
	case strings.Contains(msg, "x509"), strings.Contains(msg, "certificate"):
		return "TLS 证书校验失败：确认目标确实开了 TLS；自签名证书可改用跳过校验再测（交互向导里选 TLS 时会问）。"
	case strings.Contains(msg, "tls"), strings.Contains(msg, "first record does not look"):
		return "TLS 握手失败：目标端口可能没开 TLS，或反过来必须开 TLS，切换 TLS 选项再试。"
	case strings.Contains(msg, "eof"), strings.Contains(msg, "connection reset"),
		strings.Contains(msg, "invalid connection"), strings.Contains(msg, "unexpected packet"):
		return "连接被对方直接断开：端口上可能不是这种数据库（类型或端口选错），或对方要求 TLS / 有 IP 白名单在协议层拦截。"
	case strings.Contains(msg, "too many connections"):
		return "对方连接数已满：稍后再试，或联系管理员看连接池/最大连接数配置。"
	}
	return ""
}
