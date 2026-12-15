package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"
)

// prompter 负责交互式提问。密码在终端里隐藏输入，非终端（管道）时按行读取。
type prompter struct {
	r   *bufio.Reader
	tty bool
}

// readLine 读一行并去掉首尾空白；EOF 且无内容时返回错误。
func (p *prompter) readLine() (string, error) {
	line, err := p.r.ReadString('\n')
	line = strings.TrimSpace(line)
	if err != nil && line == "" {
		return "", fmt.Errorf("输入中断（%v）", err)
	}
	return line, nil
}

// ask 提问，def 非空时作为回车默认值展示。
func (p *prompter) ask(label, def string) (string, error) {
	if def != "" {
		fmt.Printf("%s [%s]: ", label, def)
	} else {
		fmt.Printf("%s: ", label)
	}
	v, err := p.readLine()
	if err != nil {
		return "", err
	}
	if v == "" {
		return def, nil
	}
	return v, nil
}

// askPassword 隐藏输入密码；label 不带冒号，内部补上。
func (p *prompter) askPassword(label string) (string, error) {
	fmt.Printf("%s: ", label)
	if p.tty {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Println()
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	return p.readLine()
}

// askYesNo 问是/否，def 是回车默认值。
func (p *prompter) askYesNo(label string, def bool) (bool, error) {
	suffix := "[y/N]"
	if def {
		suffix = "[Y/n]"
	}
	for {
		fmt.Printf("%s %s: ", label, suffix)
		v, err := p.readLine()
		if err != nil {
			return def, err
		}
		switch strings.ToLower(v) {
		case "":
			return def, nil
		case "y", "yes", "是", "好":
			return true, nil
		case "n", "no", "否", "不":
			return false, nil
		default:
			fmt.Println("请输入 y 或 n。")
		}
	}
}

// promptConfig 走一遍交互向导，seed 提供默认值（来自命令行或上一轮输入）。
func (p *prompter) promptConfig(seed Config) (*Config, error) {
	cfg := &Config{
		Timeout:    seed.Timeout,
		NoTCPCheck: seed.NoTCPCheck,
		ListLimit:  seed.ListLimit,
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 5 * time.Second
	}
	if cfg.ListLimit == 0 {
		cfg.ListLimit = 100
	}

	// 1. 数据库类型
	fmt.Println("请选择数据库类型：")
	fmt.Println("  1) MySQL")
	fmt.Println("  2) PostgreSQL")
	fmt.Println("  3) ClickHouse")
	fmt.Println("  4) Redis")
	defType := "1"
	if seed.Type != "" {
		defType = string(seed.Type)
	}
	for {
		v, err := p.ask("请输入序号或名称", defType)
		if err != nil {
			return nil, err
		}
		if t, ok := parseType(v); ok {
			cfg.Type = t
			break
		}
		fmt.Println("不支持的类型，请输入 1-4 或 mysql / pgsql / clickhouse / redis。")
	}
	sameType := seed.Type == cfg.Type

	// ClickHouse 先问协议，决定默认端口。
	cfg.CHProtocol = "native"
	if cfg.Type == TypeClickHouse {
		defProto := "native"
		if sameType && seed.CHProtocol != "" {
			defProto = seed.CHProtocol
		}
		for {
			v, err := p.ask("ClickHouse 协议（native 原生 / http）", defProto)
			if err != nil {
				return nil, err
			}
			v = strings.ToLower(v)
			if v == "native" || v == "http" {
				cfg.CHProtocol = v
				break
			}
			fmt.Println("请输入 native 或 http。")
		}
	}

	defPort, defUser, defDB := defaultsFor(cfg.Type, cfg.CHProtocol)
	// 同类型沿用 seed 的值作默认；换了类型只沿用主机（常是同一台服务器）。
	hostDef := seed.Host
	if hostDef == "" {
		hostDef = "127.0.0.1"
	}
	portDef, userDef, dbDef := defPort, defUser, defDB
	redisDBDef := 0
	if sameType {
		if seed.Port != 0 {
			portDef = seed.Port
		}
		if seed.User != "" {
			userDef = seed.User
		}
		if seed.Database != "" {
			dbDef = seed.Database
		}
		redisDBDef = seed.RedisDB
	}

	// 2. 主机
	for {
		v, err := p.ask("主机地址（IP 或域名）", hostDef)
		if err != nil {
			return nil, err
		}
		if err := validateHost(v); err != nil {
			fmt.Println(err)
			continue
		}
		cfg.Host = v
		break
	}

	// 3. 端口
	for {
		v, err := p.ask("端口", strconv.Itoa(portDef))
		if err != nil {
			return nil, err
		}
		n, convErr := strconv.Atoi(v)
		if convErr != nil || n < 1 || n > 65535 {
			fmt.Println("端口必须是 1-65535 的数字。")
			continue
		}
		cfg.Port = n
		break
	}

	// 4. 用户名
	if cfg.Type == TypeRedis {
		v, err := p.ask("用户名（Redis ACL 用户，无则直接回车）", userDef)
		if err != nil {
			return nil, err
		}
		// 回车且默认值非空时 ask 会返回默认值；想清空可输入单个 -
		if v == "-" {
			v = ""
		}
		cfg.User = v
	} else {
		v, err := p.ask("用户名", userDef)
		if err != nil {
			return nil, err
		}
		cfg.User = v
	}

	// 5. 密码（隐藏输入）
	pw, err := p.askPassword("密码（输入不回显，无密码直接回车）")
	if err != nil {
		return nil, err
	}
	cfg.Password = pw

	// 6. 数据库名 / Redis DB 编号
	if cfg.Type == TypeRedis {
		for {
			v, err := p.ask("Redis DB 编号", strconv.Itoa(redisDBDef))
			if err != nil {
				return nil, err
			}
			n, convErr := strconv.Atoi(v)
			if convErr != nil || n < 0 {
				fmt.Println("DB 编号必须是非负整数。")
				continue
			}
			cfg.RedisDB = n
			break
		}
	} else {
		label := "数据库名"
		if cfg.Type == TypeMySQL {
			label = "数据库名（可空，留空只测能否登录服务器）"
		}
		v, err := p.ask(label, dbDef)
		if err != nil {
			return nil, err
		}
		if v == "-" {
			v = ""
		}
		cfg.Database = v
	}

	// 7. TLS
	tlsDef := sameType && seed.TLS
	useTLS, err := p.askYesNo("是否启用 TLS？", tlsDef)
	if err != nil {
		return nil, err
	}
	cfg.TLS = useTLS
	if useTLS {
		skip, err := p.askYesNo("是否跳过证书校验（自签名证书时选是）？", sameType && seed.TLSSkipVerify)
		if err != nil {
			return nil, err
		}
		cfg.TLSSkipVerify = skip
	}

	return cfg, nil
}
