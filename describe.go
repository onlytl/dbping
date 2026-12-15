package main

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	chDriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/redis/go-redis/v9"
)

// 本文件实现「查看表结构」：字段名、类型、是否可空、主键/索引、默认值、备注。
// Redis 没有表结构，对应查看键详情：类型、TTL、编码、占用内存和内容示例。

// columnInfo 是一列的展示信息。
type columnInfo struct {
	Name     string
	Type     string
	Nullable bool
	Key      string // 主键 / 唯一 / 索引 / 排序键，空表示无
	Default  string // 默认值表达式，空表示无
	Extra    string // 备注：自增、注释等
}

// resolveDescribeTarget 解析 --describe 参数，返回 (数据库, 表名)。
// MySQL/ClickHouse 支持「库.表」写法；PostgreSQL 的表名可以是「schema.表」，
// 数据库仍是连接的那个库。Redis 不走这里。
func resolveDescribeTarget(cfg *Config, describe string) (database, table string, err error) {
	describe = strings.TrimSpace(describe)
	if describe == "" {
		return "", "", fmt.Errorf("表名不能为空")
	}
	if cfg.Type == TypePostgres {
		return cfg.Database, describe, nil
	}
	if db, tbl, ok := strings.Cut(describe, "."); ok && cfg.Database == "" {
		return db, tbl, nil
	}
	if cfg.Database == "" {
		return "", "", fmt.Errorf("查看表结构需要指定数据库：加 --database 库名，或用 --describe 库名.表名")
	}
	return cfg.Database, describe, nil
}

// describeAndReport 是参数模式 --describe 的入口。
func describeAndReport(cfg *Config, describe string) error {
	if cfg.Type == TypeRedis {
		return describeRedisAndReport(cfg, strings.TrimSpace(describe))
	}
	database, table, err := resolveDescribeTarget(cfg, describe)
	if err != nil {
		return err
	}
	return describeTableAndReport(cfg, database, table)
}

// describeTableAndReport 查询并打印一张表的字段结构。
func describeTableAndReport(cfg *Config, database, table string) error {
	cols, err := describeTable(cfg, database, table)
	if err != nil {
		return wrapListError(err)
	}
	if len(cols) == 0 {
		return fmt.Errorf("没有找到表 %s.%s（表不存在，或当前账号没有查看表结构的权限）", database, table)
	}
	fmt.Printf("表 %s.%s 的结构（共 %d 列）：\n", database, table, len(cols))
	printColumns(cols)
	return nil
}

func printColumns(cols []columnInfo) {
	rows := make([][]string, 0, len(cols)+1)
	rows = append(rows, []string{"字段", "类型", "可空", "键", "默认值", "备注"})
	for _, c := range cols {
		nullable := "否"
		if c.Nullable {
			nullable = "是"
		}
		rows = append(rows, []string{
			c.Name, c.Type, nullable,
			emptyDash(c.Key), emptyDash(c.Default), emptyDash(c.Extra),
		})
	}
	widths := make([]int, 6)
	for _, r := range rows {
		for i, cell := range r {
			if w := displayWidth(cell); w > widths[i] {
				widths[i] = w
			}
		}
	}
	for _, r := range rows {
		var b strings.Builder
		b.WriteString("  ")
		for i, cell := range r {
			if i == len(r)-1 {
				b.WriteString(cell)
			} else {
				b.WriteString(padRight(cell, widths[i]+2))
			}
		}
		fmt.Println(strings.TrimRight(b.String(), " "))
	}
}

func emptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func describeTable(cfg *Config, database, table string) ([]columnInfo, error) {
	ctx, cancel := listContext(cfg)
	defer cancel()
	switch cfg.Type {
	case TypeMySQL, TypePostgres:
		cfg2 := *cfg
		if cfg.Type == TypePostgres {
			cfg2.Database = database
		}
		db, _, err := openSQL(&cfg2)
		if err != nil {
			return nil, err
		}
		defer db.Close()
		return describeTableSQL(ctx, db, cfg.Type, database, table)
	case TypeClickHouse:
		conn, err := openClickHouse(cfg)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		return describeTableCH(ctx, conn, database, table)
	}
	return nil, fmt.Errorf("类型 %s 不支持查看表结构", cfg.Type)
}

