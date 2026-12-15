package main

import (
	"context"
	"net"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
)

func TestResolveDescribeTarget(t *testing.T) {
	mysql := &Config{Type: TypeMySQL}
	db, tbl, err := resolveDescribeTarget(mysql, "mydb.users")
	if err != nil || db != "mydb" || tbl != "users" {
		t.Fatalf("库.表 解析不对：%q %q %v", db, tbl, err)
	}
	if _, _, err := resolveDescribeTarget(mysql, "users"); err == nil {
		t.Fatal("未指定库时应报错")
	}
	mysql.Database = "appdb"
	db, tbl, err = resolveDescribeTarget(mysql, "users")
	if err != nil || db != "appdb" || tbl != "users" {
		t.Fatalf("当前库解析不对：%q %q %v", db, tbl, err)
	}
	pg := &Config{Type: TypePostgres, Database: "appdb"}
	db, tbl, err = resolveDescribeTarget(pg, "tenant.orders")
	if err != nil || db != "appdb" || tbl != "tenant.orders" {
		t.Fatalf("PG schema.表 解析不对：%q %q %v", db, tbl, err)
	}
}

func TestDescribeTableMySQL(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(regexp.QuoteMeta("information_schema.COLUMNS")).
		WithArgs("mydb", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"COLUMN_NAME", "COLUMN_TYPE", "IS_NULLABLE", "COLUMN_KEY",
			"COLUMN_DEFAULT", "EXTRA", "COLUMN_COMMENT",
		}).
			AddRow("id", "bigint unsigned", "NO", "PRI", nil, "auto_increment", "主键").
			AddRow("name", "varchar(64)", "YES", "MUL", "", "", "姓名").
			AddRow("email", "varchar(128)", "NO", "UNI", nil, "", ""))

	cols, err := describeTableSQL(context.Background(), db, TypeMySQL, "mydb", "users")
	if err != nil {
		t.Fatal(err)
	}
	if len(cols) != 3 || cols[0].Key != "主键" || cols[0].Nullable ||
		cols[1].Key != "索引" || !cols[1].Nullable || cols[2].Key != "唯一" {
		t.Fatalf("结果不对：%+v", cols)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDescribeTablePostgres(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(regexp.QuoteMeta("pg_attribute")).
		WithArgs("tenant", "orders").
		WillReturnRows(sqlmock.NewRows([]string{"attname", "type", "nullable", "key", "default", "comment"}).
			AddRow("id", "bigint", false, "PK", "nextval('orders_id_seq'::regclass)", "").
			AddRow("total", "numeric(10,2)", true, "", "0", "金额"))

	cols, err := describeTableSQL(context.Background(), db, TypePostgres, "appdb", "tenant.orders")
	if err != nil {
		t.Fatal(err)
	}
	if len(cols) != 2 || cols[0].Key != "主键" || cols[0].Nullable || !cols[1].Nullable {
		t.Fatalf("结果不对：%+v", cols)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDescribeRedisKey(t *testing.T) {
	s := miniredis.RunT(t)
	s.Set("session:abc", "token-value")
	s.HSet("user:1", "name", "alice", "age", "30")
	s.SetTTL("session:abc", time.Hour)

	host, portStr, _ := net.SplitHostPort(s.Addr())
	port, _ := strconv.Atoi(portStr)
	cfg := &Config{Type: TypeRedis, Host: host, Port: port, Timeout: 3 * time.Second}

	if err := describeRedisAndReport(cfg, "session:abc"); err != nil {
		t.Fatal(err)
	}
	if err := describeRedisAndReport(cfg, "user:1"); err != nil {
		t.Fatal(err)
	}
	if err := describeRedisAndReport(cfg, "no-such-key"); err == nil {
		t.Fatal("不存在的键应报错")
	}
	if err := describeAndReport(cfg, "user:1"); err != nil {
		t.Fatal(err)
	}
}

func TestParseFlagsDescribe(t *testing.T) {
	o, err := parseFlags([]string{"--type", "mysql", "--host", "10.0.0.1", "--describe", "mydb.users"})
	if err != nil {
		t.Fatal(err)
	}
	if o.describe != "mydb.users" {
		t.Fatalf("--describe 解析不对：%q", o.describe)
	}
}
