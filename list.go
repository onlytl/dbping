package main

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	chDriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/redis/go-redis/v9"
)

// 本文件实现连接成功后的「查看数据库列表 / 数据表」功能。
// MySQL、PostgreSQL、ClickHouse 列出数据库并可查看某个库的数据表
// （表名、类型/引擎、行数估算、大小）；Redis 没有表的概念，
// 改为显示键空间概况（各 DB 的键数量）和当前 DB 的示例键。

// tableInfo 是一张数据表的展示信息。Rows/SizeBytes 为 nil 表示未知。
type tableInfo struct {
	Name      string
	Kind      string // 类型或引擎，如 BASE TABLE / VIEW / MergeTree
	Rows      *int64 // 行数估算
	SizeBytes *int64
}

// listContext 给列表查询一个稍宽松的超时：元数据查询在表很多时可能较慢。
func listContext(cfg *Config) (context.Context, context.CancelFunc) {
	timeout := cfg.Timeout
	if timeout < 15*time.Second {
		timeout = 15 * time.Second
	}
	return context.WithTimeout(context.Background(), timeout)
}

func (cfg *Config) listLimit() int {
	if cfg.ListLimit <= 0 {
		return 100
	}
	return cfg.ListLimit
}

// listAndReport 是参数模式 --list 的入口：列数据库，并列当前库的数据表。
func listAndReport(cfg *Config) error {
	if cfg.Type == TypeRedis {
		_, err := listRedisAndReport(cfg)
		return err
	}
	dbs, err := listDatabases(cfg)
	if err != nil {
		return err
	}
	printDatabases(cfg, dbs)
	if cfg.Database == "" {
		fmt.Println("\n未指定数据库，只列出数据库列表；加 --database 库名 可查看该库的数据表。")
		return nil
	}
	fmt.Println()
	_, err = listTablesAndReport(cfg, cfg.Database)
	return err
}

// promptList 是交互模式连接成功后的入口。force 为 true 时（命令行带了 --list）
// 不再询问是否查看，直接列出；选哪个库看表仍由用户输入。
func (p *prompter) promptList(cfg *Config, force bool, describe string) error {
	if describe != "" {
		fmt.Println()
		return describeAndReport(cfg, describe)
	}
	if cfg.Type == TypeRedis {
		if !force {
			yes, err := p.askYesNo("\n查看键空间概况和示例键？", true)
			if err != nil || !yes {
				return nil
			}
		}
		fmt.Println()
		keys, err := listRedisAndReport(cfg)
		if err != nil {
			return err
		}
		return p.promptDescribeRedisKey(cfg, keys)
	}

	if !force {
		yes, err := p.askYesNo("\n查看数据库列表和数据表？", true)
		if err != nil || !yes {
			return nil
		}
	}
	dbs, err := listDatabases(cfg)
	if err != nil {
		return err
	}
	fmt.Println()
	printDatabases(cfg, dbs)

	defaultChoice := ""
	for _, db := range dbs {
		if db == cfg.Database {
			defaultChoice = db
			break
		}
	}
	for {
		label := "输入序号或库名查看其数据表（输入 - 跳过）"
		v, err := p.ask(label, defaultChoice)
		if err != nil {
			return nil
		}
		chosen, ok := chooseDatabase(v, dbs)
		if !ok {
			fmt.Println("没有这个序号或库名，请重新输入。")
			continue
		}
		if chosen == "" {
			return nil
		}
		fmt.Println()
		tables, err := listTablesAndReport(cfg, chosen)
		if err != nil {
			return err
		}
		return p.promptDescribeTable(cfg, chosen, tables)
	}
}

// promptDescribeTable 让用户选一张表看结构，可连续看多张，输入 - 结束。
func (p *prompter) promptDescribeTable(cfg *Config, database string, tables []tableInfo) error {
	if len(tables) == 0 {
		return nil
	}
	names := make([]string, len(tables))
	for i, t := range tables {
		names[i] = t.Name
	}
	for {
		v, err := p.ask("\n输入序号或表名查看表结构（输入 - 结束）", "-")
		if err != nil {
			return nil
		}
		chosen, ok := chooseDatabase(v, names)
		if !ok {
			fmt.Println("没有这个序号或表名，请重新输入。")
			continue
		}
		if chosen == "" {
			return nil
		}
		fmt.Println()
		if err := describeTableAndReport(cfg, database, chosen); err != nil {
			fmt.Println("查看表结构失败：", err)
		}
	}
}