func describeTableSQL(ctx context.Context, db *sql.DB, typ DBType, database, table string) ([]columnInfo, error) {
	if typ == TypeMySQL {
		rows, err := db.QueryContext(ctx, `
			SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_KEY,
			       COLUMN_DEFAULT, EXTRA, COLUMN_COMMENT
			FROM information_schema.COLUMNS
			WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
			ORDER BY ORDINAL_POSITION`, database, table)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var cols []columnInfo
		for rows.Next() {
			var c columnInfo
			var nullable, key, extra, comment string
			var def sql.NullString
			if err := rows.Scan(&c.Name, &c.Type, &nullable, &key, &def, &extra, &comment); err != nil {
				return nil, err
			}
			c.Nullable = nullable == "YES"
			c.Key = mysqlKeyName(key)
			if def.Valid {
				c.Default = def.String
			}
			c.Extra = joinNonEmpty("；", extra, comment)
			cols = append(cols, c)
		}
		return cols, rows.Err()
	}

	// PostgreSQL：表名可带 schema，默认 public。
	schema, tbl := "public", table
	if s, t, ok := strings.Cut(table, "."); ok {
		schema, tbl = s, t
	}
	rows, err := db.QueryContext(ctx, `
		SELECT a.attname,
		       format_type(a.atttypid, a.atttypmod),
		       NOT a.attnotnull,
		       COALESCE((SELECT 'PK' FROM pg_index i
		                 WHERE i.indrelid = c.oid AND i.indisprimary
		                   AND a.attnum = ANY(i.indkey)), ''),
		       COALESCE(pg_get_expr(d.adbin, d.adrelid), ''),
		       COALESCE(col_description(c.oid, a.attnum), '')
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
		WHERE n.nspname = $1 AND c.relname = $2
		ORDER BY a.attnum`, schema, tbl)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []columnInfo
	for rows.Next() {
		var c columnInfo
		var key string
		if err := rows.Scan(&c.Name, &c.Type, &c.Nullable, &key, &c.Default, &c.Extra); err != nil {
			return nil, err
		}
		if key == "PK" {
			c.Key = "主键"
		}
		cols = append(cols, c)
	}
	return cols, rows.Err()
}

func mysqlKeyName(key string) string {
	switch key {
	case "PRI":
		return "主键"
	case "UNI":
		return "唯一"
	case "MUL":
		return "索引"
	}
	return key
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, strings.TrimSpace(p))
		}
	}
	return strings.Join(out, sep)
}

