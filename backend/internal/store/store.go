// Package store 提供 JobLens 元数据的 SQLite 存储层。
// 表结构与方法语义原样移植自 legacy Python（backend/db/monitor_db.py、
// backend/auth/state.py、backend/auth/passwd.py），DB 文件与 Python 端双向互操作。
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/base64"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // 纯 Go SQLite 驱动
)

//go:embed schema.sql
var schemaSQL string

// Store 是 JobLens 元数据存储，并发安全。
type Store struct {
	db   *sql.DB
	path string
	now  func() time.Time // 时间接缝：默认 time.Now，测试注入固定时钟
}

// Open 打开（或创建）DB 并应用 schema 与旧库迁移。
// pragma 与 Python 端对齐：WAL + busy_timeout + foreign_keys。
func Open(path string) (*Store, error) {
	dsn := (&url.URL{
		Scheme:   "file",
		OmitHost: true,
		Path:     path,
		RawQuery: "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
	}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(4)
	s := &Store{db: db, path: path, now: time.Now}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close 关闭底层连接池。
func (s *Store) Close() error { return s.db.Close() }

// Ping 检查 SQLite 连接可用（就绪探针使用）。
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("store not initialized")
	}
	return s.db.PingContext(ctx)
}

// migrate 应用 schema 并对旧库补迁移列。
// 顺序对照 Python「建表 → 迁移列 → 建索引」：先迁移列（表不存在则跳过，
// 由 schema.sql 建全量列），再执行 schema.sql（旧表 CREATE IF NOT EXISTS 为
// no-op，此时迁移列已补齐、索引可安全创建）。
func (s *Store) migrate() error {
	if err := s.migrateRecordColumns(); err != nil {
		return err
	}
	if err := s.migrateAgentTokenAdminColumn(); err != nil {
		return err
	}
	if _, err := s.db.Exec(schemaSQL); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	return nil
}

// migrateRecordColumns 对照 Python _initialize_database 的自动迁移：
// 旧库 job_monitor_records 缺 cluster_name / user_groups 列时 ALTER 补齐。
// 表不存在（全新库）时无需迁移。
func (s *Store) migrateRecordColumns() error {
	rows, err := s.db.Query(`PRAGMA table_info(job_monitor_records)`)
	if err != nil {
		return fmt.Errorf("read table_info: %w", err)
	}
	defer rows.Close()
	hasCluster, hasGroups, hasNote, hasArchived, colCount := false, false, false, false, 0
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return err
		}
		colCount++
		switch name {
		case "cluster_name":
			hasCluster = true
		case "user_groups":
			hasGroups = true
		case "note":
			hasNote = true
		case "archived":
			hasArchived = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if colCount == 0 {
		return nil // 表尚不存在，schema.sql 将建全量列
	}
	if !hasCluster {
		if _, err := s.db.Exec(`ALTER TABLE job_monitor_records ADD COLUMN cluster_name TEXT`); err != nil {
			return fmt.Errorf("migrate cluster_name: %w", err)
		}
	}
	if !hasGroups {
		if _, err := s.db.Exec(`ALTER TABLE job_monitor_records ADD COLUMN user_groups TEXT DEFAULT ''`); err != nil {
			return fmt.Errorf("migrate user_groups: %w", err)
		}
	}
	if !hasNote {
		if _, err := s.db.Exec(`ALTER TABLE job_monitor_records ADD COLUMN note TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("migrate note: %w", err)
		}
	}
	if !hasArchived {
		if _, err := s.db.Exec(`ALTER TABLE job_monitor_records ADD COLUMN archived INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("migrate archived: %w", err)
		}
	}
	return nil
}