// promptDescribeRedisKey 让用户选一个键看详情，可连续看多个，输入 - 结束。
func (p *prompter) promptDescribeRedisKey(cfg *Config, sampleKeys []string) error {
	for {
		v, err := p.ask("\n输入序号（示例键）或键名查看详情（输入 - 结束）", "-")
		if err != nil {
			return nil
		}
		v = strings.TrimSpace(v)
		if v == "" || v == "-" {
			return nil
		}
		key := v
		if n, convErr := strconv.Atoi(v); convErr == nil {
			if n < 1 || n > len(sampleKeys) {
				fmt.Println("序号超出示例键范围，请重新输入，或直接输入键名。")
				continue
			}
			key = sampleKeys[n-1]
		}
		fmt.Println()
		if err := describeRedisAndReport(cfg, key); err != nil {
			fmt.Println("查看键详情失败：", err)
		}
	}
}

// chooseDatabase 解析用户输入：序号、库名、空（用默认值已由 ask 处理）、- 表示跳过。
// 返回 ("", true) 表示跳过，ok=false 表示输入无效。
func chooseDatabase(input string, dbs []string) (string, bool) {
	v := strings.TrimSpace(input)
	if v == "" || v == "-" {
		return "", true
	}
	if n, err := strconv.Atoi(v); err == nil {
		if n >= 1 && n <= len(dbs) {
			return dbs[n-1], true
		}
		return "", false
	}
	for _, db := range dbs {
		if db == v {
			return db, true
		}
	}
	return "", false
}

var systemDatabases = map[string]bool{
	"information_schema": true, "performance_schema": true,
	"mysql": true, "sys": true, "system": true, "INFORMATION_SCHEMA": true,
}

func printDatabases(cfg *Config, dbs []string) {
	fmt.Printf("数据库列表（共 %d 个）：\n", len(dbs))
	for i, db := range dbs {
		mark := ""
		if db == cfg.Database {
			mark += "（当前）"
		}
		if systemDatabases[db] {
			mark += "（系统）"
		}
		fmt.Printf("  %d) %s%s\n", i+1, db, mark)
	}
}

// listTablesAndReport 查询并打印某个库的数据表，返回表清单供后续选表看结构。
func listTablesAndReport(cfg *Config, database string) ([]tableInfo, error) {
	tables, total, err := listTables(cfg, database)
	if err != nil {
		return nil, wrapListError(err)
	}
	fmt.Printf("数据库 %s 的数据表（共 %d 张", database, total)
	if total > len(tables) {
		fmt.Printf("，只显示前 %d 张，可用 --list-limit 调整", len(tables))
	}
	fmt.Println("）：")
	if len(tables) == 0 {
		fmt.Println("  （没有看到数据表：库是空的，或当前账号没有查看表结构的权限）")
		return tables, nil
	}
	printTables(tables)
	return tables, nil
}

func wrapListError(err error) error {
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "permission") || strings.Contains(msg, "access denied") ||
		strings.Contains(msg, "denied") || strings.Contains(msg, "not allowed") {
		return fmt.Errorf("%w（当前账号可能没有查看元数据的权限）", err)
	}
	return err
}

func printTables(tables []tableInfo) {
	rows := make([][]string, 0, len(tables)+1)
	rows = append(rows, []string{"表名", "类型/引擎", "行数(估算)", "大小"})
	for _, t := range tables {
		rows = append(rows, []string{t.Name, t.Kind, formatRows(t.Rows), formatBytes(t.SizeBytes)})
	}
	widths := make([]int, 4)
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

// displayWidth 计算终端显示宽度（CJK 等宽字符按 2 计）。
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r >= 0x1100 && (r <= 0x115F || r >= 0x2E80) {
			w += 2
		} else {
			w++
		}
	}
	_ = utf8.RuneCountInString(s)
	return w
}