func describeTableCH(ctx context.Context, conn chDriver.Conn, database, table string) ([]columnInfo, error) {
	rows, err := conn.Query(ctx, `
		SELECT name, type, default_kind, default_expression, comment,
		       is_in_primary_key, is_in_sorting_key
		FROM system.columns
		WHERE database = ? AND table = ?
		ORDER BY position`, database, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []columnInfo
	for rows.Next() {
		var c columnInfo
		var defKind, defExpr, comment string
		var inPK, inSorting uint8
		if err := rows.Scan(&c.Name, &c.Type, &defKind, &defExpr, &comment, &inPK, &inSorting); err != nil {
			return nil, err
		}
		c.Nullable = strings.HasPrefix(c.Type, "Nullable(")
		if defKind != "" {
			c.Default = strings.TrimSpace(defKind + " " + defExpr)
		}
		switch {
		case inPK == 1:
			c.Key = "主键"
		case inSorting == 1:
			c.Key = "排序键"
		}
		c.Extra = comment
		cols = append(cols, c)
	}
	return cols, rows.Err()
}

// ---------- Redis 键详情 ----------

// describeRedisAndReport 显示一个键的类型、TTL、编码、占用内存和内容示例。
// 内容示例最多 10 条、每条截断，避免把大值整段打到终端。
func describeRedisAndReport(cfg *Config, key string) error {
	if key == "" {
		return fmt.Errorf("键名不能为空")
	}
	ctx, cancel := listContext(cfg)
	defer cancel()
	client := openRedis(cfg)
	defer client.Close()

	typ, err := client.Type(ctx, key).Result()
	if err != nil {
		return wrapListError(err)
	}
	if typ == "none" {
		return fmt.Errorf("键 %q 不存在（当前 DB %d）", key, cfg.RedisDB)
	}
	ttl, ttlErr := client.TTL(ctx, key).Result()
	encoding, _ := client.ObjectEncoding(ctx, key).Result()
	memUsage, memErr := client.MemoryUsage(ctx, key).Result()

	fmt.Printf("键 %q 的详情（DB %d）：\n", key, cfg.RedisDB)
	fmt.Printf("  类型：%s\n", typ)
	if ttlErr == nil {
		if ttl < 0 {
			fmt.Println("  TTL：无过期时间")
		} else {
			fmt.Printf("  TTL：%s\n", ttl.Round(time.Second))
		}
	}
	if encoding != "" {
		fmt.Printf("  编码：%s\n", encoding)
	}
	if memErr == nil {
		fmt.Printf("  占用内存：%s\n", formatBytes(&memUsage))
	}

	length, sample, err := redisKeySample(ctx, client, key, typ)
	if err != nil {
		return wrapListError(err)
	}
	if length >= 0 {
		fmt.Printf("  长度：%s\n", formatRows(&length))
	}
	if len(sample) > 0 {
		fmt.Println("  内容示例：")
		for _, line := range sample {
			fmt.Printf("    %s\n", line)
		}
	}
	return nil
}

const redisSampleMax = 10

// redisKeySample 返回键的长度（-1 表示不适用）和最多 redisSampleMax 条内容示例。
func redisKeySample(ctx context.Context, client *redis.Client, key, typ string) (int64, []string, error) {
	truncate := func(s string) string {
		r := []rune(s)
		if len(r) > 80 {
			return string(r[:80]) + "…（已截断）"
		}
		return s
	}
	switch typ {
	case "string":
		v, err := client.Get(ctx, key).Result()
		if err != nil {
			return -1, nil, err
		}
		return int64(len(v)), []string{truncate(v)}, nil
	case "hash":
		length, err := client.HLen(ctx, key).Result()
		if err != nil {
			return -1, nil, err
		}
		pairs, _, err := client.HScan(ctx, key, 0, "", redisSampleMax).Result()
		if err != nil {
			return length, nil, err
		}
		var sample []string
		for i := 0; i+1 < len(pairs) && len(sample) < redisSampleMax; i += 2 {
			sample = append(sample, truncate(pairs[i])+" = "+truncate(pairs[i+1]))
		}
		return length, sample, nil
	case "list":
		length, err := client.LLen(ctx, key).Result()
		if err != nil {
			return -1, nil, err
		}
		vals, err := client.LRange(ctx, key, 0, redisSampleMax-1).Result()
		if err != nil {
			return length, nil, err
		}
		sample := make([]string, 0, len(vals))
		for i, v := range vals {
			sample = append(sample, "["+strconv.Itoa(i)+"] "+truncate(v))
		}
		return length, sample, nil
	case "set":
		length, err := client.SCard(ctx, key).Result()
		if err != nil {
			return -1, nil, err
		}
		members, _, err := client.SScan(ctx, key, 0, "", redisSampleMax).Result()
		if err != nil {
			return length, nil, err
		}
		sample := make([]string, 0, len(members))
		for _, m := range members {
			if len(sample) >= redisSampleMax {
				break
			}
			sample = append(sample, truncate(m))
		}
		return length, sample, nil
	case "zset":
		length, err := client.ZCard(ctx, key).Result()
		if err != nil {
			return -1, nil, err
		}
		vals, err := client.ZRangeWithScores(ctx, key, 0, redisSampleMax-1).Result()
		if err != nil {
			return length, nil, err
		}
		sample := make([]string, 0, len(vals))
		for _, z := range vals {
			sample = append(sample, fmt.Sprintf("%s（score=%v）", truncate(fmt.Sprint(z.Member)), z.Score))
		}
		return length, sample, nil
	case "stream":
		length, err := client.XLen(ctx, key).Result()
		if err != nil {
			return -1, nil, err
		}
		msgs, err := client.XRangeN(ctx, key, "-", "+", 5).Result()
		if err != nil {
			return length, nil, err
		}
		sample := make([]string, 0, len(msgs))
		for _, m := range msgs {
			sample = append(sample, truncate(m.ID+" "+fmt.Sprint(m.Values)))
		}
		return length, sample, nil
	}
	return -1, nil, nil
}
