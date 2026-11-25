package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // 驱动通过 init() 自注册进 database/sql

	"github.com/125487684/box4chat/llm"
)

// Store 是 SQLite持久化层，全部数据访问收口于此；
// 调用方不感知 SQL 与驱动细节
type Store struct {
	db *sql.DB
}

// Open 打开数据库文件（必要时创建）并初始化表结构
// DSN 里的 _pragma 让每个连接自动开启外键约束——database/sql 用连接池，
// PRAGMA 必须随连接建立而不是事后执行，否则部分连接会漏开。
func Open(path string) (*Store, error) {
	// busy_timeout：写锁被占时等待而非立即报 SQLITE_BUSY（毫秒）
	// MaxOpenConns(1)：整个应用串行化访问。SQLite 是单写者模型，
	// 多连接并发写只会互相锁死等待；单连接队列反而简单可靠
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

// Close 释放数据库连接
func (s *Store) Close() error { return s.db.Close() }

// migrate 建表建索引
func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS conversations(
			id			TEXT PRIMARY KEY,
			created_at	INTEGER NOT NULL,
			user_id		TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS messages (
			seq				INTEGER PRIMARY KEY AUTOINCREMENT,
			conversation_id	TEXT NOT NULL REFERENCES conversations(id),
			role			TEXT NOT NULL,
			content			TEXT NOT NULL,
			created_at		INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_conv ON messages (conversation_id)`,
		`CREATE TABLE IF NOT EXISTS config (
			k	TEXT PRIMARY KEY,
			v	TEXT NOT NULL
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("exec %q: %w", stmt[:30], err)
		}
	}
	return nil
}

// SaveMessage 在事务内追加一条消息，会话记录不存在时先创建
// append-only 消息只 INSERT 不 UPDATE，顺序由自增 seq 保证
func (s *Store) SaveMessage(sessionID string, msg llm.Message) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() // Commit 成功后 Rollback 是无害空操作，作为兜底惯例保留

	// 使用标准 SQL 的查询和条件插入
	var one int
	err = tx.QueryRow(`SELECT 1 FROM conversations WHERE id = ?`, sessionID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err = tx.Exec(
			`INSERT INTO conversations (id, created_at, user_id) VALUES (?, ?, '')`,
			sessionID, time.Now().Unix(),
		); err != nil {
			return fmt.Errorf("insert conversation: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("check conversation: %w", err)
	}

	_, err = tx.Exec(
		`INSERT INTO messages (conversation_id, role, content, created_at) VALUES (?, ?, ?, ?)`,
		sessionID, msg.Role, msg.Content, time.Now().Unix(),
	)
	if err != nil {
		return fmt.Errorf("insert message: %w", err)
	}
	return tx.Commit()
}

// LoadSession 按对话发生顺序返回会话的全部消息，不存在时返回nil
func (s *Store) LoadSession(id string) ([]llm.Message, error) {
	rows, err := s.db.Query(
		`SELECT role, content FROM messages WHERE conversation_id = ? ORDER BY seq`, id,
	)
	if err != nil {
		return nil, fmt.Errorf("query messages: %w", err)
	}
	defer rows.Close()

	var msgs []llm.Message
	for rows.Next() {
		var m llm.Message
		if err := rows.Scan(&m.Role, &m.Content); err != nil {
			return nil, fmt.Errorf("scan message: %w", err)
		}
		msgs = append(msgs, m)
	}
	return msgs, rows.Err()
}

// SessionInfo 是会话列表项的元信息
type SessionInfo struct {
	ID        string `json:"id"`
	CreatedAt int64  `json:"createdAt"`
	Title     string `json:"title"` // 一般使用首条用户信息
	MsgCount  int    `json:"msgCount"`
}

// ListSessions 按创建时间倒序返回全部会话
// 标题使用会话的首条用户消息，条数由 JOIN 统计
func (s *Store) ListSessions() ([]SessionInfo, error) {
	rows, err := s.db.Query(`
		SELECT c.id, c.created_at, COUNT(m.seq),
			COALESCE((SELECT content FROM messages
				WHERE conversation_id = c.id AND role = 'user' ORDER BY seq LIMIT 1), '')
		FROM conversations c
		LEFT JOIN messages m ON m.conversation_id = c.id
		GROUP BY c.id
		ORDER BY c.created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("query sessions: %w", err)
	}
	defer rows.Close()

	var list []SessionInfo
	for rows.Next() {
		var si SessionInfo
		if err := rows.Scan(&si.ID, &si.CreatedAt, &si.MsgCount, &si.Title); err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		list = append(list, si)
	}
	return list, rows.Err()
}

// SetConfig 写入一条配置
func (s *Store) SetConfig(key, value string) error {
	res, err := s.db.Exec(`UPDATE config SET v = ? WHERE k = ?`, value, key)
	if err != nil {
		return fmt.Errorf("update config: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err = s.db.Exec(`INSERT INTO config (k, v) VALUES (?, ?)`, key, value); err != nil {
			return fmt.Errorf("insert config: %w", err)
		}
	}
	return nil
}

// Config 读取一条配置，不存在时返回空串
func (s *Store) Config(key string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT v FROM config WHERE k = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("query config: %w", err)
	}
	return v, nil
}
