package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	_ "modernc.org/sqlite"

	"mailshow/internal/mailutil"
)

var HashCost = bcrypt.DefaultCost

var (
	ErrNotFound  = errors.New("不存在")
	ErrConflict  = errors.New("已经存在")
	ErrAuth      = errors.New("邮箱或密码错误")
	ErrLastAdmin = errors.New("至少保留一个启用的管理员")
	ErrOverQuota = errors.New("邮箱容量已满")
)

var dummyHash string

func init() {
	b, err := bcrypt.GenerateFromPassword([]byte("mailshow-not-a-real-password"), bcrypt.MinCost)
	if err != nil {
		panic(err)
	}
	dummyHash = string(b)
}

type Store struct {
	*DeliveryQueries
	db      *sql.DB
	dataDir string
}

type Domain struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Active    bool      `json:"active"`
	CreatedAt time.Time `json:"created_at"`
}

type Mailbox struct {
	ID           int64     `json:"id"`
	DomainID     int64     `json:"domain_id"`
	Domain       string    `json:"domain,omitempty"`
	LocalPart    string    `json:"local_part"`
	Email        string    `json:"email"`
	DisplayName  string    `json:"display_name"`
	PasswordHash string    `json:"-"`
	IsAdmin      bool      `json:"is_admin"`
	Active       bool      `json:"active"`
	QuotaBytes   int64     `json:"quota_bytes"`
	TokenVersion int       `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
}

type Alias struct {
	ID           int64     `json:"id"`
	DomainID     int64     `json:"domain_id"`
	Domain       string    `json:"domain"`
	Source       string    `json:"source"`
	Destinations []string  `json:"destinations"`
	SendAs       bool      `json:"send_as"`
	CreatedAt    time.Time `json:"created_at"`
}

type Message struct {
	ID          int64                 `json:"id"`
	MailboxID   int64                 `json:"-"`
	Folder      string                `json:"folder"`
	FromAddr    string                `json:"from_addr"`
	FromName    string                `json:"from_name"`
	ToAddrs     string                `json:"to_addrs"`
	CcAddrs     string                `json:"cc_addrs"`
	BccAddrs    string                `json:"bcc_addrs,omitempty"`
	Subject     string                `json:"subject"`
	Snippet     string                `json:"snippet"`
	BodyText    string                `json:"body_text,omitempty"`
	BodyHTML    string                `json:"body_html,omitempty"`
	Attachments []mailutil.Attachment `json:"attachments"`
	RawPath     string                `json:"-"`
	MessageID   string                `json:"message_id,omitempty"`
	InReplyTo   string                `json:"in_reply_to,omitempty"`
	References  string                `json:"references,omitempty"`
	IsRead      bool                  `json:"is_read"`
	IsStarred   bool                  `json:"is_starred"`
	Size        int64                 `json:"size"`
	Truncated   bool                  `json:"truncated"`
	CreatedAt   time.Time             `json:"created_at"`
	Files       []DraftFile           `json:"files,omitempty"`
	AuthSummary string                `json:"auth_summary,omitempty"`
}

// Contact 是写信时可以补全的地址。
type Contact struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

// Rule 与 internal/filter.Rule 的 JSON 一致，存在 preferences 表里。
type Rule struct {
	Field  string `json:"field"`
	Match  string `json:"match"`
	Value  string `json:"value"`
	Action string `json:"action"`
}

// Prefs 是一个邮箱的签名和分拣规则。
type Prefs struct {
	Signature string `json:"signature"`
	Rules     []Rule `json:"rules"`
}

// DraftFile 是草稿里保存的附件。只有打开草稿时才会带上内容。
type DraftFile struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Data        string `json:"data"`
}

type NewMessage struct {
	MailboxID   int64
	Folder      string
	FromAddr    string
	FromName    string
	ToAddrs     string
	CcAddrs     string
	BccAddrs    string
	Subject     string
	Text        string
	HTML        string
	Attachments []mailutil.Attachment
	RawPath     string
	MessageID   string
	InReplyTo   string
	References  string
	Read        bool
	Size        int64
	Truncated   bool
	CreatedAt   time.Time
	DraftFiles  string
	Starred     bool
	AuthSummary string
}

type QueueItem struct {
	ID        int64     `json:"id"`
	MailFrom  string    `json:"mail_from"`
	RcptTo    string    `json:"rcpt_to"`
	RawPath   string    `json:"-"`
	Status    string    `json:"status"`
	Attempts  int       `json:"attempts"`
	LastError string    `json:"last_error"`
	NextTry   time.Time `json:"next_try"`
	CreatedAt time.Time `json:"created_at"`
}

type Stats struct {
	Domains      int `json:"domains"`
	Mailboxes    int `json:"mailboxes"`
	Messages     int `json:"messages"`
	QueuePending int `json:"queue_pending"`
	QueueFailed  int `json:"queue_failed"`
}

type FolderCount struct {
	Total  int
	Unread int
}

func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, err
	}
	st, err := openDatabase(dataDir, "rwc")
	if err != nil {
		return nil, err
	}
	if err := st.migrate(); err != nil {
		_ = st.Close()
		return nil, err
	}
	if err := st.releaseSentFiles(); err != nil {
		_ = st.Close()
		return nil, err
	}
	return st, nil
}

const schemaVersion = 6

// OpenExisting opens an initialized store for local management. Startup
// migrations and file recovery belong to the mail service.
func OpenExisting(dataDir string) (*Store, error) {
	st, err := openDatabase(dataDir, "rw")
	if err != nil {
		return nil, fmt.Errorf("打开邮局数据库失败，请检查数据目录 %q 并确认已首次启动服务: %w", dataDir, err)
	}
	var version int
	if err := st.db.QueryRow("SELECT version FROM schema_version LIMIT 1").Scan(&version); err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("读取数据库版本失败: %w", err)
	}
	if version != schemaVersion {
		_ = st.Close()
		return nil, fmt.Errorf("数据库版本 %d 与本程序要求的 %d 不匹配，请使用与服务一致的程序并先启动服务", version, schemaVersion)
	}
	return st, nil
}

func openDatabase(dataDir, mode string) (*Store, error) {
	abs, err := filepath.Abs(filepath.Join(dataDir, "mailshow.db"))
	if err != nil {
		return nil, err
	}
	path := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(filepath.ToSlash(abs))
	dsn := "file:" + path + "?mode=" + mode + "&_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(0)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, dataDir: dataDir, DeliveryQueries: &DeliveryQueries{db: db}}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Ready(ctx context.Context) error {
	var version int
	return s.db.QueryRowContext(ctx, "SELECT version FROM schema_version LIMIT 1").Scan(&version)
}

func (s *Store) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var version int
	err = tx.QueryRow(`SELECT version FROM schema_version LIMIT 1`).Scan(&version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if version == 0 {
		if _, err := tx.Exec(schemaSQL); err != nil {
			return err
		}
		version = 3
	}
	if version == 1 {
		if _, err := tx.Exec(`ALTER TABLE messages ADD COLUMN draft_files TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS blocks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			mailbox_id INTEGER NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			address TEXT NOT NULL,
			created_at TEXT NOT NULL,
			UNIQUE(mailbox_id, address)
		)`); err != nil {
			return err
		}
		version = 2
	}
	if version == 2 {
		if _, err := tx.Exec(`ALTER TABLE messages ADD COLUMN auth_summary TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS preferences (
			mailbox_id INTEGER PRIMARY KEY REFERENCES mailboxes(id) ON DELETE CASCADE,
			signature TEXT NOT NULL DEFAULT '',
			rules TEXT NOT NULL DEFAULT '[]'
		)`); err != nil {
			return err
		}
		version = 3
	}
	if version == 3 {
		if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_queue_raw ON queue(raw_path, status);
			CREATE INDEX IF NOT EXISTS idx_queue_sender_time ON queue(mail_from, created_at)`); err != nil {
			return err
		}
		version = 4
	}
	if version == 4 {
		if _, err := tx.Exec(delegationSchema); err != nil {
			return err
		}
		version = 5
	}
	if version == 5 {
		if _, err := tx.Exec(`ALTER TABLE messages ADD COLUMN thread_refs TEXT NOT NULL DEFAULT '';
			UPDATE messages SET size=length(CAST(body_text AS BLOB)) + length(CAST(draft_files AS BLOB))
			WHERE raw_path='' AND draft_files NOT IN ('', '[]', 'null')`); err != nil {
			return err
		}
		version = 6
	}
	if version >= schemaVersion {
		res, err := tx.Exec(`UPDATE schema_version SET version=?`, version)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			_, err = tx.Exec(`INSERT INTO schema_version(version) VALUES (?)`, version)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) BootstrapAdmin(email, password, name string) (created bool, generated string, err error) {
	local, domain, err := mailutil.Split(email)
	if err != nil {
		return false, "", err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, "", err
	}
	defer tx.Rollback()
	// Bootstrap applies only to an empty installation, even if the configured
	// address has since changed or the original administrator was removed.
	var populated bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM mailboxes)`).Scan(&populated); err != nil {
		return false, "", err
	}
	if populated {
		return false, "", nil
	}
	if password == "" {
		password, err = randomPassword(16)
		if err != nil {
			return false, "", err
		}
		generated = password
	}
	q := &DeliveryQueries{db: tx}
	d, err := q.GetDomainByName(domain)
	if errors.Is(err, ErrNotFound) {
		d, err = q.CreateDomain(domain)
	}
	if err != nil {
		return false, "", err
	}
	if strings.TrimSpace(name) == "" {
		name = "管理员"
	}
	if _, err := q.CreateMailbox(d.ID, local, name, password, true, 0); err != nil {
		return false, "", err
	}
	if generated != "" {
		// Save before committing the account so a failed write can be retried.
		if err := s.writeInitialPassword(generated); err != nil {
			return false, "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, "", err
	}
	return true, generated, nil
}

const InitialPasswordFile = "initial-admin-password"

func (s *Store) writeInitialPassword(password string) error {
	tmp, err := os.CreateTemp(s.dataDir, ".initial-password-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.WriteString(password + "\n"); err == nil {
		err = tmp.Sync()
	}
	err = errors.Join(err, tmp.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(s.dataDir, InitialPasswordFile))
}

func (s *DeliveryQueries) CreateDomain(name string) (*Domain, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !mailutil.ValidDomain(name) {
		return nil, fmt.Errorf("域名格式不正确")
	}
	if _, err := s.GetDomainByName(name); err == nil {
		return nil, ErrConflict
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	now := formatTime(time.Now())
	res, err := s.db.Exec(`INSERT INTO domains(name, active, created_at) VALUES (?, 1, ?)`, name, now)
	if err != nil {
		return nil, wrapDB(err)
	}
	id, _ := res.LastInsertId()
	return s.GetDomain(id)
}

func (s *Store) ListDomains() ([]Domain, error) {
	rows, err := s.db.Query(`SELECT id, name, active, created_at FROM domains ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Domain
	for rows.Next() {
		d, err := scanDomain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	if out == nil {
		out = []Domain{}
	}
	return out, rows.Err()
}

