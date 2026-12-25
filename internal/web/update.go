package web

import (
	"context"
	"net/http"

	"github.com/mahdiyari/jumpdeck/internal/update"
)

func (s *Server) updateStatus(w http.ResponseWriter, r *http.Request) error {
	st, err := s.updates.Status(r.Context(), r.URL.Query().Has("now"))
	if err != nil {
		return errf(http.StatusBadGateway, "%v", err)
	}
	writeJSON(w, http.StatusOK, st)
	return nil
}

func (s *Server) updateSettings(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		Off bool `json:"off"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if err := s.updates.SetOff(b.Off); err != nil {
		return err
	}
	return ok(w)
}

func (s *Server) installUpdate(w http.ResponseWriter, r *http.Request) error {
	if !s.backupMu.TryLock() {
		return errf(http.StatusConflict, "a backup, restore or update is already in progress")
	}
	installed := false
	err := streamSteps(w, r, func(ctx context.Context) (any, error) {
		if err := s.updates.Install(ctx); err != nil {
			return nil, errf(http.StatusBadGateway, "%v", err)
		}
		installed = true
		return nil, nil
	})
	if installed {
		close(s.cfg.Restart) // keeps backupMu: nothing else may start now
		return nil
	}
	s.backupMu.Unlock()
	return err
}

func (s *Server) goBack(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		Password string `json:"password"`
		KeepData bool   `json:"keepData"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if !s.backupMu.TryLock() {
		return errf(http.StatusConflict, "a backup, restore or update is already in progress")
	}
	_, err := s.checkPassword(r, b.Password)
	if err == nil {
		if _, _, e := update.AskBack(s.cfg.DataDir, b.KeepData); e != nil {
			err = errf(http.StatusConflict, "%v", e)
		}
	}
	if err != nil {
		s.backupMu.Unlock()
		return err
	}
	close(s.cfg.Restart) // keeps backupMu, as above; the restart waits for this response
	return ok(w)
}
