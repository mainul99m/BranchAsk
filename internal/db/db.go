package db

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"branchask/internal/config"
	"branchask/internal/model"
)

const (
	sessionTTL      = 7 * 24 * time.Hour
	InviteTokenTTL  = 7 * 24 * time.Hour
	ResetTokenTTL   = 1 * time.Hour
	slugAlphabet    = "abcdefghijkmnpqrstuvwxyz23456789"
	slugLength      = 8
	maxSlugAttempts = 10
)

var (
	ErrNotFound         = errors.New("record not found")
	ErrDuplicateEmail   = errors.New("a user with this email already exists")
	ErrUserLimitReached = errors.New("maximum user limit reached")
	ErrSetupAlreadyDone = errors.New("initial admin account already exists")
	ErrInvalidToken     = errors.New("token is invalid or expired")
	ErrLastAdmin        = errors.New("at least one admin must remain")
	ErrCannotShareOwner = errors.New("survey owner already has full access")
	ErrInvalidPerm      = errors.New("invalid share permission")
)

// Store wraps the SQLite database connection and queries.
type Store struct {
	DB       *sql.DB
	MaxUsers int
}

// SetMaxUsers sets the enforced workspace user cap (clamped to 1..100).
func (s *Store) SetMaxUsers(n int) {
	s.MaxUsers = config.ClampMaxUsers(n)
}

// Open opens the SQLite database, applies PRAGMAs, and runs schema migrations.
func Open(dbPath string) (*Store, error) {
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		dir := filepath.Dir(dbPath)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db directory: %w", err)
		}
	}

	sqldb, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	// Single connection keeps RAM minimal and serializes SQLite writes cleanly.
	sqldb.SetMaxOpenConns(1)
	sqldb.SetMaxIdleConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA synchronous=NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := sqldb.Exec(p); err != nil {
			_ = sqldb.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}

	store := &Store{DB: sqldb, MaxUsers: config.DefaultMaxUsers}
	if err := store.migrate(); err != nil {
		_ = sqldb.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return store, nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	return s.DB.Close()
}

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	email TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL DEFAULT '',
	password_hash TEXT NOT NULL,
	role TEXT NOT NULL CHECK (role IN ('admin', 'member')),
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS sessions (
	token TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL,
	csrf_token TEXT NOT NULL,
	expires_at DATETIME NOT NULL,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);

CREATE TABLE IF NOT EXISTS surveys (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	slug TEXT NOT NULL UNIQUE,
	title TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	is_active INTEGER NOT NULL DEFAULT 1,
	schema_json TEXT NOT NULL,
	owner_id INTEGER,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	FOREIGN KEY (owner_id) REFERENCES users(id) ON DELETE SET NULL
);