func padRight(s string, width int) string {
	if d := width - displayWidth(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

func formatRows(rows *int64) string {
	if rows == nil || *rows < 0 {
		return "-"
	}
	s := strconv.FormatInt(*rows, 10)
	// 千分位
	var parts []string
	for len(s) > 3 {
		parts = append([]string{s[len(s)-3:]}, parts...)
		s = s[:len(s)-3]
	}
	parts = append([]string{s}, parts...)
	return strings.Join(parts, ",")
}

func formatBytes(size *int64) string {
	if size == nil || *size < 0 {
		return "-"
	}
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	v := float64(*size)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", *size)
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// ---------- 数据库列表 ----------

func listDatabases(cfg *Config) ([]string, error) {
	ctx, cancel := listContext(cfg)
	defer cancel()
	switch cfg.Type {
	case TypeMySQL, TypePostgres:
		db, _, err := openSQL(cfg)
		if err != nil {
			return nil, err
		}
		defer db.Close()
		return listDatabasesSQL(ctx, db, cfg.Type)
	case TypeClickHouse:
		conn, err := openClickHouse(cfg)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		return listDatabasesCH(ctx, conn)
	}
	return nil, fmt.Errorf("类型 %s 不支持列数据库", cfg.Type)
}

func listDatabasesSQL(ctx context.Context, db *sql.DB, typ DBType) ([]string, error) {
	query := "SELECT SCHEMA_NAME FROM information_schema.SCHEMATA ORDER BY SCHEMA_NAME"
	if typ == TypePostgres {
		query = "SELECT datname FROM pg_database WHERE datistemplate = false ORDER BY datname"
	}
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var dbs []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		dbs = append(dbs, name)
	}
	return dbs, rows.Err()
}

func listDatabasesCH(ctx context.Context, conn chDriver.Conn) ([]string, error) {
	rows, err := conn.Query(ctx, "SELECT name FROM system.databases ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var dbs []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		dbs = append(dbs, name)
	}
	return dbs, rows.Err()
}

// ---------- 数据表列表 ----------

func listTables(cfg *Config, database string) ([]tableInfo, int, error) {
	ctx, cancel := listContext(cfg)
	defer cancel()
	switch cfg.Type {
	case TypeMySQL, TypePostgres:
		cfg2 := *cfg
		if cfg.Type == TypePostgres {
			// PostgreSQL 的表清单只能在目标库的连接里查，需要连到那个库。
			cfg2.Database = database
		}
		db, _, err := openSQL(&cfg2)
		if err != nil {
			return nil, 0, err
		}
		defer db.Close()
		return listTablesSQL(ctx, db, cfg.Type, database, cfg.listLimit())
	case TypeClickHouse:
		conn, err := openClickHouse(cfg)
		if err != nil {
			return nil, 0, err
		}
		defer conn.Close()
		return listTablesCH(ctx, conn, database, cfg.listLimit())
	}
	return nil, 0, fmt.Errorf("类型 %s 不支持列数据表", cfg.Type)
}

func listTablesSQL(ctx context.Context, db *sql.DB, typ DBType, database string, limit int) ([]tableInfo, int, error) {
	var countQuery, query string
	var args []any
	if typ == TypeMySQL {
		countQuery = "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = ?"
		query = fmt.Sprintf(`SELECT TABLE_NAME, TABLE_TYPE, TABLE_ROWS,
			COALESCE(DATA_LENGTH,0) + COALESCE(INDEX_LENGTH,0)
			FROM information_schema.TABLES WHERE TABLE_SCHEMA = ?
			ORDER BY TABLE_NAME LIMIT %d`, limit)
		args = []any{database}
	} else {
		base := `FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
			  AND n.nspname NOT LIKE 'pg_toast%%'
			  AND c.relkind IN ('r', 'p', 'v', 'm', 'f')`
		countQuery = "SELECT COUNT(*) " + base
		query = fmt.Sprintf(`SELECT n.nspname || '.' || c.relname,
			CASE c.relkind WHEN 'r' THEN 'TABLE' WHEN 'p' THEN 'PARTITIONED TABLE'
				WHEN 'v' THEN 'VIEW' WHEN 'm' THEN 'MATERIALIZED VIEW' ELSE 'FOREIGN TABLE' END,
			c.reltuples::bigint, pg_total_relation_size(c.oid)
			%s ORDER BY 1 LIMIT %d`, base, limit)
	}

	var total int
	if err := db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var tables []tableInfo
	for rows.Next() {
		var t tableInfo
		var rowCount, size sql.NullInt64
		if err := rows.Scan(&t.Name, &t.Kind, &rowCount, &size); err != nil {
			return nil, 0, err
		}
		if rowCount.Valid && rowCount.Int64 >= 0 {
			v := rowCount.Int64
			t.Rows = &v
		}
		if size.Valid && t.Kind != "VIEW" {
			v := size.Int64
			t.SizeBytes = &v
		}
		tables = append(tables, t)
	}
	return tables, total, rows.Err()
}

func listTablesCH(ctx context.Context, conn chDriver.Conn, database string, limit int) ([]tableInfo, int, error) {
	var total uint64
	if err := conn.QueryRow(ctx,
		"SELECT count() FROM system.tables WHERE database = ?", database).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := conn.Query(ctx, fmt.Sprintf(
		"SELECT name, engine, total_rows, total_bytes FROM system.tables WHERE database = ? ORDER BY name LIMIT %d",
		limit), database)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var tables []tableInfo
	for rows.Next() {
		var t tableInfo
		var rowCount, size *uint64
		if err := rows.Scan(&t.Name, &t.Kind, &rowCount, &size); err != nil {
			return nil, 0, err
		}
		if rowCount != nil {
			v := int64(*rowCount)
			t.Rows = &v
		}
		if size != nil {
			v := int64(*size)
			t.SizeBytes = &v
		}
		tables = append(tables, t)
	}
	return tables, int(total), rows.Err()
}

// ---------- Redis 键空间 ----------

type redisDBStat struct {
	DB      int
	Keys    int64
	Expires int64
}

// parseRedisKeyspace 解析 INFO keyspace 的输出，形如 "db0:keys=12,expires=3,avg_ttl=0"。
func parseRedisKeyspace(info string) []redisDBStat {
	var stats []redisDBStat
	for _, line := range strings.Split(info, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "db") {
			continue
		}
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		dbNum, err := strconv.Atoi(strings.TrimPrefix(name, "db"))
		if err != nil {
			continue
		}
		stat := redisDBStat{DB: dbNum}
		for _, kv := range strings.Split(rest, ",") {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				continue
			}
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			switch strings.TrimSpace(k) {
			case "keys":
				stat.Keys = n
			case "expires":
				stat.Expires = n
			}
		}
		stats = append(stats, stat)
	}
	sort.Slice(stats, func(i, j int) bool { return stats[i].DB < stats[j].DB })
	return stats
}

