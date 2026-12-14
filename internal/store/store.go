// Package store persists users, keys and the usage log in SQLite.
package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS users (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL UNIQUE,
  disabled INTEGER NOT NULL DEFAULT 0,
  expires_at INTEGER,
  models TEXT NOT NULL DEFAULT '',
  budget_usd REAL NOT NULL DEFAULT 0,
  budget_period TEXT NOT NULL DEFAULT '',
  token_limit INTEGER NOT NULL DEFAULT 0,
  token_period TEXT NOT NULL DEFAULT '',
  rpm INTEGER NOT NULL DEFAULT 0,
  max_concurrent INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS keys (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id INTEGER NOT NULL REFERENCES users(id),
  hash TEXT NOT NULL UNIQUE,
  prefix TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  revoked_at INTEGER
);
CREATE TABLE IF NOT EXISTS usage (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts INTEGER NOT NULL,
  user_id INTEGER NOT NULL,
  key_id INTEGER NOT NULL,
  provider TEXT NOT NULL,
  model TEXT NOT NULL,
  wire TEXT NOT NULL,
  path TEXT NOT NULL,
  status INTEGER NOT NULL,
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  cost_usd REAL NOT NULL DEFAULT 0,
  latency_ms INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS usage_user_ts ON usage(user_id, ts);
`

// Open opens (creating if needed) the database at path.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// User is a gateway user with limits.
type User struct {
	ID            int64
	Name          string
	Disabled      bool
	ExpiresAt     time.Time // zero = never
	Models        []string  // allowlist globs; empty = none
	BudgetUSD     float64   // 0 = unlimited
	BudgetPeriod  string    // day|week|month|total
	TokenLimit    int64     // 0 = unlimited
	TokenPeriod   string
	RPM           int // 0 = unlimited
	MaxConcurrent int // 0 = unlimited
	CreatedAt     time.Time
}

const userCols = `id,name,disabled,expires_at,models,budget_usd,budget_period,token_limit,token_period,rpm,max_concurrent,created_at`

type scanner interface{ Scan(...any) error }

func scanUser(r scanner) (*User, error) {
	var u User
	var exp sql.NullInt64
	var models string
	var created int64
	var dis int
	if err := r.Scan(&u.ID, &u.Name, &dis, &exp, &models, &u.BudgetUSD, &u.BudgetPeriod, &u.TokenLimit, &u.TokenPeriod, &u.RPM, &u.MaxConcurrent, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	u.Disabled = dis != 0
	if exp.Valid {
		u.ExpiresAt = time.Unix(exp.Int64, 0).UTC()
	}
	for _, m := range strings.Split(models, ",") {
		if m = strings.TrimSpace(m); m != "" {
			u.Models = append(u.Models, m)
		}
	}
	u.CreatedAt = time.Unix(created, 0).UTC()
	return &u, nil
}

// ValidPeriod reports whether p is a known period ("" allowed).
func ValidPeriod(p string) bool {
	switch p {
	case "", "day", "week", "month", "total":
		return true
	}
	return false
}

func (u *User) check() error {
	if strings.TrimSpace(u.Name) == "" {
		return errors.New("user name required")
	}
	if !ValidPeriod(u.BudgetPeriod) || !ValidPeriod(u.TokenPeriod) {
		return errors.New("period must be day|week|month|total")
	}
	if u.BudgetUSD > 0 && u.BudgetPeriod == "" {
		return errors.New("budget requires a period")
	}
	if u.TokenLimit > 0 && u.TokenPeriod == "" {
		return errors.New("token limit requires a period")
	}
	return nil
}

func expArg(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

// CreateUser inserts u and sets its ID.
func (s *Store) CreateUser(u *User) error {
	if err := u.check(); err != nil {
		return err
	}
	u.CreatedAt = time.Now().UTC()
	res, err := s.db.Exec(`INSERT INTO users(name,disabled,expires_at,models,budget_usd,budget_period,token_limit,token_period,rpm,max_concurrent,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		u.Name, b2i(u.Disabled), expArg(u.ExpiresAt), strings.Join(u.Models, ","), u.BudgetUSD, u.BudgetPeriod, u.TokenLimit, u.TokenPeriod, u.RPM, u.MaxConcurrent, u.CreatedAt.Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return fmt.Errorf("user %q already exists", u.Name)
		}
		return err
	}
	u.ID, _ = res.LastInsertId()
	return nil
}