func (s *DeliveryQueries) GetDomain(id int64) (*Domain, error) {
	row := s.db.QueryRow(`SELECT id, name, active, created_at FROM domains WHERE id=?`, id)
	d, err := scanDomain(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *DeliveryQueries) GetDomainByName(name string) (*Domain, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	row := s.db.QueryRow(`SELECT id, name, active, created_at FROM domains WHERE name=?`, name)
	d, err := scanDomain(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Store) SetDomainActive(id int64, active bool) error {
	res, err := s.db.Exec(`UPDATE domains SET active=? WHERE id=?`, bint(active), id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteDomain(id int64) error {
	var boxes, aliases int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mailboxes WHERE domain_id=?`, id).Scan(&boxes); err != nil {
		return err
	}
	if boxes > 0 {
		return fmt.Errorf("请先删除该域名下的邮箱")
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM aliases WHERE domain_id=?`, id).Scan(&aliases); err != nil {
		return err
	}
	if aliases > 0 {
		return fmt.Errorf("请先删除该域名下的别名")
	}
	res, err := s.db.Exec(`DELETE FROM domains WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *DeliveryQueries) CreateMailbox(domainID int64, local, display, password string, admin bool, quota int64) (*Mailbox, error) {
	domain, err := s.GetDomain(domainID)
	if err != nil {
		return nil, err
	}
	local = strings.ToLower(strings.TrimSpace(local))
	if !mailutil.ValidLocal(local) {
		return nil, fmt.Errorf("邮箱名格式不正确")
	}
	if len(password) < 8 {
		return nil, fmt.Errorf("密码至少 8 位")
	}
	email, err := mailutil.CanonicalEmail(local + "@" + domain.Name)
	if err != nil {
		return nil, err
	}
	if _, err := s.GetMailboxByEmail(email); err == nil {
		return nil, ErrConflict
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), HashCost)
	if err != nil {
		return nil, err
	}
	now := formatTime(time.Now())
	res, err := s.db.Exec(`INSERT INTO mailboxes(domain_id, local_part, email, display_name, password_hash, is_admin, active, quota_bytes, token_version, created_at)
		VALUES (?,?,?,?,?,?,1,?,1,?)`, domain.ID, local, email, strings.TrimSpace(display), string(hash), bint(admin), quota, now)
	if err != nil {
		return nil, wrapDB(err)
	}
	id, _ := res.LastInsertId()
	return s.GetMailbox(id)
}

type MailboxPatch struct {
	DisplayName *string
	IsAdmin     *bool
	Active      *bool
	QuotaBytes  *int64
	Password    *string
}

func (s *Store) UpdateMailbox(id int64, patch MailboxPatch) (*Mailbox, error) {
	// Hash before taking the write lock so SMTP delivery can continue meanwhile.
	var hash []byte
	if patch.Password != nil {
		if len(*patch.Password) < 8 {
			return nil, fmt.Errorf("密码至少 8 位")
		}
		var err error
		hash, err = bcrypt.GenerateFromPassword([]byte(*patch.Password), HashCost)
		if err != nil {
			return nil, err
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := DeliveryQueries{db: tx}
	mb, err := q.GetMailbox(id)
	if err != nil {
		return nil, err
	}
	wasActiveAdmin := mb.IsAdmin && mb.Active
	if patch.DisplayName != nil {
		mb.DisplayName = strings.TrimSpace(*patch.DisplayName)
	}
	if patch.IsAdmin != nil {
		mb.IsAdmin = *patch.IsAdmin
	}
	if patch.Active != nil {
		mb.Active = *patch.Active
	}
	if patch.QuotaBytes != nil {
		mb.QuotaBytes = *patch.QuotaBytes
	}
	if wasActiveAdmin && (!mb.IsAdmin || !mb.Active) {
		others, err := q.otherActiveAdmins(id)
		if err != nil {
			return nil, err
		}
		if others == 0 {
			return nil, ErrLastAdmin
		}
	}
	if hash != nil {
		mb.PasswordHash = string(hash)
		mb.TokenVersion++
	}
	_, err = tx.Exec(`UPDATE mailboxes SET display_name=?, is_admin=?, active=?, quota_bytes=?, password_hash=?, token_version=? WHERE id=?`,
		mb.DisplayName, bint(mb.IsAdmin), bint(mb.Active), mb.QuotaBytes, mb.PasswordHash, mb.TokenVersion, id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return mb, nil
}

func (s *Store) DeleteMailbox(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := DeliveryQueries{db: tx}
	mb, err := q.GetMailbox(id)
	if err != nil {
		return err
	}
	if mb.IsAdmin && mb.Active {
		others, err := q.otherActiveAdmins(id)
		if err != nil {
			return err
		}
		if others == 0 {
			return ErrLastAdmin
		}
	}
	rows, err := tx.Query(`SELECT DISTINCT raw_path FROM messages WHERE mailbox_id=? AND raw_path!=''`, id)
	if err != nil {
		return err
	}
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return err
		}
		paths = append(paths, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM messages WHERE mailbox_id=?`, id); err != nil {
		return err
	}
	res, err := tx.Exec(`DELETE FROM mailboxes WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, p := range paths {
		s.RemoveRawIfUnused(p)
	}
	return nil
}

func (s *Store) ListMailboxes() ([]Mailbox, error) {
	rows, err := s.db.Query(mailboxSelect + ` ORDER BY m.email`)
	if err != nil {
		return nil, err
	}
	return readMailboxes(rows)
}

func readMailboxes(rows *sql.Rows) ([]Mailbox, error) {
	defer rows.Close()
	var out []Mailbox
	for rows.Next() {
		mb, err := scanMailbox(rows)
		if err != nil {
			return nil, err
		}
		mb.PasswordHash = ""
		out = append(out, mb)
	}
	if out == nil {
		out = []Mailbox{}
	}
	return out, rows.Err()
}

func (s *DeliveryQueries) GetMailbox(id int64) (*Mailbox, error) {
	row := s.db.QueryRow(mailboxSelect+` WHERE m.id=?`, id)
	mb, err := scanMailbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &mb, nil
}

func (s *DeliveryQueries) GetMailboxByEmail(email string) (*Mailbox, error) {
	email, err := mailutil.CanonicalEmail(email)
	if err != nil {
		return nil, ErrNotFound
	}
	row := s.db.QueryRow(mailboxSelect+` WHERE m.email=?`, email)
	mb, err := scanMailbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &mb, nil
}

func (s *Store) Authenticate(email, password string) (*Mailbox, error) {
	mb, err := s.GetMailboxByEmail(email)
	hash := dummyHash
	if err == nil {
		hash = mb.PasswordHash
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil || mb == nil || !mb.Active {
		return nil, ErrAuth
	}
	mb.PasswordHash = ""
	return mb, nil
}

func (s *DeliveryQueries) Usage(mailboxID int64) (int64, error) {
	var n sql.NullInt64
	err := s.db.QueryRow(`SELECT COALESCE(SUM(size), 0) FROM messages WHERE mailbox_id=?`, mailboxID).Scan(&n)
	return n.Int64, err
}

func (s *Store) CreateAlias(domainID int64, source string, destinations []string) (*Alias, error) {
	return s.CreateAliasWithSendAs(domainID, source, destinations, false)
}

func (s *Store) CreateAliasWithSendAs(domainID int64, source string, destinations []string, sendAs bool) (*Alias, error) {
	domain, err := s.GetDomain(domainID)
	if err != nil {
		return nil, err
	}
	source, err = mailutil.NormalizeAliasSource(domain.Name, source)
	if err != nil {
		return nil, err
	}
	dests, err := mailutil.Recipients(destinations, nil, nil)
	if err != nil {
		return nil, err
	}
	if len(dests) == 0 {
		return nil, fmt.Errorf("请填写转发目标")
	}
	if len(dests) > 20 {
		return nil, fmt.Errorf("转发目标最多 20 个")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := formatTime(time.Now())
	res, err := tx.Exec(`INSERT INTO aliases(domain_id, source, destinations, created_at) VALUES (?,?,?,?)`,
		domain.ID, source, strings.Join(dests, ","), now)
	if err != nil {
		return nil, wrapDB(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if sendAs {
		if err := setAliasSendAs(tx, id, true); err != nil {
			return nil, err
		}
	}
	q := DeliveryQueries{db: tx}
	a, err := q.GetAlias(id)
	if err != nil {
		return nil, err
	}
	return a, tx.Commit()
}

const aliasSelect = `SELECT a.id, a.domain_id, d.name, a.source, a.destinations, a.created_at,
	EXISTS(SELECT 1 FROM alias_senders x WHERE x.alias_id=a.id)
	FROM aliases a JOIN domains d ON d.id=a.domain_id`

func (s *Store) ListAliases() ([]Alias, error) {
	rows, err := s.db.Query(aliasSelect + ` ORDER BY d.name, a.source`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Alias
	for rows.Next() {
		a, err := scanAlias(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if out == nil {
		out = []Alias{}
	}
	return out, rows.Err()
}

func (s *DeliveryQueries) GetAlias(id int64) (*Alias, error) {
	row := s.db.QueryRow(aliasSelect+` WHERE a.id=?`, id)
	a, err := scanAlias(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *DeliveryQueries) FindAlias(domainID int64, source string) (*Alias, error) {
	row := s.db.QueryRow(aliasSelect+` WHERE a.domain_id=? AND a.source=?`, domainID, source)
	a, err := scanAlias(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *Store) DeleteAlias(id int64) error {
	res, err := s.db.Exec(`DELETE FROM aliases WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *DeliveryQueries) AddMessage(m NewMessage) (int64, error) {
	if !ValidFolder(m.Folder) {
		return 0, fmt.Errorf("文件夹不正确")
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now()
	}
	if strings.TrimSpace(m.Text) != "" && m.HTML == "" {
		// 保留调用方已经准备好的纯文本。
	}
	snippetSrc := m.Text
	if strings.TrimSpace(snippetSrc) == "" {
		snippetSrc = mailutil.HTMLToText(m.HTML)
	}
	snippet := mailutil.Snippet(snippetSrc)
	text, textCut := m.Text, false
	if m.Folder != "drafts" {
		text, textCut = clipBytes(text, 200_000)
	}
	htmlBody := m.HTML
	truncated := m.Truncated || textCut
	if len(htmlBody) > 200_000 {
		htmlBody = ""
		truncated = true
	}
	if m.Attachments == nil {
		m.Attachments = []mailutil.Attachment{}
	}
	att, err := json.Marshal(m.Attachments)
	if err != nil {
		return 0, err
	}
	if m.Size < 0 {
		m.Size = 0
	}
	res, err := s.db.Exec(`INSERT INTO messages(
		mailbox_id, folder, from_addr, from_name, to_addrs, cc_addrs, bcc_addrs,
		subject, snippet, body_text, body_html, attachments, raw_path, message_id,
		in_reply_to, thread_refs, is_read, is_starred, size, body_truncated, created_at, draft_files, auth_summary
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.MailboxID, m.Folder, m.FromAddr, m.FromName, m.ToAddrs, m.CcAddrs, m.BccAddrs,
		m.Subject, snippet, text, htmlBody, string(att), m.RawPath, m.MessageID,
		m.InReplyTo, m.References, bint(m.Read), bint(m.Starred), m.Size, bint(truncated), formatTime(m.CreatedAt), m.DraftFiles, m.AuthSummary)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) SaveDraft(mailboxID, id int64, m NewMessage) (int64, error) {
	m.MailboxID = mailboxID
	m.Folder = "drafts"
	m.Read = true
	m.Size = int64(len(m.Text))
	if m.DraftFiles != "" && m.DraftFiles != "[]" && m.DraftFiles != "null" {
		m.Size += int64(len(m.DraftFiles))
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	q := DeliveryQueries{db: tx}
	var quota, previous int64
	if err := tx.QueryRow(`SELECT quota_bytes FROM mailboxes WHERE id=?`, mailboxID).Scan(&quota); err != nil {
		return 0, err
	}
	if id != 0 {
		err := tx.QueryRow(`SELECT size FROM messages WHERE mailbox_id=? AND id=? AND folder='drafts'`, mailboxID, id).Scan(&previous)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrNotFound
		}
		if err != nil {
			return 0, err
		}
	}
	if growth := m.Size - previous; quota > 0 && growth > 0 {
		used, err := q.Usage(mailboxID)
		if err != nil {
			return 0, err
		}
		if growth > quota-used {
			return 0, ErrOverQuota
		}
	}
	if id == 0 {
		id, err = q.AddMessage(m)
	} else {
		_, err = tx.Exec(`UPDATE messages SET from_addr=?, from_name=?, to_addrs=?, cc_addrs=?, bcc_addrs=?, subject=?, snippet=?, body_text=?, size=?, created_at=?, draft_files=?, in_reply_to=?, thread_refs=?, body_truncated=0
			WHERE id=? AND mailbox_id=? AND folder='drafts'`,
			m.FromAddr, m.FromName, m.ToAddrs, m.CcAddrs, m.BccAddrs, m.Subject, mailutil.Snippet(m.Text), m.Text, m.Size, formatTime(time.Now()), m.DraftFiles, m.InReplyTo, m.References, id, mailboxID)
	}
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *DeliveryQueries) DiscardDraft(mailboxID, id int64) error {
	res, err := s.db.Exec(`DELETE FROM messages WHERE id=? AND mailbox_id=? AND folder='drafts'`, id, mailboxID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ListMessages(mailboxID int64, folder string, starred bool, q string, limit, offset int) ([]Message, bool, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	where := "mailbox_id=?"
	args := []any{mailboxID}
	if starred {
		where += " AND is_starred=1 AND folder!='trash'"
	} else if folder != "" {
		if !ValidFolder(folder) {
			return nil, false, fmt.Errorf("文件夹不正确")
		}
		where += " AND folder=?"
		args = append(args, folder)
	}
	if strings.TrimSpace(q) != "" {
		like := "%" + escapeLike(strings.TrimSpace(q)) + "%"
		where += " AND (subject LIKE ? ESCAPE '\\' OR from_addr LIKE ? ESCAPE '\\' OR from_name LIKE ? ESCAPE '\\' OR to_addrs LIKE ? ESCAPE '\\' OR snippet LIKE ? ESCAPE '\\')"
		for i := 0; i < 5; i++ {
			args = append(args, like)
		}
	}
	args = append(args, limit+1, offset)
	query := messageListSelect + ` WHERE ` + where + ` ORDER BY id DESC LIMIT ? OFFSET ?`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		msg, err := scanMessage(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := false
	if len(out) > limit {
		hasMore = true
		out = out[:limit]
	}
	if out == nil {
		out = []Message{}
	}
	return out, hasMore, nil
}

func (s *Store) GetMessage(mailboxID, id int64) (*Message, error) {
	row := s.db.QueryRow(messageDetailSelect+` WHERE mailbox_id=? AND id=?`, mailboxID, id)
	msg, err := scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &msg, nil
}

func (s *Store) MarkRead(mailboxID, id int64, read bool) error {
	res, err := s.db.Exec(`UPDATE messages SET is_read=? WHERE mailbox_id=? AND id=?`, bint(read), mailboxID, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) MarkAllRead(mailboxID int64, folder string) error {
	if !ValidFolder(folder) {
		return fmt.Errorf("文件夹不正确")
	}
	_, err := s.db.Exec(`UPDATE messages SET is_read=1 WHERE mailbox_id=? AND folder=?`, mailboxID, folder)
	return err
}

func (s *Store) SetStar(mailboxID, id int64, starred bool) error {
	res, err := s.db.Exec(`UPDATE messages SET is_starred=? WHERE mailbox_id=? AND id=?`, bint(starred), mailboxID, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) MoveMessage(mailboxID, id int64, folder string) error {
	if !ValidFolder(folder) {
		return fmt.Errorf("文件夹不正确")
	}
	res, err := s.db.Exec(`UPDATE messages SET folder=? WHERE mailbox_id=? AND id=?`, folder, mailboxID, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteMessage(mailboxID, id int64) error {
	msg, err := s.GetMessage(mailboxID, id)
	if err != nil {
		return err
	}
	if msg.Folder != "trash" {
		return s.MoveMessage(mailboxID, id, "trash")
	}
	res, err := s.db.Exec(`DELETE FROM messages WHERE mailbox_id=? AND id=?`, mailboxID, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	s.RemoveRawIfUnused(msg.RawPath)
	return nil
}

func (s *Store) EmptyTrash(mailboxID int64) error {
	rows, err := s.db.Query(`SELECT raw_path FROM messages WHERE mailbox_id=? AND folder='trash' AND raw_path!=''`, mailboxID)
	if err != nil {
		return err
	}
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return err
		}
		paths = append(paths, p)
	}
	rows.Close()
	if _, err := s.db.Exec(`DELETE FROM messages WHERE mailbox_id=? AND folder='trash'`, mailboxID); err != nil {
		return err
	}
	for _, p := range paths {
		s.RemoveRawIfUnused(p)
	}
	return nil
}

func (s *Store) FolderStats(mailboxID int64) (map[string]FolderCount, FolderCount, error) {
	rows, err := s.db.Query(`SELECT folder, COUNT(*), COALESCE(SUM(CASE WHEN is_read=0 THEN 1 ELSE 0 END), 0) FROM messages WHERE mailbox_id=? GROUP BY folder`, mailboxID)
	if err != nil {
		return nil, FolderCount{}, err
	}
	defer rows.Close()
	out := map[string]FolderCount{}
	for rows.Next() {
		var folder string
		var total, unread int
		if err := rows.Scan(&folder, &total, &unread); err != nil {
			return nil, FolderCount{}, err
		}
		out[folder] = FolderCount{Total: total, Unread: unread}
	}
	var starred FolderCount
	err = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN is_read=0 THEN 1 ELSE 0 END), 0) FROM messages WHERE mailbox_id=? AND is_starred=1 AND folder!='trash'`, mailboxID).Scan(&starred.Total, &starred.Unread)
	return out, starred, err
}

func (s *DeliveryQueries) Enqueue(from, to, rawPath string) error {
	now := formatTime(time.Now())
	_, err := s.db.Exec(`INSERT INTO queue(mail_from, rcpt_to, raw_path, status, attempts, last_error, next_try, created_at) VALUES (?,?,?,'pending',0,'',?,?)`,
		from, to, rawPath, now, now)
	return err
}

func (s *Store) ResetSending() error {
	_, err := s.db.Exec(`UPDATE queue SET status='pending' WHERE status='sending'`)
	return err
}

func (s *Store) ClaimDue(limit, perDomain int) ([]QueueItem, error) {
	// Distribute slots across domains, counting deliveries already in flight.
	rows, err := s.db.Query(`WITH active AS (
		SELECT substr(rcpt_to, instr(rcpt_to, '@') + 1) AS domain, COUNT(*) AS n
		FROM queue WHERE status='sending' GROUP BY domain
	), ranked AS (
		SELECT q.id, COALESCE(a.n, 0) + row_number() OVER (
			PARTITION BY substr(q.rcpt_to, instr(q.rcpt_to, '@') + 1) ORDER BY q.id
		) AS slot
		FROM queue q LEFT JOIN active a ON a.domain = substr(q.rcpt_to, instr(q.rcpt_to, '@') + 1)
		WHERE q.status='pending' AND q.next_try<=?
	)
	UPDATE queue SET status='sending' WHERE id IN (
		SELECT id FROM ranked WHERE slot<=? ORDER BY slot, id LIMIT ?
	) RETURNING id, mail_from, rcpt_to, raw_path, status, attempts, last_error, next_try, created_at`,
		formatTime(time.Now()), perDomain, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []QueueItem
	for rows.Next() {
		item, err := scanQueue(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) MarkQueueSent(id int64) error {
	var path string
	err := s.db.QueryRow(`UPDATE queue SET status='sent', last_error='' WHERE id=? RETURNING raw_path`, id).Scan(&path)
	if err != nil {
		return err
	}
	return s.RemoveRawIfUnused(path)
}

func (s *Store) ReleaseDelivery(id int64) error {
	_, err := s.db.Exec(`UPDATE queue SET status='pending' WHERE id=? AND status='sending'`, id)
	return err
}

func (s *Store) MarkQueueFailed(id int64, attempts int, message string, permanent bool) (bool, error) {
	message = clipRunes(message, 400)
	status := "pending"
	next := time.Now().Add(backoff(attempts))
	final := permanent || attempts >= 8
	if final {
		status = "failed"
		next = time.Now()
	}
	_, err := s.db.Exec(`UPDATE queue SET status=?, attempts=?, last_error=?, next_try=? WHERE id=?`,
		status, attempts, message, formatTime(next), id)
	return final, err
}

func (s *Store) DeleteQueue(id int64) error {
	var path string
	err := s.db.QueryRow(`SELECT raw_path FROM queue WHERE id=? AND status IN ('pending','failed')`, id).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`DELETE FROM queue WHERE id=? AND status IN ('pending','failed')`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	s.RemoveRawIfUnused(path)
	return nil
}

func (s *DeliveryQueries) CountOutboundSince(from string, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM queue WHERE mail_from=? AND created_at>=?`, from, formatTime(since)).Scan(&n)
	return n, err
}

func (s *Store) ListBlocks(mailboxID int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT address FROM blocks WHERE mailbox_id=? ORDER BY address`, mailboxID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var addr string
		if err := rows.Scan(&addr); err != nil {
			return nil, err
		}
		out = append(out, addr)
	}
	return out, rows.Err()
}

func (s *Store) AddBlock(mailboxID int64, address string) error {
	address, err := mailutil.CanonicalEmail(address)
	if err != nil {
		return fmt.Errorf("地址无效")
	}
	_, err = s.db.Exec(`INSERT INTO blocks(mailbox_id, address, created_at) VALUES (?,?,?)`, mailboxID, address, formatTime(time.Now()))
	return wrapDB(err)
}

func (s *Store) DeleteBlock(mailboxID int64, address string) error {
	address, err := mailutil.CanonicalEmail(address)
	if err != nil {
		return fmt.Errorf("地址无效")
	}
	res, err := s.db.Exec(`DELETE FROM blocks WHERE mailbox_id=? AND address=?`, mailboxID, address)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *DeliveryQueries) IsBlocked(mailboxID int64, address string) (bool, error) {
	address, err := mailutil.CanonicalEmail(address)
	if err != nil {
		return false, nil
	}
	var n int
	err = s.db.QueryRow(`SELECT COUNT(*) FROM blocks WHERE mailbox_id=? AND address=?`, mailboxID, address).Scan(&n)
	return n > 0, err
}

func (s *Store) Bulk(mailboxID int64, ids []int64, action, folder string) error {
	if len(ids) == 0 || len(ids) > 100 {
		return fmt.Errorf("请选择 1 到 100 封信")
	}
	if action == "delete" {
		for _, id := range ids {
			if err := s.DeleteMessage(mailboxID, id); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		return nil
	}
	set := ""
	args := []any{}
	switch action {
	case "read":
		set = "is_read=1"
	case "unread":
		set = "is_read=0"
	case "star":
		set = "is_starred=1"
	case "unstar":
		set = "is_starred=0"
	case "move":
		if !ValidFolder(folder) || folder == "drafts" || folder == "starred" {
			return fmt.Errorf("文件夹不正确")
		}
		set = "folder=?"
		args = append(args, folder)
	default:
		return fmt.Errorf("操作不正确")
	}
	args = append(args, mailboxID)
	for _, id := range ids {
		args = append(args, id)
	}
	query := `UPDATE messages SET ` + set + ` WHERE mailbox_id=? AND id IN (` + placeholders(len(ids)) + `)`
	_, err := s.db.Exec(query, args...)
	return err
}

func (s *Store) Contacts(mailboxID int64) ([]Contact, error) {
	rows, err := s.db.Query(`SELECT from_addr, from_name, to_addrs, cc_addrs FROM messages WHERE mailbox_id=? AND folder!='drafts' ORDER BY id DESC LIMIT 300`, mailboxID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]Contact{}
	var order []string
	add := func(email, name string) {
		email = strings.ToLower(strings.TrimSpace(email))
		if email == "" || strings.Contains(email, " ") {
			return
		}
		if _, ok := seen[email]; ok {
			if seen[email].Name == "" && name != "" {
				seen[email] = Contact{Email: email, Name: name}
			}
			return
		}
		seen[email] = Contact{Email: email, Name: strings.TrimSpace(name)}
		order = append(order, email)
	}
	for rows.Next() {
		var from, name, to, cc string
		if err := rows.Scan(&from, &name, &to, &cc); err != nil {
			return nil, err
		}
		add(from, name)
		for _, addr := range splitList(to) {
			add(addr, "")
		}
		for _, addr := range splitList(cc) {
			add(addr, "")
		}
		if len(order) >= 80 {
			break
		}
	}
	out := make([]Contact, 0, len(order))
	for _, email := range order {
		out = append(out, seen[email])
	}
	return out, rows.Err()
}

func (s *DeliveryQueries) GetPrefs(mailboxID int64) (Prefs, error) {
	var sig, raw string
	err := s.db.QueryRow(`SELECT signature, rules FROM preferences WHERE mailbox_id=?`, mailboxID).Scan(&sig, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Prefs{Rules: []Rule{}}, nil
	}
	if err != nil {
		return Prefs{}, err
	}
	prefs := Prefs{Signature: sig, Rules: []Rule{}}
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &prefs.Rules)
	}
	if prefs.Rules == nil {
		prefs.Rules = []Rule{}
	}
	return prefs, nil
}

func (s *Store) SavePrefs(mailboxID int64, prefs Prefs) error {
	if prefs.Rules == nil {
		prefs.Rules = []Rule{}
	}
	raw, err := json.Marshal(prefs.Rules)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO preferences(mailbox_id, signature, rules) VALUES (?,?,?)
		ON CONFLICT(mailbox_id) DO UPDATE SET signature=excluded.signature, rules=excluded.rules`,
		mailboxID, prefs.Signature, string(raw))
	return err
}

func (s *Store) DraftFiles(mailboxID, id int64) ([]DraftFile, error) {
	var raw string
	err := s.db.QueryRow(`SELECT COALESCE(draft_files,'') FROM messages WHERE mailbox_id=? AND id=? AND folder='drafts'`, mailboxID, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw) == "" {
		return []DraftFile{}, nil
	}
	var files []DraftFile
	if err := json.Unmarshal([]byte(raw), &files); err != nil {
		return []DraftFile{}, nil
	}
	if files == nil {
		files = []DraftFile{}
	}
	return files, nil
}

func (s *Store) RetryQueue(id int64) error {
	res, err := s.db.Exec(`UPDATE queue SET status='pending', next_try=?, last_error='' WHERE id=? AND status IN ('failed','pending')`, formatTime(time.Now()), id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ListQueue(limit int) ([]QueueItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT id, mail_from, rcpt_to, raw_path, status, attempts, last_error, next_try, created_at
		FROM queue ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []QueueItem
	for rows.Next() {
		item, err := scanQueue(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if out == nil {
		out = []QueueItem{}
	}
	return out, rows.Err()
}

func (s *Store) Stats() (Stats, error) {
	var st Stats
	queries := []struct {
		dest *int
		sql  string
	}{
		{&st.Domains, `SELECT COUNT(*) FROM domains`},
		{&st.Mailboxes, `SELECT COUNT(*) FROM mailboxes`},
		{&st.Messages, `SELECT COUNT(*) FROM messages`},
		{&st.QueuePending, `SELECT COUNT(*) FROM queue WHERE status IN ('pending','sending')`},
		{&st.QueueFailed, `SELECT COUNT(*) FROM queue WHERE status='failed'`},
	}
	for _, q := range queries {
		if err := s.db.QueryRow(q.sql).Scan(q.dest); err != nil {
			return Stats{}, err
		}
	}
	return st, nil
}

func (s *Store) WriteRaw(data []byte) (string, error) {
	id, err := randomToken(16)
	if err != nil {
		return "", err
	}
	rel := filepath.ToSlash(filepath.Join("raw", id[:2], id[2:4], id+".eml"))
	full, err := s.safePath(rel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		return "", err
	}
	file, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		_ = os.Remove(full)
		return "", err
	}
	return rel, nil
}

func (s *Store) ReadRaw(rel string) ([]byte, error) {
	full, err := s.safePath(rel)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(full)
}

// releaseSentFiles also resumes cleanup interrupted after recording delivery.
func (s *Store) releaseSentFiles() error {
	var after string
	for {
		var path string
		err := s.db.QueryRow(`SELECT raw_path FROM queue INDEXED BY idx_queue_raw WHERE status='sent' AND raw_path>?
			ORDER BY raw_path LIMIT 1`, after).Scan(&path)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.RemoveRawIfUnused(path); err != nil {
			slog.Warn("回收已投递邮件原文失败", "err", err)
		}
		after = path
	}
}

func (s *Store) RemoveRawIfUnused(rel string) error {
	if strings.TrimSpace(rel) == "" {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Acquire the write lock before checking references. Keep sent history for rate limiting.
	if _, err = tx.Exec(`UPDATE queue SET raw_path='' WHERE status='sent' AND raw_path=?`, rel); err != nil {
		return err
	}
	var inUse bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM messages WHERE raw_path=?) OR
		EXISTS(SELECT 1 FROM queue WHERE raw_path=?)`, rel, rel).Scan(&inUse); err != nil {
		return err
	}
	if !inUse {
		full, err := s.safePath(rel)
		if err != nil {
			return err
		}
		if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) safePath(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" || strings.Contains(rel, "..") {
		return "", fmt.Errorf("路径不正确")
	}
	full := filepath.Join(s.dataDir, filepath.FromSlash(rel))
	root, err := filepath.Abs(s.dataDir)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(full)
	if err != nil {
		return "", err
	}
	relCheck, err := filepath.Rel(root, abs)
	if err != nil || strings.HasPrefix(relCheck, "..") {
		return "", fmt.Errorf("路径不正确")
	}
	return abs, nil
}

func (s *DeliveryQueries) otherActiveAdmins(except int64) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM mailboxes WHERE is_admin=1 AND active=1 AND id!=?`, except).Scan(&n)
	return n, err
}

func ValidFolder(folder string) bool {
	switch folder {
	case "inbox", "sent", "drafts", "trash", "spam":
		return true
	default:
		return false
	}
}

const mailboxSelect = `SELECT m.id, m.domain_id, d.name, m.local_part, m.email, m.display_name, m.password_hash, m.is_admin, m.active, m.quota_bytes, m.token_version, m.created_at
FROM mailboxes m JOIN domains d ON d.id=m.domain_id`

const messageListSelect = `SELECT id, mailbox_id, folder, from_addr, from_name, to_addrs, cc_addrs, bcc_addrs,
subject, snippet, '' , '' , attachments, raw_path, message_id, in_reply_to, thread_refs, is_read, is_starred, size, body_truncated, created_at, auth_summary FROM messages`

const messageDetailSelect = `SELECT id, mailbox_id, folder, from_addr, from_name, to_addrs, cc_addrs, bcc_addrs,
subject, snippet, body_text, body_html, attachments, raw_path, message_id, in_reply_to, thread_refs, is_read, is_starred, size, body_truncated, created_at, auth_summary FROM messages`

const schemaSQL = `
CREATE TABLE domains (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    active INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL
);
CREATE TABLE mailboxes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    domain_id INTEGER NOT NULL REFERENCES domains(id),
    local_part TEXT NOT NULL,
    email TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL DEFAULT '',
    password_hash TEXT NOT NULL,
    is_admin INTEGER NOT NULL DEFAULT 0,
    active INTEGER NOT NULL DEFAULT 1,
    quota_bytes INTEGER NOT NULL DEFAULT 0,
    token_version INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    UNIQUE(domain_id, local_part)
);
CREATE TABLE aliases (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    domain_id INTEGER NOT NULL REFERENCES domains(id),
    source TEXT NOT NULL,
    destinations TEXT NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE(domain_id, source)
);
CREATE TABLE messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    mailbox_id INTEGER NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
    folder TEXT NOT NULL,
    from_addr TEXT NOT NULL DEFAULT '',
    from_name TEXT NOT NULL DEFAULT '',
    to_addrs TEXT NOT NULL DEFAULT '',
    cc_addrs TEXT NOT NULL DEFAULT '',
    bcc_addrs TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '',
    snippet TEXT NOT NULL DEFAULT '',
    body_text TEXT NOT NULL DEFAULT '',
    body_html TEXT NOT NULL DEFAULT '',
    attachments TEXT NOT NULL DEFAULT '[]',
    raw_path TEXT NOT NULL DEFAULT '',
    message_id TEXT NOT NULL DEFAULT '',
    in_reply_to TEXT NOT NULL DEFAULT '',
    is_read INTEGER NOT NULL DEFAULT 0,
    is_starred INTEGER NOT NULL DEFAULT 0,
    size INTEGER NOT NULL DEFAULT 0,
    body_truncated INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    draft_files TEXT NOT NULL DEFAULT '',
    auth_summary TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_messages_list ON messages(mailbox_id, folder, id DESC);
CREATE INDEX idx_messages_raw ON messages(raw_path);
CREATE TABLE queue (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    mail_from TEXT NOT NULL,
    rcpt_to TEXT NOT NULL,
    raw_path TEXT NOT NULL,
    status TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    next_try TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX idx_queue_due ON queue(status, next_try);
CREATE TABLE blocks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    mailbox_id INTEGER NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
    address TEXT NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE(mailbox_id, address)
);
CREATE TABLE preferences (
    mailbox_id INTEGER PRIMARY KEY REFERENCES mailboxes(id) ON DELETE CASCADE,
    signature TEXT NOT NULL DEFAULT '',
    rules TEXT NOT NULL DEFAULT '[]'
);
`

type rower interface {
	Scan(dest ...any) error
}

func scanDomain(row rower) (Domain, error) {
	var d Domain
	var active int
	var created string
	err := row.Scan(&d.ID, &d.Name, &active, &created)
	d.Active = active == 1
	d.CreatedAt = parseTime(created)
	return d, err
}

func scanMailbox(row rower) (Mailbox, error) {
	var m Mailbox
	var admin, active int
	var created string
	err := row.Scan(&m.ID, &m.DomainID, &m.Domain, &m.LocalPart, &m.Email, &m.DisplayName, &m.PasswordHash, &admin, &active, &m.QuotaBytes, &m.TokenVersion, &created)
	m.IsAdmin = admin == 1
	m.Active = active == 1
	m.CreatedAt = parseTime(created)
	return m, err
}

func scanAlias(row rower) (Alias, error) {
	var a Alias
	var dest, created string
	err := row.Scan(&a.ID, &a.DomainID, &a.Domain, &a.Source, &dest, &created, &a.SendAs)
	if dest != "" {
		a.Destinations = strings.Split(dest, ",")
	} else {
		a.Destinations = []string{}
	}
	a.CreatedAt = parseTime(created)
	return a, err
}

func scanMessage(row rower) (Message, error) {
	var m Message
	var read, star, truncated int
	var att, created string
	err := row.Scan(&m.ID, &m.MailboxID, &m.Folder, &m.FromAddr, &m.FromName, &m.ToAddrs, &m.CcAddrs, &m.BccAddrs,
		&m.Subject, &m.Snippet, &m.BodyText, &m.BodyHTML, &att, &m.RawPath, &m.MessageID, &m.InReplyTo, &m.References,
		&read, &star, &m.Size, &truncated, &created, &m.AuthSummary)
	if err != nil {
		return Message{}, err
	}
	m.IsRead = read == 1
	m.IsStarred = star == 1
	m.Truncated = truncated == 1
	m.CreatedAt = parseTime(created)
	if att == "" {
		att = "[]"
	}
	if err := json.Unmarshal([]byte(att), &m.Attachments); err != nil {
		m.Attachments = []mailutil.Attachment{}
	}
	if m.Attachments == nil {
		m.Attachments = []mailutil.Attachment{}
	}
	return m, nil
}

func scanQueue(row rower) (QueueItem, error) {
	var q QueueItem
	var next, created string
	err := row.Scan(&q.ID, &q.MailFrom, &q.RcptTo, &q.RawPath, &q.Status, &q.Attempts, &q.LastError, &next, &created)
	q.NextTry = parseTime(next)
	q.CreatedAt = parseTime(created)
	return q, err
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func bint(v bool) int {
	if v {
		return 1
	}
	return 0
}

func wrapDB(err error) error {
	if err == nil {
		return nil
	}
	if strings.Contains(strings.ToLower(err.Error()), "unique") {
		return ErrConflict
	}
	return err
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func clipBytes(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	return s[:n], true
}

func placeholders(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = "?"
	}
	return strings.Join(parts, ",")
}

func splitList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\t'
	})
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func backoff(attempts int) time.Duration {
	steps := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 4 * time.Hour, 12 * time.Hour, 24 * time.Hour}
	idx := attempts - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(steps) {
		return 24 * time.Hour
	}
	return steps[idx]
}

func randomPassword(n int) (string, error) {
	const alphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	return randomFrom(alphabet, n)
}

func randomToken(n int) (string, error) {
	return randomFrom("0123456789abcdef", n*2)
}

func randomFrom(alphabet string, n int) (string, error) {
	buf := make([]byte, n)
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	for i := range buf {
		buf[i] = alphabet[int(raw[i])%len(alphabet)]
	}
	return string(buf), nil
}
