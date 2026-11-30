package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
	IsRead      bool                  `json:"is_read"`
	IsStarred   bool                  `json:"is_starred"`
	Size        int64                 `json:"size"`
	Truncated   bool                  `json:"truncated"`
	CreatedAt   time.Time             `json:"created_at"`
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
	Read        bool
	Size        int64
	Truncated   bool
	CreatedAt   time.Time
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
	abs, err := filepath.Abs(filepath.Join(dataDir, "mailshow.db"))
	if err != nil {
		return nil, err
	}
	dsn := "file:" + filepath.ToSlash(abs) + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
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
	st := &Store{db: db, dataDir: dataDir}
	if err := st.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return st, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var version int
	err := s.db.QueryRow(`SELECT version FROM schema_version LIMIT 1`).Scan(&version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if version >= 1 {
		return nil
	}
	if _, err := s.db.Exec(schemaSQL); err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO schema_version(version) VALUES (1)`)
	return err
}

func (s *Store) BootstrapAdmin(email, password, name string) (created bool, generated string, err error) {
	email, err = mailutil.CanonicalEmail(email)
	if err != nil {
		return false, "", err
	}
	if _, err := s.GetMailboxByEmail(email); err == nil {
		return false, "", nil
	} else if !errors.Is(err, ErrNotFound) {
		return false, "", err
	}
	if password == "" {
		password, err = randomPassword(16)
		if err != nil {
			return false, "", err
		}
		generated = password
	}
	local, domain, err := mailutil.Split(email)
	if err != nil {
		return false, "", err
	}
	d, err := s.GetDomainByName(domain)
	if errors.Is(err, ErrNotFound) {
		d, err = s.CreateDomain(domain)
	}
	if err != nil {
		return false, "", err
	}
	if strings.TrimSpace(name) == "" {
		name = "管理员"
	}
	_, err = s.CreateMailbox(d.ID, local, name, password, true, 0)
	if err != nil {
		return false, "", err
	}
	return true, generated, nil
}

func (s *Store) CreateDomain(name string) (*Domain, error) {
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

func (s *Store) GetDomain(id int64) (*Domain, error) {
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

func (s *Store) GetDomainByName(name string) (*Domain, error) {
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

func (s *Store) CreateMailbox(domainID int64, local, display, password string, admin bool, quota int64) (*Mailbox, error) {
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
	mb, err := s.GetMailbox(id)
	if err != nil {
		return nil, err
	}
	display := mb.DisplayName
	admin := mb.IsAdmin
	active := mb.Active
	quota := mb.QuotaBytes
	if patch.DisplayName != nil {
		display = strings.TrimSpace(*patch.DisplayName)
	}
	if patch.IsAdmin != nil {
		admin = *patch.IsAdmin
	}
	if patch.Active != nil {
		active = *patch.Active
	}
	if patch.QuotaBytes != nil {
		quota = *patch.QuotaBytes
	}
	if mb.IsAdmin && mb.Active && (!admin || !active) {
		others, err := s.otherActiveAdmins(id)
		if err != nil {
			return nil, err
		}
		if others == 0 {
			return nil, ErrLastAdmin
		}
	}
	if patch.Password != nil {
		if len(*patch.Password) < 8 {
			return nil, fmt.Errorf("密码至少 8 位")
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(*patch.Password), HashCost)
		if err != nil {
			return nil, err
		}
		_, err = s.db.Exec(`UPDATE mailboxes SET display_name=?, is_admin=?, active=?, quota_bytes=?, password_hash=?, token_version=token_version+1 WHERE id=?`,
			display, bint(admin), bint(active), quota, string(hash), id)
		if err != nil {
			return nil, err
		}
		return s.GetMailbox(id)
	}
	_, err = s.db.Exec(`UPDATE mailboxes SET display_name=?, is_admin=?, active=?, quota_bytes=? WHERE id=?`,
		display, bint(admin), bint(active), quota, id)
	if err != nil {
		return nil, err
	}
	return s.GetMailbox(id)
}

func (s *Store) DeleteMailbox(id int64) error {
	mb, err := s.GetMailbox(id)
	if err != nil {
		return err
	}
	if mb.IsAdmin && mb.Active {
		others, err := s.otherActiveAdmins(id)
		if err != nil {
			return err
		}
		if others == 0 {
			return ErrLastAdmin
		}
	}
	rows, err := s.db.Query(`SELECT raw_path FROM messages WHERE mailbox_id=? AND raw_path!=''`, id)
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
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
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

func (s *Store) GetMailbox(id int64) (*Mailbox, error) {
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

func (s *Store) GetMailboxByEmail(email string) (*Mailbox, error) {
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

func (s *Store) Usage(mailboxID int64) (int64, error) {
	var n sql.NullInt64
	err := s.db.QueryRow(`SELECT COALESCE(SUM(size), 0) FROM messages WHERE mailbox_id=?`, mailboxID).Scan(&n)
	return n.Int64, err
}

func (s *Store) CreateAlias(domainID int64, source string, destinations []string) (*Alias, error) {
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
	if _, err := s.FindAlias(domain.ID, source); err == nil {
		return nil, ErrConflict
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	now := formatTime(time.Now())
	res, err := s.db.Exec(`INSERT INTO aliases(domain_id, source, destinations, created_at) VALUES (?,?,?,?)`,
		domain.ID, source, strings.Join(dests, ","), now)
	if err != nil {
		return nil, wrapDB(err)
	}
	id, _ := res.LastInsertId()
	return s.GetAlias(id)
}

func (s *Store) ListAliases() ([]Alias, error) {
	rows, err := s.db.Query(`SELECT a.id, a.domain_id, d.name, a.source, a.destinations, a.created_at
		FROM aliases a JOIN domains d ON d.id=a.domain_id ORDER BY d.name, a.source`)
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

func (s *Store) GetAlias(id int64) (*Alias, error) {
	row := s.db.QueryRow(`SELECT a.id, a.domain_id, d.name, a.source, a.destinations, a.created_at
		FROM aliases a JOIN domains d ON d.id=a.domain_id WHERE a.id=?`, id)
	a, err := scanAlias(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *Store) FindAlias(domainID int64, source string) (*Alias, error) {
	row := s.db.QueryRow(`SELECT a.id, a.domain_id, d.name, a.source, a.destinations, a.created_at
		FROM aliases a JOIN domains d ON d.id=a.domain_id WHERE a.domain_id=? AND a.source=?`, domainID, source)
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

func (s *Store) AddMessage(m NewMessage) (int64, error) {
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
	text, textCut := clipBytes(m.Text, 200_000)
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
		in_reply_to, is_read, is_starred, size, body_truncated, created_at
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,?,?,?)`,
		m.MailboxID, m.Folder, m.FromAddr, m.FromName, m.ToAddrs, m.CcAddrs, m.BccAddrs,
		m.Subject, snippet, text, htmlBody, string(att), m.RawPath, m.MessageID,
		m.InReplyTo, bint(m.Read), m.Size, bint(truncated), formatTime(m.CreatedAt))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) SaveDraft(mailboxID, id int64, m NewMessage) (int64, error) {
	m.MailboxID = mailboxID
	m.Folder = "drafts"
	m.Read = true
	if id == 0 {
		return s.AddMessage(m)
	}
	snippet := mailutil.Snippet(m.Text)
	text, _ := clipBytes(m.Text, 200_000)
	res, err := s.db.Exec(`UPDATE messages SET from_addr=?, from_name=?, to_addrs=?, cc_addrs=?, bcc_addrs=?, subject=?, snippet=?, body_text=?, size=?, created_at=?
		WHERE id=? AND mailbox_id=? AND folder='drafts'`,
		m.FromAddr, m.FromName, m.ToAddrs, m.CcAddrs, m.BccAddrs, m.Subject, snippet, text, m.Size, formatTime(time.Now()), id, mailboxID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return 0, ErrNotFound
	}
	return id, nil
}