// migrateAgentTokenAdminColumn 旧库 agent_tokens 缺 is_admin 列时 ALTER 补齐，
// 旧行默认 0（非管理员）；表不存在（全新库）时由 schema.sql 建全量列。
func (s *Store) migrateAgentTokenAdminColumn() error {
	rows, err := s.db.Query(`PRAGMA table_info(agent_tokens)`)
	if err != nil {
		return fmt.Errorf("read table_info: %w", err)
	}
	defer rows.Close()
	hasAdmin := false
	colCount := 0
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return err
		}
		colCount++
		if name == "is_admin" {
			hasAdmin = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if colCount == 0 || hasAdmin {
		return nil
	}
	if _, err := s.db.Exec(`ALTER TABLE agent_tokens ADD COLUMN is_admin INTEGER NOT NULL DEFAULT 0`); err != nil {
		return fmt.Errorf("migrate is_admin: %w", err)
	}
	return nil
}

// immTx 在单个连接上以 BEGIN IMMEDIATE 事务执行 fn（写路径统一入口，
// 对照 Python 的 BEGIN IMMEDIATE 用法；fn 内所有操作必须用传入的 conn）。
// fn 返回错误时回滚并透传错误。
func (s *Store) immTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close() //nolint:errcheck // 关闭错误不影响主流程
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin immediate: %w", err)
	}
	if err := fn(conn); err != nil {
		// ctx 可能已取消，回滚必须用独立 ctx 保证执行
		if _, rbErr := conn.ExecContext(context.Background(), "ROLLBACK"); rbErr != nil {
			return fmt.Errorf("tx body: %w (rollback: %v)", err, rbErr)
		}
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// pythonISO 生成与 Python datetime.now(timezone.utc).isoformat() 同族格式的时间串
// （微秒截断、UTC 时输出 +00:00 后缀）。尾随零形式存在差异：Python 微秒非零时
// 输出定长 6 位（.500000），本实现按 Go 惯例去尾随零——但两者字典序 = 时间序的
// 比较语义跨端等价，expires_at 的字符串比较（> / =）不受影响。
func pythonISO(t time.Time) string {
	return t.Truncate(time.Microsecond).UTC().
		Format("2006-01-02T15:04:05.999999-07:00")
}

// unixSeconds 对照 Python datetime.timestamp()：unix 秒（float）。
func unixSeconds(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

// tokenURLSafe 对照 Python secrets.token_urlsafe(n)：n 个随机字节的
// URL-safe base64（无填充）。
func tokenURLSafe(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read random: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// canonicalUserGroups 对照 Python _canonical_user_groups：
// 与 json.dumps(sorted(dict.fromkeys(groups))) 的输出逐字节一致
// （ensure_ascii=True、", " 分隔）。user_groups 列的跨端复用查重依赖该编码，
// 差一个字符即断裂，故不使用 encoding/json（其无空格、不转义非 ASCII）。
func canonicalUserGroups(groups []string) string {
	seen := make(map[string]struct{}, len(groups))
	uniq := make([]string, 0, len(groups))
	for _, g := range groups {
		if _, ok := seen[g]; !ok {
			seen[g] = struct{}{}
			uniq = append(uniq, g)
		}
	}
	// Go sort.Strings 按 UTF-8 字节序，与 Python 按码点排序结果一致
	sort.Strings(uniq)
	parts := make([]string, len(uniq))
	for i, g := range uniq {
		parts[i] = pythonJSONString(g)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// pythonJSONString 复刻 Python json.encoder.encode_basestring_ascii：
// 可打印 ASCII（0x20-0x7e）原样（" 与 \ 除外），\b\t\n\f\r 短转义，
// 其余码点转 \uXXXX（小写 hex），BMP 外码点转 UTF-16 代理对（两个 \uXXXX）。
func pythonJSONString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r >= 0x20 && r <= 0x7e {
				b.WriteRune(r)
				continue
			}
			if r <= 0xFFFF {
				fmt.Fprintf(&b, `\u%04x`, r)
				continue
			}
			v := r - 0x10000
			fmt.Fprintf(&b, `\u%04x\u%04x`,
				0xD800|((v>>10)&0x3FF), 0xDC00|(v&0x3FF))
		}
	}
	b.WriteByte('"')
	return b.String()
}

// scanner 统一 *sql.Row / *sql.Rows 的扫描接口。
type scanner interface {
	Scan(dest ...any) error
}
