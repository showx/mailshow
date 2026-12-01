package store

import (
	"database/sql"
	"errors"
	"os"
)

// DeliveryQueries shares mailbox queries between SMTP validation and delivery transactions.
type DeliveryQueries struct {
	db interface {
		Exec(string, ...any) (sql.Result, error)
		Query(string, ...any) (*sql.Rows, error)
		QueryRow(string, ...any) *sql.Row
	}
}

// DeliverRaw writes a new original and commits all its database references together.
func (s *Store) DeliverRaw(raw []byte, fn func(*DeliveryQueries, string) error) error {
	rel, err := s.WriteRaw(raw)
	if err != nil {
		return err
	}
	// Until Commit is attempted the private new file cannot have any committed references.
	removeUncommitted := func(cause error) error {
		path, err := s.safePath(rel)
		if err == nil {
			err = os.Remove(path)
		}
		return errors.Join(cause, err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return removeUncommitted(err)
	}
	defer tx.Rollback()
	if err := fn(&DeliveryQueries{db: tx}, rel); err != nil {
		return removeUncommitted(err)
	}
	if err := tx.Commit(); err != nil {
		return errors.Join(err, s.RemoveRawIfUnused(rel))
	}
	return nil
}