// UpdateUser writes all mutable fields of u (matched by ID).
func (s *Store) UpdateUser(u *User) error {
	if err := u.check(); err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE users SET disabled=?,expires_at=?,models=?,budget_usd=?,budget_period=?,token_limit=?,token_period=?,rpm=?,max_concurrent=? WHERE id=?`,
		b2i(u.Disabled), expArg(u.ExpiresAt), strings.Join(u.Models, ","), u.BudgetUSD, u.BudgetPeriod, u.TokenLimit, u.TokenPeriod, u.RPM, u.MaxConcurrent, u.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Store) GetUserByName(name string) (*User, error) {
	return scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE name=?`, name))
}

func (s *Store) GetUser(id int64) (*User, error) {
	return scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id=?`, id))
}

func (s *Store) ListUsers() ([]*User, error) {
	rows, err := s.db.Query(`SELECT ` + userCols + ` FROM users ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// Key is a stored key (never the plaintext).
type Key struct {
	ID        int64
	UserID    int64
	Prefix    string
	CreatedAt time.Time
	RevokedAt time.Time
}

// HashKey returns the hex SHA-256 of a plaintext key.
func HashKey(plain string) string {
	h := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(h[:])
}

// NewKey creates a key for the user and returns the plaintext (only time it is available).
func (s *Store) NewKey(userID int64) (plain string, key *Key, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return
	}
	plain = "ap-" + base64.RawURLEncoding.EncodeToString(b)
	k := &Key{UserID: userID, Prefix: plain[:9], CreatedAt: time.Now().UTC()}
	res, err := s.db.Exec(`INSERT INTO keys(user_id,hash,prefix,created_at) VALUES(?,?,?,?)`, userID, HashKey(plain), k.Prefix, k.CreatedAt.Unix())
	if err != nil {
		return "", nil, err
	}
	k.ID, _ = res.LastInsertId()
	return plain, k, nil
}

