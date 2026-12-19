package web

import (
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mahdiyari/jumpdeck/internal/store"
)

type snippetView struct {
	ID      int64  `json:"id"`
	HostID  int64  `json:"hostId"`
	Name    string `json:"name"`
	Command string `json:"command"`
}

type historyView struct {
	ID      int64  `json:"id"`
	HostID  int64  `json:"hostId"`
	Command string `json:"command"`
	At      int64  `json:"at"`
}

func (s *Server) sealCommand(command string) ([]byte, error) {
	if strings.TrimSpace(command) == "" || utf8.RuneCountInString(command) > 8192 {
		return nil, errf(400, "command required (up to 8192 characters)")
	}
	if strings.IndexFunc(command, unicode.IsControl) >= 0 {
		return nil, errf(400, "command must be a single line without control characters")
	}
	return s.v.Seal([]byte(command))
}

func (s *Server) listSnippets(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	rows, err := s.st.Snippets()
	if err != nil {
		return err
	}
	out := make([]snippetView, len(rows))
	for i, row := range rows {
		name, err := s.v.Open(row.NameEnc)
		if err != nil {
			return err
		}
		command, err := s.v.Open(row.CommandEnc)
		if err != nil {
			return err
		}
		out[i] = snippetView{row.ID, row.HostID, string(name), string(command)}
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) saveSnippet(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	var b snippetView
	if err := readJSON(r, &b); err != nil {
		return err
	}
	row := store.Snippet{HostID: b.HostID}
	if r.Method == http.MethodPut {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		if id <= 0 {
			return store.ErrNotFound
		}
		row.ID = id
	}
	if b.HostID < 0 {
		return errf(400, "invalid host")
	}
	b.Name = strings.TrimSpace(b.Name)
	if b.Name == "" || utf8.RuneCountInString(b.Name) > 100 {
		return errf(400, "name required (up to 100 characters)")
	}
	var err error
	if row.CommandEnc, err = s.sealCommand(b.Command); err != nil {
		return err
	}
	if row.NameEnc, err = s.v.Seal([]byte(b.Name)); err != nil {
		return err
	}
	if err := s.st.SaveSnippet(&row); err != nil {
		return err
	}
	b.ID = row.ID
	writeJSON(w, 200, b)
	return nil
}

func (s *Server) deleteSnippet(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := s.st.DeleteSnippet(id); err != nil {
		return err
	}
	return ok(w)
}

func (s *Server) listHistory(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	rows, err := s.st.History()
	if err != nil {
		return err
	}
	out := make([]historyView, len(rows))
	for i, row := range rows {
		command, err := s.v.Open(row.CommandEnc)
		if err != nil {
			return err
		}
		out[i] = historyView{row.ID, row.HostID, string(command), row.At}
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) addHistory(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	var b historyView
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if b.HostID <= 0 {
		return errf(400, "host required")
	}
	command, err := s.sealCommand(b.Command)
	if err != nil {
		return err
	}
	row := store.HistoryEntry{HostID: b.HostID, CommandEnc: command}
	if err := s.st.AddHistory(&row); err != nil {
		return err
	}
	b.ID, b.At = row.ID, row.At
	writeJSON(w, 200, b)
	return nil
}

func (s *Server) deleteHistory(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := s.st.DeleteHistory(id); err != nil {
		return err
	}
	return ok(w)
}

func (s *Server) clearHistory(w http.ResponseWriter, r *http.Request) error {
	if err := s.st.ClearHistory(); err != nil {
		return err
	}
	return ok(w)
}