// listRedisAndReport 打印键空间概况和示例键，返回示例键清单供后续选键看详情。
func listRedisAndReport(cfg *Config) ([]string, error) {
	ctx, cancel := listContext(cfg)
	defer cancel()
	client := openRedis(cfg)
	defer client.Close()

	// INFO 可能被禁用或代理不支持，读不到键空间概况时降级为只看当前 DB，不整体失败。
	info, infoErr := client.Info(ctx, "keyspace").Result()
	var stats []redisDBStat
	if infoErr == nil {
		stats = parseRedisKeyspace(info)
	}
	fmt.Println("键空间概况：")
	if infoErr != nil {
		fmt.Printf("  （读取失败，INFO 可能被禁用：%v；下面只显示当前 DB）\n", infoErr)
	} else if len(stats) == 0 {
		fmt.Println("  （所有 DB 都是空的）")
	}
	for _, s := range stats {
		mark := ""
		if s.DB == cfg.RedisDB {
			mark = "（当前）"
		}
		fmt.Printf("  DB %d：%s 个键，其中 %s 个设了过期时间%s\n",
			s.DB, formatRows(&s.Keys), formatRows(&s.Expires), mark)
	}

	total, err := client.DBSize(ctx).Result()
	if err != nil {
		return nil, wrapListError(err)
	}
	if total == 0 {
		fmt.Printf("\n当前 DB %d 是空的，没有键可看。\n", cfg.RedisDB)
		return nil, nil
	}
	sampleCap := cfg.listLimit()
	if sampleCap > 20 {
		sampleCap = 20
	}
	keys, err := scanSampleKeys(ctx, client, sampleCap)
	if err != nil {
		return nil, wrapListError(err)
	}
	fmt.Printf("\n当前 DB %d 共 %s 个键，示例（最多 %d 个，用 SCAN 采样，不阻塞服务端）：\n",
		cfg.RedisDB, formatRows(&total), sampleCap)
	types := keyTypes(ctx, client, keys)
	for i, k := range keys {
		if types[i] != "" {
			fmt.Printf("  %d) %s（%s）\n", i+1, k, types[i])
		} else {
			fmt.Printf("  %d) %s\n", i+1, k)
		}
	}
	return keys, nil
}

// scanSampleKeys 用 SCAN 游标采样最多 cap 个键，避免 KEYS 命令阻塞服务端。
func scanSampleKeys(ctx context.Context, client *redis.Client, cap int) ([]string, error) {
	var keys []string
	seen := map[string]bool{}
	var cursor uint64
	for iter := 0; iter < 50 && len(keys) < cap; iter++ {
		batch, next, err := client.Scan(ctx, cursor, "*", 100).Result()
		if err != nil {
			return nil, err
		}
		for _, k := range batch {
			if !seen[k] && len(keys) < cap {
				seen[k] = true
				keys = append(keys, k)
			}
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}
	sort.Strings(keys)
	return keys, nil
}

func keyTypes(ctx context.Context, client *redis.Client, keys []string) []string {
	types := make([]string, len(keys))
	if len(keys) == 0 {
		return types
	}
	pipe := client.Pipeline()
	cmds := make([]*redis.StatusCmd, len(keys))
	for i, k := range keys {
		cmds[i] = pipe.Type(ctx, k)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return types
	}
	for i, cmd := range cmds {
		types[i] = cmd.Val()
	}
	return types
}