// RevokeKey marks a key revoked. Revoking twice is not an error.
func (s *Store) RevokeKey(id int64) error {
	res, err := s.db.Exec(`UPDATE keys SET revoked_at=COALESCE(revoked_at,?) WHERE id=?`, time.Now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListKeys lists keys of a user (all users if userID is 0).
func (s *Store) ListKeys(userID int64) ([]*Key, error) {
	rows, err := s.db.Query(`SELECT id,user_id,prefix,created_at,revoked_at FROM keys WHERE (?=0 OR user_id=?) ORDER BY id`, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Key
	for rows.Next() {
		var k Key
		var c int64
		var r sql.NullInt64
		if err := rows.Scan(&k.ID, &k.UserID, &k.Prefix, &c, &r); err != nil {
			return nil, err
		}
		k.CreatedAt = time.Unix(c, 0).UTC()
		if r.Valid {
			k.RevokedAt = time.Unix(r.Int64, 0).UTC()
		}
		out = append(out, &k)
	}
	return out, rows.Err()
}

// LookupKey finds the user and key for a plaintext key. Revoked keys are not found.
func (s *Store) LookupKey(plain string) (*User, *Key, error) {
	var k Key
	var c int64
	err := s.db.QueryRow(`SELECT id,user_id,prefix,created_at FROM keys WHERE hash=? AND revoked_at IS NULL`, HashKey(plain)).Scan(&k.ID, &k.UserID, &k.Prefix, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	k.CreatedAt = time.Unix(c, 0).UTC()
	u, err := s.GetUser(k.UserID)
	if err != nil {
		return nil, nil, err
	}
	return u, &k, nil
}

// Usage is one usage log row.
type Usage struct {
	Time             time.Time
	UserID, KeyID    int64
	Provider, Model  string
	Wire, Path       string
	Status           int
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostUSD          float64
	LatencyMS        int64
	Error            string
}

func (s *Store) InsertUsage(u *Usage) error {
	if u.Time.IsZero() {
		u.Time = time.Now().UTC()
	}
	_, err := s.db.Exec(`INSERT INTO usage(ts,user_id,key_id,provider,model,wire,path,status,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,cost_usd,latency_ms,error) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		u.Time.Unix(), u.UserID, u.KeyID, u.Provider, u.Model, u.Wire, u.Path, u.Status, u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.CostUSD, u.LatencyMS, u.Error)
	return err
}

// ListUsage returns usage rows for a user, oldest first (used by tests and debugging).
func (s *Store) ListUsage(userID int64) ([]Usage, error) {
	rows, err := s.db.Query(`SELECT ts,user_id,key_id,provider,model,wire,path,status,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,cost_usd,latency_ms,error FROM usage WHERE (?=0 OR user_id=?) ORDER BY id`, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Usage
	for rows.Next() {
		var u Usage
		var ts int64
		if err := rows.Scan(&ts, &u.UserID, &u.KeyID, &u.Provider, &u.Model, &u.Wire, &u.Path, &u.Status, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens, &u.CostUSD, &u.LatencyMS, &u.Error); err != nil {
			return nil, err
		}
		u.Time = time.Unix(ts, 0).UTC()
		out = append(out, u)
	}
	return out, rows.Err()
}

// PeriodStart returns the start of the calendar UTC period containing now.
// "total" returns the zero time.
func PeriodStart(period string, now time.Time) time.Time {
	n := now.UTC()
	d := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
	switch period {
	case "day":
		return d
	case "week":
		off := (int(d.Weekday()) + 6) % 7 // Monday = 0
		return d.AddDate(0, 0, -off)
	case "month":
		return time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, time.UTC)
	}
	return time.Time{}
}

// Spent sums cost and tokens (all four kinds) for a user since t (zero = all time).
func (s *Store) Spent(userID int64, since time.Time) (costUSD float64, tokens int64, err error) {
	var ts int64
	if !since.IsZero() {
		ts = since.Unix()
	}
	err = s.db.QueryRow(`SELECT COALESCE(SUM(cost_usd),0), COALESCE(SUM(input_tokens+output_tokens+cache_read_tokens+cache_write_tokens),0) FROM usage WHERE user_id=? AND ts>=?`, userID, ts).Scan(&costUSD, &tokens)
	return
}

// ReportRow is one aggregated usage line.
type ReportRow struct {
	Group            string
	Requests         int64
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostUSD          float64
}

// Report aggregates usage by "user", "model" or "day", optionally for one user and since a time.
func (s *Store) Report(by string, userID int64, since time.Time) ([]ReportRow, error) {
	var expr string
	switch by {
	case "", "user":
		expr = `(SELECT name FROM users WHERE users.id=usage.user_id)`
	case "model":
		expr = `model`
	case "day":
		expr = `strftime('%Y-%m-%d', ts, 'unixepoch')`
	default:
		return nil, fmt.Errorf("unknown grouping %q (user|model|day)", by)
	}
	var ts int64
	if !since.IsZero() {
		ts = since.Unix()
	}
	rows, err := s.db.Query(`SELECT `+expr+` AS g, COUNT(*), SUM(input_tokens), SUM(output_tokens), SUM(cache_read_tokens), SUM(cache_write_tokens), SUM(cost_usd) FROM usage WHERE (?=0 OR user_id=?) AND ts>=? GROUP BY g ORDER BY g`, userID, userID, ts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReportRow
	for rows.Next() {
		var r ReportRow
		var g sql.NullString
		if err := rows.Scan(&g, &r.Requests, &r.InputTokens, &r.OutputTokens, &r.CacheReadTokens, &r.CacheWriteTokens, &r.CostUSD); err != nil {
			return nil, err
		}
		r.Group = g.String
		out = append(out, r)
	}
	return out, rows.Err()
}

// RecentUsage returns the newest usage rows, newest first.
func (s *Store) RecentUsage(limit int) ([]Usage, error) {
	rows, err := s.db.Query(`SELECT ts,user_id,key_id,provider,model,wire,path,status,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,cost_usd,latency_ms,error FROM usage ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Usage
	for rows.Next() {
		var u Usage
		var ts int64
		if err := rows.Scan(&ts, &u.UserID, &u.KeyID, &u.Provider, &u.Model, &u.Wire, &u.Path, &u.Status, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens, &u.CostUSD, &u.LatencyMS, &u.Error); err != nil {
			return nil, err
		}
		u.Time = time.Unix(ts, 0).UTC()
		out = append(out, u)
	}
	return out, rows.Err()
}
