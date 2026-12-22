package web

import (
	"context"
	"net/http"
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
