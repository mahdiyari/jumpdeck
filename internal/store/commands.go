package store

import "time"

type Snippet struct {
	ID, HostID          int64 // HostID zero means global.
	NameEnc, CommandEnc []byte
}

func (s *Store) Snippets() ([]Snippet, error) {
	rows, err := s.db.Query("SELECT id, coalesce(host_id, 0), name_enc, command_enc FROM snippets ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Snippet{}
	for rows.Next() {
		var sn Snippet
		if err := rows.Scan(&sn.ID, &sn.HostID, &sn.NameEnc, &sn.CommandEnc); err != nil {
			return nil, err
		}
		out = append(out, sn)
	}
	return out, rows.Err()
}

func (s *Store) SaveSnippet(sn *Snippet) error {
	if sn.ID == 0 {
		return notFound(s.db.QueryRow(`INSERT INTO snippets (host_id, name_enc, command_enc)
			SELECT nullif(?1, 0), ?2, ?3 WHERE ?1 = 0 OR EXISTS (SELECT 1 FROM hosts WHERE id = ?1)
			RETURNING id`, sn.HostID, sn.NameEnc, sn.CommandEnc).Scan(&sn.ID))
	}
	return affected(s.db.Exec(`UPDATE snippets SET host_id = nullif(?1, 0), name_enc = ?2, command_enc = ?3
		WHERE id = ?4 AND (?1 = 0 OR EXISTS (SELECT 1 FROM hosts WHERE id = ?1))`,
		sn.HostID, sn.NameEnc, sn.CommandEnc, sn.ID))
}

func (s *Store) DeleteSnippet(id int64) error {
	return affected(s.db.Exec("DELETE FROM snippets WHERE id = ?", id))
}

type HistoryEntry struct {
	ID, HostID int64
	CommandEnc []byte
	At         int64 // Unix milliseconds
}

func (s *Store) History() ([]HistoryEntry, error) {
	rows, err := s.db.Query("SELECT id, host_id, command_enc, at FROM command_history ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HistoryEntry{}
	for rows.Next() {
		var h HistoryEntry
		if err := rows.Scan(&h.ID, &h.HostID, &h.CommandEnc, &h.At); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) AddHistory(h *HistoryEntry) error {
	h.At = time.Now().UnixMilli()
	return notFound(s.db.QueryRow(`INSERT INTO command_history (host_id, command_enc, at)
		SELECT id, ?, ? FROM hosts WHERE id = ? RETURNING id`, h.CommandEnc, h.At, h.HostID).Scan(&h.ID))
}

func (s *Store) DeleteHistory(id int64) error {
	return affected(s.db.Exec("DELETE FROM command_history WHERE id = ?", id))
}

func (s *Store) ClearHistory() error {
	_, err := s.db.Exec("DELETE FROM command_history")
	return err
}
