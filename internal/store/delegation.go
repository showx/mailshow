package store

import (
	"database/sql"
	"errors"
)

const delegationSchema = `
CREATE TABLE IF NOT EXISTS mailbox_delegations (
    actor_id INTEGER NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
    mailbox_id INTEGER NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
    PRIMARY KEY(actor_id, mailbox_id),
    CHECK(actor_id != mailbox_id)
);
CREATE INDEX IF NOT EXISTS idx_delegations_mailbox ON mailbox_delegations(mailbox_id);
CREATE TABLE IF NOT EXISTS alias_senders (
    alias_id INTEGER PRIMARY KEY REFERENCES aliases(id) ON DELETE CASCADE,
    mailbox_id INTEGER NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_alias_senders_mailbox ON alias_senders(mailbox_id);
`

// ListDelegatedMailboxIDs includes disabled targets so administrators can revoke dormant grants.
func (s *Store) ListDelegatedMailboxIDs(actorID int64) ([]int64, error) {
	rows, err := s.db.Query(`SELECT g.mailbox_id FROM mailboxes m
		LEFT JOIN mailbox_delegations g ON g.actor_id=m.id
		WHERE m.id=? ORDER BY g.mailbox_id`, actorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	found := false
	for rows.Next() {
		found = true
		var id sql.NullInt64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id.Valid {
			ids = append(ids, id.Int64)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotFound
	}
	return ids, nil
}

func (s *Store) ReplaceDelegatedMailboxes(actorID int64, targetIDs []int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM mailboxes WHERE id=?)`, actorID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM mailbox_delegations WHERE actor_id=?`, actorID); err != nil {
		return err
	}
	seen := make(map[int64]bool, len(targetIDs))
	for _, id := range targetIDs {
		if id == actorID {
			return errors.New("本人邮箱已经可以访问")
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		res, err := tx.Exec(`INSERT INTO mailbox_delegations(actor_id, mailbox_id)
			SELECT ?, id FROM mailboxes WHERE id=?`, actorID, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
	}
	return tx.Commit()
}

const activeGrants = `SELECT g.mailbox_id FROM mailbox_delegations g
	JOIN mailboxes actor ON actor.id=g.actor_id JOIN domains ad ON ad.id=actor.domain_id
	WHERE actor.id=? AND actor.active=1 AND ad.active=1`

func (s *Store) ListDelegatedMailboxes(actorID int64) ([]Mailbox, error) {
	rows, err := s.db.Query(mailboxSelect+` WHERE m.active=1 AND d.active=1
		AND m.id IN (`+activeGrants+`) ORDER BY m.email`, actorID)
	if err != nil {
		return nil, err
	}
	return readMailboxes(rows)
}

// Check the grant and load the selected mailbox from the same database snapshot.
func (s *Store) GetDelegatedMailbox(actorID, mailboxID int64) (*Mailbox, error) {
	row := s.db.QueryRow(mailboxSelect+` WHERE m.id=? AND m.active=1 AND d.active=1
		AND m.id IN (`+activeGrants+`)`, mailboxID, actorID)
	box, err := scanMailbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	box.PasswordHash = ""
	return &box, nil
}

func (s *DeliveryQueries) CanAccessMailbox(actorID, mailboxID int64) (bool, error) {
	var allowed bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM mailboxes m JOIN domains d ON d.id=m.domain_id
		WHERE m.id=? AND m.active=1 AND (m.id=? OR (d.active=1 AND m.id IN (`+activeGrants+`))))`,
		mailboxID, actorID, actorID).Scan(&allowed)
	return allowed, err
}

// A grant is tied to the recipient's ID, so recreating a mailbox does not restore its grants.
// A real mailbox always takes precedence over an alias in inbound resolution.
const eligibleAliasTarget = ` FROM aliases a JOIN domains ad ON ad.id=a.domain_id
	JOIN mailboxes m ON m.email=a.destinations JOIN domains md ON md.id=m.domain_id
	WHERE a.source!='*' AND ad.active=1 AND m.active=1 AND md.active=1
	AND NOT EXISTS(SELECT 1 FROM mailboxes shadow WHERE shadow.domain_id=a.domain_id AND shadow.local_part=a.source)`

func (s *DeliveryQueries) SenderAliases(mailboxID int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT a.source || '@' || ad.name`+eligibleAliasTarget+`
		AND m.id=? AND a.id IN (SELECT alias_id FROM alias_senders WHERE mailbox_id=?)
		ORDER BY ad.name, a.source`, mailboxID, mailboxID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return nil, err
		}
		out = append(out, email)
	}
	return out, rows.Err()
}

func setAliasSendAs(tx *sql.Tx, aliasID int64, enabled bool) error {
	if !enabled {
		_, err := tx.Exec(`DELETE FROM alias_senders WHERE alias_id=?`, aliasID)
		return err
	}
	res, err := tx.Exec(`INSERT INTO alias_senders(alias_id, mailbox_id)
		SELECT a.id, m.id`+eligibleAliasTarget+` AND a.id=?
		ON CONFLICT(alias_id) DO UPDATE SET mailbox_id=excluded.mailbox_id`, aliasID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("发件别名必须是启用域名下的独立地址，且只直接指向一个启用的本站邮箱")
	}
	return nil
}

func (s *Store) SetAliasSendAs(aliasID int64, enabled bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := DeliveryQueries{db: tx}
	if _, err := q.GetAlias(aliasID); err != nil {
		return err
	}
	if err := setAliasSendAs(tx, aliasID, enabled); err != nil {
		return err
	}
	return tx.Commit()
}