func (s *Store) DiscardDraft(mailboxID, id int64) error {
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

func (s *Store) Enqueue(from, to, rawPath string) error {
	now := formatTime(time.Now())
	_, err := s.db.Exec(`INSERT INTO queue(mail_from, rcpt_to, raw_path, status, attempts, last_error, next_try, created_at) VALUES (?,?,?,'pending',0,'',?,?)`,
		from, to, rawPath, now, now)
	return err
}

func (s *Store) ResetSending() error {
	_, err := s.db.Exec(`UPDATE queue SET status='pending' WHERE status='sending'`)
	return err
}

func (s *Store) ClaimDue(limit int) ([]QueueItem, error) {
	if limit <= 0 {
		limit = 20
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id, mail_from, rcpt_to, raw_path, status, attempts, last_error, next_try, created_at
		FROM queue WHERE status='pending' AND next_try<=? ORDER BY id LIMIT ?`, formatTime(time.Now()), limit)
	if err != nil {
		return nil, err
	}
	var items []QueueItem
	for rows.Next() {
		item, err := scanQueue(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range items {
		res, err := tx.Exec(`UPDATE queue SET status='sending' WHERE id=? AND status='pending'`, items[i].ID)
		if err != nil {
			return nil, err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			items[i].ID = 0
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out := items[:0]
	for _, item := range items {
		if item.ID != 0 {
			out = append(out, item)
		}
	}
	if out == nil {
		out = []QueueItem{}
	}
	return out, nil
}

func (s *Store) MarkQueueSent(id int64) error {
	_, err := s.db.Exec(`UPDATE queue SET status='sent', last_error='' WHERE id=?`, id)
	return err
}

func (s *Store) MarkQueueFailed(id int64, attempts int, message string) error {
	message = clipRunes(message, 400)
	status := "pending"
	next := time.Now().Add(backoff(attempts))
	if attempts >= 8 {
		status = "failed"
		next = time.Now()
	}
	_, err := s.db.Exec(`UPDATE queue SET status=?, attempts=?, last_error=?, next_try=? WHERE id=?`,
		status, attempts, message, formatTime(next), id)
	return err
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
	if err := os.WriteFile(full, data, 0600); err != nil {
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

func (s *Store) RemoveRawIfUnused(rel string) {
	if strings.TrimSpace(rel) == "" {
		return
	}
	var messages, queued int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE raw_path=?`, rel).Scan(&messages)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM queue WHERE raw_path=?`, rel).Scan(&queued)
	if messages+queued > 0 {
		return
	}
	if full, err := s.safePath(rel); err == nil {
		_ = os.Remove(full)
	}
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

func (s *Store) otherActiveAdmins(except int64) (int, error) {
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
subject, snippet, '' , '' , attachments, raw_path, message_id, in_reply_to, is_read, is_starred, size, body_truncated, created_at FROM messages`

const messageDetailSelect = `SELECT id, mailbox_id, folder, from_addr, from_name, to_addrs, cc_addrs, bcc_addrs,
subject, snippet, body_text, body_html, attachments, raw_path, message_id, in_reply_to, is_read, is_starred, size, body_truncated, created_at FROM messages`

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
    created_at TEXT NOT NULL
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
	err := row.Scan(&a.ID, &a.DomainID, &a.Domain, &a.Source, &dest, &created)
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
		&m.Subject, &m.Snippet, &m.BodyText, &m.BodyHTML, &att, &m.RawPath, &m.MessageID, &m.InReplyTo,
		&read, &star, &m.Size, &truncated, &created)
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
