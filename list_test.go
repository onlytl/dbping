package main

import (
	"bufio"
	"context"
	"net"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
)

func TestChooseDatabase(t *testing.T) {
	dbs := []string{"information_schema", "mydb", "other"}
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"2", "mydb", true},
		{"mydb", "mydb", true},
		{"-", "", true},
		{"", "", true},
		{"9", "", false},
		{"nope", "", false},
		{"0", "", false},
	}
	for _, c := range cases {
		got, ok := chooseDatabase(c.in, dbs)
		if got != c.want || ok != c.ok {
			t.Errorf("chooseDatabase(%q) = %q,%v，期望 %q,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestFormatHelpers(t *testing.T) {
	var nilPtr *int64
	if formatRows(nilPtr) != "-" || formatBytes(nilPtr) != "-" {
		t.Error("nil 应显示 -")
	}
	rows := int64(1234567)
	if formatRows(&rows) != "1,234,567" {
		t.Errorf("formatRows 千分位不对：%s", formatRows(&rows))
	}
	size := int64(1536)
	if formatBytes(&size) != "1.5 KB" {
		t.Errorf("formatBytes 不对：%s", formatBytes(&size))
	}
	neg := int64(-1)
	if formatRows(&neg) != "-" {
		t.Error("负数行数应显示 -")
	}
}

func TestParseRedisKeyspace(t *testing.T) {
	info := "# Keyspace\r\ndb0:keys=12,expires=3,avg_ttl=1234\r\ndb2:keys=5,expires=0,avg_ttl=0\r\n"
	stats := parseRedisKeyspace(info)
	if len(stats) != 2 || stats[0].DB != 0 || stats[0].Keys != 12 || stats[0].Expires != 3 ||
		stats[1].DB != 2 || stats[1].Keys != 5 {
		t.Fatalf("解析不对：%+v", stats)
	}
	if got := parseRedisKeyspace("# Keyspace\r\n"); len(got) != 0 {
		t.Fatalf("空键空间应返回空，得到 %+v", got)
	}
}

func TestListTablesMySQL(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM information_schema.TABLES")).
		WithArgs("mydb").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
	mock.ExpectQuery(regexp.QuoteMeta("FROM information_schema.TABLES")).
		WithArgs("mydb").
		WillReturnRows(sqlmock.NewRows([]string{"TABLE_NAME", "TABLE_TYPE", "TABLE_ROWS", "size"}).
			AddRow("users", "BASE TABLE", 12345, 2400000).
			AddRow("user_view", "VIEW", nil, 0))

	tables, total, err := listTablesSQL(context.Background(), db, TypeMySQL, "mydb", 100)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(tables) != 2 || tables[0].Name != "users" ||
		tables[0].Rows == nil || *tables[0].Rows != 12345 ||
		tables[1].Kind != "VIEW" || tables[1].Rows != nil || tables[1].SizeBytes != nil {
		t.Fatalf("结果不对：total=%d tables=%+v", total, tables)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestListTablesPostgres(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)")).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta("pg_total_relation_size")).
		WillReturnRows(sqlmock.NewRows([]string{"name", "kind", "rows", "size"}).
			AddRow("public.orders", "TABLE", -1, 8192))

	tables, total, err := listTablesSQL(context.Background(), db, TypePostgres, "appdb", 100)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(tables) != 1 || tables[0].Name != "public.orders" || tables[0].Rows != nil {
		t.Fatalf("结果不对：total=%d tables=%+v", total, tables)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestListDatabasesMySQL(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(regexp.QuoteMeta("information_schema.SCHEMATA")).
		WillReturnRows(sqlmock.NewRows([]string{"SCHEMA_NAME"}).
			AddRow("information_schema").AddRow("mydb"))
	dbs, err := listDatabasesSQL(context.Background(), db, TypeMySQL)
	if err != nil || len(dbs) != 2 || dbs[1] != "mydb" {
		t.Fatalf("结果不对：%v %v", dbs, err)
	}
}

func TestListRedis(t *testing.T) {
	s := miniredis.RunT(t)
	s.Set("user:1", "alice")
	s.HSet("user:2", "name", "bob")
	s.Select(1)
	s.Set("other", "x")
	s.Select(0)

	host, portStr, _ := net.SplitHostPort(s.Addr())
	port, _ := strconv.Atoi(portStr)
	cfg := &Config{Type: TypeRedis, Host: host, Port: port, Timeout: 3 * time.Second, ListLimit: 100}

	if _, err := listRedisAndReport(cfg); err != nil {
		t.Fatal(err)
	}
	// 交互入口：回答 y 后应列出键空间
	p := &prompter{r: bufio.NewReader(strings.NewReader("y\n-\n")), tty: false}
	if err := p.promptList(cfg, false, ""); err != nil {
		t.Fatal(err)
	}
	// 回答 n 应直接跳过
	p2 := &prompter{r: bufio.NewReader(strings.NewReader("n\n")), tty: false}
	if err := p2.promptList(cfg, false, ""); err != nil {
		t.Fatal(err)
	}
}

func TestParseFlagsList(t *testing.T) {
	o, err := parseFlags([]string{"--type", "mysql", "--host", "10.0.0.1", "--list", "--list-limit", "50"})
	if err != nil {
		t.Fatal(err)
	}
	if !o.list || o.cfg.ListLimit != 50 {
		t.Fatalf("--list 解析不对：list=%v limit=%d", o.list, o.cfg.ListLimit)
	}
	if _, err := parseFlags([]string{"--list-limit", "0"}); err == nil {
		t.Fatal("--list-limit 0 应报错")
	}
}