CREATE TABLE IF NOT EXISTS responses (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	survey_id INTEGER NOT NULL,
	answers_json TEXT NOT NULL,
	submitted_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	FOREIGN KEY (survey_id) REFERENCES surveys(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_responses_survey_id ON responses(survey_id, id DESC);

CREATE TABLE IF NOT EXISTS survey_shares (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	survey_id INTEGER NOT NULL,
	user_id INTEGER NOT NULL,
	permission TEXT NOT NULL CHECK (permission IN ('responses_only', 'co_editor')),
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	UNIQUE(survey_id, user_id),
	FOREIGN KEY (survey_id) REFERENCES surveys(id) ON DELETE CASCADE,
	FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_survey_shares_user_id ON survey_shares(user_id);

CREATE TABLE IF NOT EXISTS app_settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS auth_tokens (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	token_hash TEXT NOT NULL UNIQUE,
	type TEXT NOT NULL CHECK (type IN ('invite', 'reset')),
	email TEXT NOT NULL,
	name TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member')),
	user_id INTEGER,
	expires_at DATETIME NOT NULL,
	used_at DATETIME,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_auth_tokens_type_email ON auth_tokens(type, email);
CREATE INDEX IF NOT EXISTS idx_auth_tokens_expires_at ON auth_tokens(expires_at);
`
	if _, err := s.DB.Exec(schema); err != nil {
		return err
	}

	// Idempotent upgrade: migrate legacy users role constraint ('admin','user') -> ('admin','member').
	var usersDDL string
	if err := s.DB.QueryRow(`SELECT COALESCE(sql, '') FROM sqlite_master WHERE type='table' AND name='users'`).Scan(&usersDDL); err != nil {
		return err
	}
	if strings.Contains(usersDDL, "'user'") && !strings.Contains(usersDDL, "'member'") {
		if err := s.migrateUsersRoleTable(); err != nil {
			return err
		}
	}

	// Idempotent upgrade: add users.name on existing DBs.
	userCols, err := s.tableColumns("users")
	if err != nil {
		return err
	}
	if !userCols["name"] {
		if _, err := s.DB.Exec(`ALTER TABLE users ADD COLUMN name TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}

	// Idempotent upgrade: rename surveys.created_by -> surveys.owner_id on legacy DBs.
	surveyCols, err := s.tableColumns("surveys")
	if err != nil {
		return err
	}
	if surveyCols["created_by"] && !surveyCols["owner_id"] {
		if _, err := s.DB.Exec(`ALTER TABLE surveys RENAME COLUMN created_by TO owner_id`); err != nil {
			return err
		}
	}
	if _, err := s.DB.Exec(`CREATE INDEX IF NOT EXISTS idx_surveys_owner_id ON surveys(owner_id)`); err != nil {
		return err
	}

	// Idempotent upgrade: add auth_tokens.role and auth_tokens.name on legacy DBs.
	tokenCols, err := s.tableColumns("auth_tokens")
	if err != nil {
		return err
	}
	if !tokenCols["role"] {
		if _, err := s.DB.Exec(`ALTER TABLE auth_tokens ADD COLUMN role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member'))`); err != nil {
			return err
		}
	}
	if !tokenCols["name"] {
		if _, err := s.DB.Exec(`ALTER TABLE auth_tokens ADD COLUMN name TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}

	return nil
}

func (s *Store) migrateUsersRoleTable() error {
	if _, err := s.DB.Exec(`PRAGMA foreign_keys=OFF;`); err != nil {
		return err
	}
	defer func() {
		_, _ = s.DB.Exec(`PRAGMA foreign_keys=ON;`)
	}()

	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	steps := []string{
		`CREATE TABLE users_new (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			email TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			role TEXT NOT NULL CHECK (role IN ('admin', 'member')),
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`INSERT INTO users_new (id, email, password_hash, role, created_at)
		 SELECT id, email, password_hash, CASE WHEN role = 'admin' THEN 'admin' ELSE 'member' END, created_at FROM users`,
		`DROP TABLE users`,
		`ALTER TABLE users_new RENAME TO users`,
	}
	for _, stmt := range steps {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) tableColumns(tableName string) (map[string]bool, error) {
	rows, err := s.DB.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, tableName))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

// UserCount returns the total number of registered users.
func (s *Store) UserCount() (int, error) {
	var count int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&count)
	return count, err
}

// AdminCount returns the total number of admin accounts.
func (s *Store) AdminCount() (int, error) {
	var count int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&count)
	return count, err
}

// CreateFirstAdmin creates the initial admin user if and only if 0 users exist.
func (s *Store) CreateFirstAdmin(email, name, passwordHash string) (model.User, error) {
	email = normalizeEmail(email)
	name = normalizeName(name)
	tx, err := s.DB.Begin()
	if err != nil {
		return model.User{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return model.User{}, err
	}
	if count > 0 {
		return model.User{}, ErrSetupAlreadyDone
	}

	res, err := tx.Exec(
		`INSERT INTO users (email, name, password_hash, role) VALUES (?, ?, ?, 'admin')`,
		email, name, passwordHash,
	)
	if err != nil {
		return model.User{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return model.User{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.User{}, err
	}
	return s.GetUserByID(id)
}

// CreateUser creates a new user while enforcing the configured MaxUsers cap.
func (s *Store) CreateUser(email, name, passwordHash, role string) (model.User, error) {
	email = normalizeEmail(email)
	name = normalizeName(name)
	role = model.NormalizeRole(role)
	limit := config.ClampMaxUsers(s.MaxUsers)

	tx, err := s.DB.Begin()
	if err != nil {
		return model.User{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return model.User{}, err
	}
	if count >= limit {
		return model.User{}, ErrUserLimitReached
	}

	var existing int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE email = ?`, email).Scan(&existing); err != nil {
		return model.User{}, err
	}
	if existing > 0 {
		return model.User{}, ErrDuplicateEmail
	}

	res, err := tx.Exec(
		`INSERT INTO users (email, name, password_hash, role) VALUES (?, ?, ?, ?)`,
		email, name, passwordHash, role,
	)
	if err != nil {
		if isUniqueConstraint(err) {
			return model.User{}, ErrDuplicateEmail
		}
		return model.User{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return model.User{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.User{}, err
	}
	return s.GetUserByID(id)
}

// ListUsers returns all users ordered by display name (falling back to email), then ID.
func (s *Store) ListUsers() ([]model.User, error) {
	rows, err := s.DB.Query(`
		SELECT id, email, name, password_hash, role, created_at
		FROM users
		ORDER BY LOWER(CASE WHEN NULLIF(TRIM(name), '') IS NOT NULL THEN TRIM(name) ELSE email END) ASC,
		         LOWER(email) ASC,
		         id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []model.User
	for rows.Next() {
		var u model.User
		if err := rows.Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.Role, &u.CreatedAt); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

// GetUserByEmail fetches a user by normalized email.
func (s *Store) GetUserByEmail(email string) (model.User, error) {
	email = normalizeEmail(email)
	var u model.User
	err := s.DB.QueryRow(
		`SELECT id, email, name, password_hash, role, created_at FROM users WHERE email = ?`,
		email,
	).Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.Role, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return model.User{}, ErrNotFound
	}
	return u, err
}

// GetUserByID fetches a user by ID.
func (s *Store) GetUserByID(id int64) (model.User, error) {
	var u model.User
	err := s.DB.QueryRow(
		`SELECT id, email, name, password_hash, role, created_at FROM users WHERE id = ?`,
		id,
	).Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.Role, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return model.User{}, ErrNotFound
	}
	return u, err
}

// UpdateUserName updates the optional display name for a user.
func (s *Store) UpdateUserName(id int64, name string) error {
	res, err := s.DB.Exec(`UPDATE users SET name = ? WHERE id = ?`, normalizeName(name), id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateUserRole promotes or demotes a user while ensuring at least one admin remains.
func (s *Store) UpdateUserRole(id int64, role string) error {
	role = model.NormalizeRole(role)
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var currentRole string
	err = tx.QueryRow(`SELECT role FROM users WHERE id = ?`, id).Scan(&currentRole)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	if currentRole == model.RoleAdmin && role != model.RoleAdmin {
		var adminCount int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&adminCount); err != nil {
			return err
		}
		if adminCount <= 1 {
			return ErrLastAdmin
		}
	}

	if _, err := tx.Exec(`UPDATE users SET role = ? WHERE id = ?`, role, id); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteUser removes a user by ID while ensuring at least one admin remains.
func (s *Store) DeleteUser(id int64) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var currentRole string
	err = tx.QueryRow(`SELECT role FROM users WHERE id = ?`, id).Scan(&currentRole)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	if currentRole == model.RoleAdmin {
		var adminCount int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&adminCount); err != nil {
			return err
		}
		if adminCount <= 1 {
			return ErrLastAdmin
		}
	}

	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM users WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteAccountWithDispositions deletes a user's account after deleting selected owned
// surveys and keeping remaining owned surveys with owner_id = NULL.
// Refuses to delete the last remaining admin.
func (s *Store) DeleteAccountWithDispositions(userID int64, deleteSurveyIDs []int64) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var currentRole string
	err = tx.QueryRow(`SELECT role FROM users WHERE id = ?`, userID).Scan(&currentRole)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	if currentRole == model.RoleAdmin {
		var adminCount int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&adminCount); err != nil {
			return err
		}
		if adminCount <= 1 {
			return ErrLastAdmin
		}
	}

	for _, sid := range deleteSurveyIDs {
		if _, err := tx.Exec(`DELETE FROM surveys WHERE id = ? AND owner_id = ?`, sid, userID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE surveys SET owner_id = NULL WHERE owner_id = ?`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM users WHERE id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// CreateSession inserts a new session and returns the session struct.
func (s *Store) CreateSession(userID int64) (model.Session, error) {
	_, _ = s.DB.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, time.Now().UTC())

	token, err := randomHex(32)
	if err != nil {
		return model.Session{}, err
	}
	csrf, err := randomHex(32)
	if err != nil {
		return model.Session{}, err
	}
	expiresAt := time.Now().UTC().Add(sessionTTL)

	_, err = s.DB.Exec(
		`INSERT INTO sessions (token, user_id, csrf_token, expires_at) VALUES (?, ?, ?, ?)`,
		token, userID, csrf, expiresAt,
	)
	if err != nil {
		return model.Session{}, err
	}
	return model.Session{
		Token:     token,
		UserID:    userID,
		CSRFToken: csrf,
		ExpiresAt: expiresAt,
	}, nil
}

// GetSessionWithUser retrieves a valid non-expired session and its user.
func (s *Store) GetSessionWithUser(token string) (model.Session, model.User, error) {
	if token == "" {
		return model.Session{}, model.User{}, ErrNotFound
	}
	var sess model.Session
	var user model.User
	err := s.DB.QueryRow(`
		SELECT s.token, s.user_id, s.csrf_token, s.expires_at,
		       u.id, u.email, u.name, u.password_hash, u.role, u.created_at
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token = ? AND s.expires_at > ?
	`, token, time.Now().UTC()).Scan(
		&sess.Token, &sess.UserID, &sess.CSRFToken, &sess.ExpiresAt,
		&user.ID, &user.Email, &user.Name, &user.PasswordHash, &user.Role, &user.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Session{}, model.User{}, ErrNotFound
	}
	return sess, user, err
}

// DeleteSession deletes a session token on logout.
func (s *Store) DeleteSession(token string) error {
	_, err := s.DB.Exec(`DELETE FROM sessions WHERE token = ?`, token)
	return err
}

// ListMySurveys returns surveys owned by userID or shared with userID, newest first.
func (s *Store) ListMySurveys(userID int64) ([]model.Survey, error) {
	rows, err := s.DB.Query(`
		SELECT sv.id, sv.slug, sv.title, sv.description, sv.is_active, sv.schema_json,
		       sv.owner_id, COALESCE(u.email, '') AS owner_email, COALESCE(u.name, '') AS owner_name,
		       CASE WHEN sv.owner_id = ? THEN '' ELSE COALESCE(sh.permission, '') END AS share_permission,
		       sv.created_at, sv.updated_at,
		       (SELECT COUNT(*) FROM responses r WHERE r.survey_id = sv.id) AS response_count
		FROM surveys sv
		LEFT JOIN users u ON u.id = sv.owner_id
		LEFT JOIN survey_shares sh ON sh.survey_id = sv.id AND sh.user_id = ?
		WHERE sv.owner_id = ? OR sh.user_id IS NOT NULL
		ORDER BY sv.updated_at DESC, sv.id DESC
	`, userID, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var surveys []model.Survey
	for rows.Next() {
		sv, err := scanSurvey(rows)
		if err != nil {
			return nil, err
		}
		surveys = append(surveys, sv)
	}
	return surveys, rows.Err()
}

// ListOtherUsersSurveys returns surveys not owned by excludeOwnerID (including unassigned),
// sorted with unassigned first, then alphabetically by owner display name (falling back to email), then title.
func (s *Store) ListOtherUsersSurveys(excludeOwnerID int64) ([]model.Survey, error) {
	rows, err := s.DB.Query(`
		SELECT sv.id, sv.slug, sv.title, sv.description, sv.is_active, sv.schema_json,
		       sv.owner_id, COALESCE(u.email, '') AS owner_email, COALESCE(u.name, '') AS owner_name,
		       '' AS share_permission,
		       sv.created_at, sv.updated_at,
		       (SELECT COUNT(*) FROM responses r WHERE r.survey_id = sv.id) AS response_count
		FROM surveys sv
		LEFT JOIN users u ON u.id = sv.owner_id
		WHERE sv.owner_id IS NULL OR sv.owner_id != ?
		ORDER BY CASE WHEN sv.owner_id IS NULL THEN 0 ELSE 1 END,
		         LOWER(CASE WHEN NULLIF(TRIM(COALESCE(u.name, '')), '') IS NOT NULL THEN TRIM(u.name) ELSE COALESCE(u.email, '') END) ASC,
		         LOWER(COALESCE(u.email, '')) ASC,
		         LOWER(sv.title) ASC,
		         sv.id DESC
	`, excludeOwnerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var surveys []model.Survey
	for rows.Next() {
		sv, err := scanSurvey(rows)
		if err != nil {
			return nil, err
		}
		surveys = append(surveys, sv)
	}
	return surveys, rows.Err()
}

// ListUnassignedSurveys returns surveys with owner_id IS NULL (kept from deleted accounts).
func (s *Store) ListUnassignedSurveys() ([]model.Survey, error) {
	rows, err := s.DB.Query(`
		SELECT sv.id, sv.slug, sv.title, sv.description, sv.is_active, sv.schema_json,
		       sv.owner_id, '' AS owner_email, '' AS owner_name,
		       '' AS share_permission,
		       sv.created_at, sv.updated_at,
		       (SELECT COUNT(*) FROM responses r WHERE r.survey_id = sv.id) AS response_count
		FROM surveys sv
		WHERE sv.owner_id IS NULL
		ORDER BY sv.updated_at DESC, sv.id DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var surveys []model.Survey
	for rows.Next() {
		sv, err := scanSurvey(rows)
		if err != nil {
			return nil, err
		}
		surveys = append(surveys, sv)
	}
	return surveys, rows.Err()
}

// ListOwnedSurveys returns surveys owned directly by ownerID.
func (s *Store) ListOwnedSurveys(ownerID int64) ([]model.Survey, error) {
	rows, err := s.DB.Query(`
		SELECT sv.id, sv.slug, sv.title, sv.description, sv.is_active, sv.schema_json,
		       sv.owner_id, COALESCE(u.email, '') AS owner_email, COALESCE(u.name, '') AS owner_name,
		       '' AS share_permission,
		       sv.created_at, sv.updated_at,
		       (SELECT COUNT(*) FROM responses r WHERE r.survey_id = sv.id) AS response_count
		FROM surveys sv
		LEFT JOIN users u ON u.id = sv.owner_id
		WHERE sv.owner_id = ?
		ORDER BY sv.updated_at DESC, sv.id DESC
	`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var surveys []model.Survey
	for rows.Next() {
		sv, err := scanSurvey(rows)
		if err != nil {
			return nil, err
		}
		surveys = append(surveys, sv)
	}
	return surveys, rows.Err()
}

// GetSurveyByID fetches one survey by ID.
func (s *Store) GetSurveyByID(id int64) (model.Survey, error) {
	row := s.DB.QueryRow(`
		SELECT sv.id, sv.slug, sv.title, sv.description, sv.is_active, sv.schema_json,
		       sv.owner_id, COALESCE(u.email, '') AS owner_email, COALESCE(u.name, '') AS owner_name,
		       '' AS share_permission,
		       sv.created_at, sv.updated_at,
		       (SELECT COUNT(*) FROM responses r WHERE r.survey_id = sv.id) AS response_count
		FROM surveys sv
		LEFT JOIN users u ON u.id = sv.owner_id
		WHERE sv.id = ?
	`, id)
	sv, err := scanSurvey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Survey{}, ErrNotFound
	}
	return sv, err
}

// GetSurveyBySlug fetches one survey by its public slug.
func (s *Store) GetSurveyBySlug(slug string) (model.Survey, error) {
	row := s.DB.QueryRow(`
		SELECT sv.id, sv.slug, sv.title, sv.description, sv.is_active, sv.schema_json,
		       sv.owner_id, COALESCE(u.email, '') AS owner_email, COALESCE(u.name, '') AS owner_name,
		       '' AS share_permission,
		       sv.created_at, sv.updated_at,
		       (SELECT COUNT(*) FROM responses r WHERE r.survey_id = sv.id) AS response_count
		FROM surveys sv
		LEFT JOIN users u ON u.id = sv.owner_id
		WHERE sv.slug = ?
	`, slug)
	sv, err := scanSurvey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Survey{}, ErrNotFound
	}
	return sv, err
}

// CreateSurvey creates a new survey owned by ownerID with a unique random public slug.
func (s *Store) CreateSurvey(title, description string, isActive bool, schemaJSON string, ownerID int64) (model.Survey, error) {
	activeInt := 0
	if isActive {
		activeInt = 1
	}

	for attempt := 0; attempt < maxSlugAttempts; attempt++ {
		slug, err := randomSlug()
		if err != nil {
			return model.Survey{}, err
		}
		res, err := s.DB.Exec(`
			INSERT INTO surveys (slug, title, description, is_active, schema_json, owner_id)
			VALUES (?, ?, ?, ?, ?, ?)
		`, slug, title, description, activeInt, schemaJSON, ownerID)
		if err != nil {
			if isUniqueConstraint(err) {
				continue
			}
			return model.Survey{}, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return model.Survey{}, err
		}
		return s.GetSurveyByID(id)
	}
	return model.Survey{}, errors.New("could not generate unique survey slug")
}

// ReassignSurveyOwner transfers survey ownership to newOwnerID and removes any redundant share row.
func (s *Store) ReassignSurveyOwner(surveyID, newOwnerID int64) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var userCount int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE id = ?`, newOwnerID).Scan(&userCount); err != nil {
		return err
	}
	if userCount == 0 {
		return ErrNotFound
	}

	res, err := tx.Exec(`UPDATE surveys SET owner_id = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, newOwnerID, surveyID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM survey_shares WHERE survey_id = ? AND user_id = ?`, surveyID, newOwnerID); err != nil {
		return err
	}
	return tx.Commit()
}

// GetSurveySharePermission returns the share permission ("responses_only" or "co_editor") for a user, or "".
func (s *Store) GetSurveySharePermission(surveyID, userID int64) (string, error) {
	var perm string
	err := s.DB.QueryRow(`SELECT permission FROM survey_shares WHERE survey_id = ? AND user_id = ?`, surveyID, userID).Scan(&perm)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return perm, err
}

// ListSurveyShares returns all collaborators shared on a survey ordered by display name (falling back to email).
func (s *Store) ListSurveyShares(surveyID int64) ([]model.SurveyShare, error) {
	rows, err := s.DB.Query(`
		SELECT sh.id, sh.survey_id, sh.user_id, u.email, u.name, u.role, sh.permission, sh.created_at
		FROM survey_shares sh
		JOIN users u ON u.id = sh.user_id
		WHERE sh.survey_id = ?
		ORDER BY LOWER(CASE WHEN NULLIF(TRIM(u.name), '') IS NOT NULL THEN TRIM(u.name) ELSE u.email END) ASC,
		         LOWER(u.email) ASC
	`, surveyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.SurveyShare
	for rows.Next() {
		var sh model.SurveyShare
		if err := rows.Scan(&sh.ID, &sh.SurveyID, &sh.UserID, &sh.UserEmail, &sh.UserName, &sh.UserRole, &sh.Permission, &sh.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

// UpsertSurveyShare grants or updates collaborator access for userID on surveyID.
func (s *Store) UpsertSurveyShare(surveyID, userID int64, permission string) error {
	if permission != model.PermResponsesOnly && permission != model.PermCoEditor {
		return ErrInvalidPerm
	}

	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var ownerID sql.NullInt64
	err = tx.QueryRow(`SELECT owner_id FROM surveys WHERE id = ?`, surveyID).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if ownerID.Valid && ownerID.Int64 == userID {
		return ErrCannotShareOwner
	}

	var userExists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE id = ?`, userID).Scan(&userExists); err != nil {
		return err
	}
	if userExists == 0 {
		return ErrNotFound
	}

	if _, err := tx.Exec(`
		INSERT INTO survey_shares (survey_id, user_id, permission)
		VALUES (?, ?, ?)
		ON CONFLICT(survey_id, user_id) DO UPDATE SET permission = excluded.permission
	`, surveyID, userID, permission); err != nil {
		return err
	}
	return tx.Commit()
}

// RemoveSurveyShare revokes collaborator access for userID on surveyID.
func (s *Store) RemoveSurveyShare(surveyID, userID int64) error {
	res, err := s.DB.Exec(`DELETE FROM survey_shares WHERE survey_id = ? AND user_id = ?`, surveyID, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateSurvey updates a survey's metadata and schema.
func (s *Store) UpdateSurvey(id int64, title, description string, isActive bool, schemaJSON string) error {
	activeInt := 0
	if isActive {
		activeInt = 1
	}
	res, err := s.DB.Exec(`
		UPDATE surveys
		SET title = ?, description = ?, is_active = ?, schema_json = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, title, description, activeInt, schemaJSON, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ToggleSurveyActive flips is_active for a survey.
func (s *Store) ToggleSurveyActive(id int64) error {
	res, err := s.DB.Exec(`
		UPDATE surveys
		SET is_active = CASE WHEN is_active = 1 THEN 0 ELSE 1 END,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteSurvey removes a survey and all of its responses.
func (s *Store) DeleteSurvey(id int64) error {
	res, err := s.DB.Exec(`DELETE FROM surveys WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateResponse stores a submitted survey response.
func (s *Store) CreateResponse(surveyID int64, answersJSON string) error {
	_, err := s.DB.Exec(
		`INSERT INTO responses (survey_id, answers_json) VALUES (?, ?)`,
		surveyID, answersJSON,
	)
	return err
}

// CountResponses returns total response count for a survey.
func (s *Store) CountResponses(surveyID int64) (int, error) {
	var count int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM responses WHERE survey_id = ?`, surveyID).Scan(&count)
	return count, err
}

// ListResponsesPage returns a paginated slice of responses (newest first).
func (s *Store) ListResponsesPage(surveyID int64, limit, offset int) ([]model.Response, error) {
	rows, err := s.DB.Query(`
		SELECT id, survey_id, answers_json, submitted_at
		FROM responses
		WHERE survey_id = ?
		ORDER BY id DESC
		LIMIT ? OFFSET ?
	`, surveyID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.Response
	for rows.Next() {
		var r model.Response
		var rawJSON string
		if err := rows.Scan(&r.ID, &r.SurveyID, &rawJSON, &r.SubmittedAt); err != nil {
			return nil, err
		}
		r.Answers = make(map[string]any)
		_ = json.Unmarshal([]byte(rawJSON), &r.Answers)
		out = append(out, r)
	}
	return out, rows.Err()
}

// StreamResponses iterates over every response in ascending ID order without buffering all rows in RAM.
func (s *Store) StreamResponses(surveyID int64, fn func(id int64, submittedAt time.Time, answers map[string]any) error) error {
	rows, err := s.DB.Query(`
		SELECT id, submitted_at, answers_json
		FROM responses
		WHERE survey_id = ?
		ORDER BY id ASC
	`, surveyID)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var id int64
		var submittedAt time.Time
		var rawJSON string
		if err := rows.Scan(&id, &submittedAt, &rawJSON); err != nil {
			return err
		}
		answers := make(map[string]any)
		_ = json.Unmarshal([]byte(rawJSON), &answers)
		if err := fn(id, submittedAt, answers); err != nil {
			return err
		}
	}
	return rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSurvey(scanner rowScanner) (model.Survey, error) {
	var sv model.Survey
	var activeInt int
	err := scanner.Scan(
		&sv.ID, &sv.Slug, &sv.Title, &sv.Description, &activeInt, &sv.SchemaJSON,
		&sv.OwnerID, &sv.OwnerEmail, &sv.OwnerName, &sv.SharePermission,
		&sv.CreatedAt, &sv.UpdatedAt, &sv.ResponseCount,
	)
	if err != nil {
		return model.Survey{}, err
	}
	sv.IsActive = activeInt == 1
	_ = json.Unmarshal([]byte(sv.SchemaJSON), &sv.Sections)
	return sv, nil
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func normalizeName(name string) string {
	trimmed := strings.TrimSpace(name)
	runes := []rune(trimmed)
	if len(runes) > 120 {
		return strings.TrimSpace(string(runes[:120]))
	}
	return trimmed
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func randomSlug() (string, error) {
	max := big.NewInt(int64(len(slugAlphabet)))
	var sb strings.Builder
	sb.Grow(slugLength)
	for i := 0; i < slugLength; i++ {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		sb.WriteByte(slugAlphabet[n.Int64()])
	}
	return sb.String(), nil
}

func isUniqueConstraint(err error) bool {
	return strings.Contains(strings.ToUpper(err.Error()), "UNIQUE")
}

func generateRawToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// GetSettings retrieves persistent application settings from SQLite.
func (s *Store) GetSettings() (model.AppSettings, error) {
	rows, err := s.DB.Query(`SELECT key, value FROM app_settings WHERE key IN ('resend_api_key', 'resend_from_email', 'app_base_url')`)
	if err != nil {
		return model.AppSettings{}, err
	}
	defer rows.Close()

	var cfg model.AppSettings
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return model.AppSettings{}, err
		}
		switch k {
		case "resend_api_key":
			cfg.ResendAPIKey = v
		case "resend_from_email":
			cfg.ResendFromEmail = v
		case "app_base_url":
			cfg.AppBaseURL = v
		}
	}
	return cfg, rows.Err()
}

// SaveSettings upserts application settings into SQLite atomically.
func (s *Store) SaveSettings(cfg model.AppSettings) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	pairs := [][2]string{
		{"resend_api_key", strings.TrimSpace(cfg.ResendAPIKey)},
		{"resend_from_email", strings.TrimSpace(cfg.ResendFromEmail)},
		{"app_base_url", strings.TrimRight(strings.TrimSpace(cfg.AppBaseURL), "/")},
	}
	for _, p := range pairs {
		if _, err := tx.Exec(
			`INSERT INTO app_settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			p[0], p[1],
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ClearResendSettings removes saved Resend credentials while preserving app_base_url.
func (s *Store) ClearResendSettings() error {
	_, err := s.DB.Exec(`DELETE FROM app_settings WHERE key IN ('resend_api_key', 'resend_from_email')`)
	return err
}

// ListPendingInvites returns active, unused, unexpired invitation tokens (newest first).
func (s *Store) ListPendingInvites() ([]model.AuthToken, error) {
	rows, err := s.DB.Query(`
		SELECT id, token_hash, type, email, name, role, user_id, expires_at, used_at, created_at
		FROM auth_tokens
		WHERE type = ? AND used_at IS NULL AND expires_at > ?
		ORDER BY created_at DESC, id DESC
	`, model.TokenTypeInvite, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.AuthToken
	for rows.Next() {
		tok, err := scanAuthToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tok)
	}
	return out, rows.Err()
}

// GetPendingInviteByID retrieves one unused, unexpired invitation token by ID.
func (s *Store) GetPendingInviteByID(id int64) (model.AuthToken, error) {
	row := s.DB.QueryRow(`
		SELECT id, token_hash, type, email, name, role, user_id, expires_at, used_at, created_at
		FROM auth_tokens
		WHERE id = ? AND type = ? AND used_at IS NULL AND expires_at > ?
	`, id, model.TokenTypeInvite, time.Now().UTC())
	tok, err := scanAuthToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.AuthToken{}, ErrNotFound
	}
	return tok, err
}

// CreateInviteToken issues a single-use 7-day invite token with an optional name and role while enforcing
// the configured MaxUsers cap across active users and pending unexpired invites.
func (s *Store) CreateInviteToken(email, name, role string) (string, model.AuthToken, error) {
	email = normalizeEmail(email)
	name = normalizeName(name)
	role = model.NormalizeRole(role)
	limit := config.ClampMaxUsers(s.MaxUsers)
	now := time.Now().UTC()

	tx, err := s.DB.Begin()
	if err != nil {
		return "", model.AuthToken{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var existing int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE email = ?`, email).Scan(&existing); err != nil {
		return "", model.AuthToken{}, err
	}
	if existing > 0 {
		return "", model.AuthToken{}, ErrDuplicateEmail
	}

	// Prune expired invites and replace any prior pending invite for this email so regeneration does not double-count.
	if _, err := tx.Exec(`DELETE FROM auth_tokens WHERE type = ? AND used_at IS NULL AND expires_at <= ?`, model.TokenTypeInvite, now); err != nil {
		return "", model.AuthToken{}, err
	}
	if _, err := tx.Exec(`DELETE FROM auth_tokens WHERE type = ? AND email = ? AND used_at IS NULL`, model.TokenTypeInvite, email); err != nil {
		return "", model.AuthToken{}, err
	}

	var activeUsers, pendingInvites int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&activeUsers); err != nil {
		return "", model.AuthToken{}, err
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM auth_tokens WHERE type = ? AND used_at IS NULL AND expires_at > ?`, model.TokenTypeInvite, now).Scan(&pendingInvites); err != nil {
		return "", model.AuthToken{}, err
	}
	if activeUsers+pendingInvites >= limit {
		return "", model.AuthToken{}, ErrUserLimitReached
	}

	rawToken, err := generateRawToken()
	if err != nil {
		return "", model.AuthToken{}, err
	}
	tokenHash := hashToken(rawToken)
	expiresAt := now.Add(InviteTokenTTL)

	res, err := tx.Exec(`
		INSERT INTO auth_tokens (token_hash, type, email, name, role, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, tokenHash, model.TokenTypeInvite, email, name, role, expiresAt, now)
	if err != nil {
		return "", model.AuthToken{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return "", model.AuthToken{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", model.AuthToken{}, err
	}

	return rawToken, model.AuthToken{
		ID:        id,
		TokenHash: tokenHash,
		Type:      model.TokenTypeInvite,
		Email:     email,
		Name:      name,
		Role:      role,
		ExpiresAt: expiresAt,
		CreatedAt: now,
	}, nil
}

// RevokeInviteToken deletes a pending unused invitation token by ID.
func (s *Store) RevokeInviteToken(id int64) error {
	res, err := s.DB.Exec(`DELETE FROM auth_tokens WHERE id = ? AND type = ? AND used_at IS NULL`, id, model.TokenTypeInvite)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetValidAuthToken validates a raw token by SHA-256 hash, expected type, unused state, and expiry.
func (s *Store) GetValidAuthToken(rawToken, expectedType string) (model.AuthToken, error) {
	if strings.TrimSpace(rawToken) == "" {
		return model.AuthToken{}, ErrInvalidToken
	}
	row := s.DB.QueryRow(`
		SELECT id, token_hash, type, email, name, role, user_id, expires_at, used_at, created_at
		FROM auth_tokens
		WHERE token_hash = ? AND type = ? AND used_at IS NULL AND expires_at > ?
	`, hashToken(rawToken), expectedType, time.Now().UTC())
	tok, err := scanAuthToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.AuthToken{}, ErrInvalidToken
	}
	return tok, err
}

// AcceptInviteToken atomically verifies an invite token, creates the user account with its assigned role
// and name (preferring non-empty nameOverride over the invited name), and marks the token used.
func (s *Store) AcceptInviteToken(rawToken, nameOverride, passwordHash string) (model.User, error) {
	if strings.TrimSpace(rawToken) == "" {
		return model.User{}, ErrInvalidToken
	}
	limit := config.ClampMaxUsers(s.MaxUsers)
	now := time.Now().UTC()

	tx, err := s.DB.Begin()
	if err != nil {
		return model.User{}, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRow(`
		SELECT id, token_hash, type, email, name, role, user_id, expires_at, used_at, created_at
		FROM auth_tokens
		WHERE token_hash = ? AND type = ? AND used_at IS NULL AND expires_at > ?
	`, hashToken(rawToken), model.TokenTypeInvite, now)
	tok, err := scanAuthToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.User{}, ErrInvalidToken
	}
	if err != nil {
		return model.User{}, err
	}

	var existing int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE email = ?`, tok.Email).Scan(&existing); err != nil {
		return model.User{}, err
	}
	if existing > 0 {
		return model.User{}, ErrDuplicateEmail
	}

	var activeCount int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&activeCount); err != nil {
		return model.User{}, err
	}
	if activeCount >= limit {
		return model.User{}, ErrUserLimitReached
	}

	userName := normalizeName(nameOverride)
	if userName == "" {
		userName = normalizeName(tok.Name)
	}
	role := model.NormalizeRole(tok.Role)
	res, err := tx.Exec(
		`INSERT INTO users (email, name, password_hash, role) VALUES (?, ?, ?, ?)`,
		tok.Email, userName, passwordHash, role,
	)
	if err != nil {
		if isUniqueConstraint(err) {
			return model.User{}, ErrDuplicateEmail
		}
		return model.User{}, err
	}
	userID, err := res.LastInsertId()
	if err != nil {
		return model.User{}, err
	}

	if _, err := tx.Exec(`UPDATE auth_tokens SET used_at = ? WHERE id = ?`, now, tok.ID); err != nil {
		return model.User{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.User{}, err
	}
	return s.GetUserByID(userID)
}

// CreateResetToken invalidates prior unused reset tokens for a user and creates a new 1-hour token.
func (s *Store) CreateResetToken(userID int64, email string) (string, model.AuthToken, error) {
	email = normalizeEmail(email)
	now := time.Now().UTC()

	tx, err := s.DB.Begin()
	if err != nil {
		return "", model.AuthToken{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM auth_tokens WHERE type = ? AND user_id = ? AND used_at IS NULL`, model.TokenTypeReset, userID); err != nil {
		return "", model.AuthToken{}, err
	}

	rawToken, err := generateRawToken()
	if err != nil {
		return "", model.AuthToken{}, err
	}
	tokenHash := hashToken(rawToken)
	expiresAt := now.Add(ResetTokenTTL)

	res, err := tx.Exec(`
		INSERT INTO auth_tokens (token_hash, type, email, role, user_id, expires_at, created_at)
		VALUES (?, ?, ?, 'member', ?, ?, ?)
	`, tokenHash, model.TokenTypeReset, email, userID, expiresAt, now)
	if err != nil {
		return "", model.AuthToken{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return "", model.AuthToken{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", model.AuthToken{}, err
	}

	return rawToken, model.AuthToken{
		ID:        id,
		TokenHash: tokenHash,
		Type:      model.TokenTypeReset,
		Email:     email,
		Role:      model.RoleMember,
		UserID:    sql.NullInt64{Int64: userID, Valid: true},
		ExpiresAt: expiresAt,
		CreatedAt: now,
	}, nil
}

// ConsumeResetTokenAndUpdatePassword atomically verifies a reset token, updates the user's password hash,
// invalidates all active sessions for that user, and marks the reset token used.
func (s *Store) ConsumeResetTokenAndUpdatePassword(rawToken, newPasswordHash string) error {
	if strings.TrimSpace(rawToken) == "" {
		return ErrInvalidToken
	}
	now := time.Now().UTC()

	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRow(`
		SELECT id, token_hash, type, email, name, role, user_id, expires_at, used_at, created_at
		FROM auth_tokens
		WHERE token_hash = ? AND type = ? AND used_at IS NULL AND expires_at > ?
	`, hashToken(rawToken), model.TokenTypeReset, now)
	tok, err := scanAuthToken(row)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !tok.UserID.Valid) {
		return ErrInvalidToken
	}
	if err != nil {
		return err
	}

	res, err := tx.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, newPasswordHash, tok.UserID.Int64)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrInvalidToken
	}

	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, tok.UserID.Int64); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE auth_tokens SET used_at = ? WHERE id = ?`, now, tok.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func scanAuthToken(scanner rowScanner) (model.AuthToken, error) {
	var tok model.AuthToken
	err := scanner.Scan(
		&tok.ID, &tok.TokenHash, &tok.Type, &tok.Email, &tok.Name, &tok.Role, &tok.UserID, &tok.ExpiresAt, &tok.UsedAt, &tok.CreatedAt,
	)
	if err != nil {
		return model.AuthToken{}, err
	}
	return tok, nil
}
