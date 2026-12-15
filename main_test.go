package main

import (
	"bufio"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

func TestParseType(t *testing.T) {
	cases := map[string]DBType{
		"1": TypeMySQL, "mysql": TypeMySQL, "MariaDB": TypeMySQL,
		"2": TypePostgres, "pgsql": TypePostgres, "PostgreSQL": TypePostgres, "pg": TypePostgres,
		"3": TypeClickHouse, "clickhouse": TypeClickHouse, "ch": TypeClickHouse,
		"4": TypeRedis, " redis ": TypeRedis,
	}
	for in, want := range cases {
		got, ok := parseType(in)
		if !ok || got != want {
			t.Errorf("parseType(%q) = %q,%v，期望 %q,true", in, got, ok, want)
		}
	}
	if _, ok := parseType("oracle"); ok {
		t.Error("parseType(oracle) 不应成功")
	}
}

func TestDefaultsFor(t *testing.T) {
	if p, u, _ := defaultsFor(TypeMySQL, ""); p != 3306 || u != "root" {
		t.Errorf("mysql 默认值不对：%d %q", p, u)
	}
	if p, _, _ := defaultsFor(TypeClickHouse, "native"); p != 9000 {
		t.Errorf("clickhouse native 默认端口应为 9000，得到 %d", p)
	}
	if p, _, _ := defaultsFor(TypeClickHouse, "http"); p != 8123 {
		t.Errorf("clickhouse http 默认端口应为 8123，得到 %d", p)
	}
	if p, _, _ := defaultsFor(TypeRedis, ""); p != 6379 {
		t.Errorf("redis 默认端口应为 6379，得到 %d", p)
	}
}

func TestValidateHost(t *testing.T) {
	for _, ok := range []string{"127.0.0.1", "192.168.1.10", "db.example.com", "::1", "fe80::1"} {
		if err := validateHost(ok); err != nil {
			t.Errorf("validateHost(%q) 不应报错：%v", ok, err)
		}
	}
	for _, bad := range []string{"", "mysql://127.0.0.1", "127.0.0.1:3306", "a b", "host/path"} {
		if err := validateHost(bad); err == nil {
			t.Errorf("validateHost(%q) 应报错", bad)
		}
	}
}

func TestHintFor(t *testing.T) {
	cases := []struct {
		stage, msg, wantSub string
	}{
		{"network", "dial tcp: lookup foo: no such host", "域名解析"},
		{"network", "dial tcp 1.2.3.4:3306: connect: connection refused", "拒绝"},
		{"network", "dial tcp: i/o timeout", "白名单"},
		{"protocol", "Error 1045: Access denied for user", "认证"},
		{"protocol", "WRONGPASS invalid username-password pair", "认证"},
		{"protocol", "Error 1049: Unknown database 'x'", "不存在"},
	}
	for _, c := range cases {
		hint := hintFor(c.stage, errString(c.msg))
		if !strings.Contains(hint, c.wantSub) {
			t.Errorf("hintFor(%q,%q) = %q，期望包含 %q", c.stage, c.msg, hint, c.wantSub)
		}
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestCheckNetworkRefused(t *testing.T) {
	// 先占一个端口再释放，得到一个大概率无人监听的端口。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	cfg := &Config{Type: TypeMySQL, Host: "127.0.0.1", Port: port, Timeout: 2 * time.Second}
	if _, err := checkNetwork(cfg); err == nil {
		t.Fatal("无人监听的端口应连接失败")
	} else if !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("期望 connection refused，得到：%v", err)
	}
}

func TestCheckRedisWithAuth(t *testing.T) {
	s := miniredis.RunT(t)
	s.RequireUserAuth("alice", "s3cret")
	host, portStr, _ := net.SplitHostPort(s.Addr())
	port, _ := strconv.Atoi(portStr)

	good := &Config{
		Type: TypeRedis, Host: host, Port: port,
		User: "alice", Password: "s3cret", Timeout: 3 * time.Second,
	}
	if !checkAndReport(good) {
		t.Fatal("正确账号密码应连接成功")
	}

	bad := *good
	bad.Password = "wrong"
	if checkAndReport(&bad) {
		t.Fatal("错误密码不应连接成功")
	}
}

func TestPromptConfigMySQL(t *testing.T) {
	// 类型1、主机、端口回车默认、用户名、密码、库名、TLS 否
	input := "1\n192.168.1.10\n\nappuser\np@ss\nmydb\nn\n"
	p := &prompter{r: bufio.NewReader(strings.NewReader(input)), tty: false}
	cfg, err := p.promptConfig(Config{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Type != TypeMySQL || cfg.Host != "192.168.1.10" || cfg.Port != 3306 ||
		cfg.User != "appuser" || cfg.Password != "p@ss" || cfg.Database != "mydb" || cfg.TLS {
		t.Fatalf("向导结果不对：%+v", cfg)
	}
}

func TestPromptConfigRedisDefaults(t *testing.T) {
	// 类型 redis、主机回车、端口回车、用户名回车、密码空、DB 回车、TLS 回车
	input := "redis\n\n\n\n\n\n\n"
	p := &prompter{r: bufio.NewReader(strings.NewReader(input)), tty: false}
	cfg, err := p.promptConfig(Config{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Type != TypeRedis || cfg.Host != "127.0.0.1" || cfg.Port != 6379 ||
		cfg.User != "" || cfg.Password != "" || cfg.RedisDB != 0 {
		t.Fatalf("向导结果不对：%+v", cfg)
	}
}

func TestParseFlags(t *testing.T) {
	o, err := parseFlags([]string{"--type", "pg", "--host", "10.0.0.1", "--tls-skip-verify"})
	if err != nil {
		t.Fatal(err)
	}
	if o.cfg.Type != TypePostgres || !o.cfg.TLS || !o.cfg.TLSSkipVerify || !o.connFlagGiven {
		t.Fatalf("参数解析不对：%+v", o.cfg)
	}
	if _, err := parseFlags([]string{"--type", "oracle"}); err == nil {
		t.Fatal("不支持的类型应报错")
	}
	if _, err := parseFlags([]string{"--port", "99999"}); err == nil {
		t.Fatal("超范围端口应报错")
	}
}
