package server

import (
	"log/slog"
	"net/http"

	"github.com/o-ga09/go-llama-chat/internal/profile"
)

type profileResponse struct {
	User  profile.User `json:"user"`
	Agent struct {
		Icon string `json:"icon"`
	} `json:"agent"`
	Google struct {
		// ClientID が空なら、画面はGoogle連携を表示しない。
		ClientID string `json:"clientId"`
		Linked   bool   `json:"linked"`
	} `json:"google"`
}

func (s *server) writeProfile(w http.ResponseWriter, p profile.Profile, err error) {
	if err != nil {
		slog.Error("profile repository", "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	var res profileResponse
	res.User = p.User()
	res.Agent.Icon = p.AgentIcon
	res.Google.ClientID = s.GoogleClientID
	res.Google.Linked = p.Google != nil
	writeJSON(w, http.StatusOK, res)
}

func (s *server) getProfile(w http.ResponseWriter, r *http.Request) {
	p, err := s.Profiles.Get(r.Context())
	s.writeProfile(w, p, err)
}

func (s *server) putIcon(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Icon string `json:"icon"`
	}
	if err := decodeJSON(w, r, &req); err != nil || profile.ValidateIcon(req.Icon) != nil {
		writeError(w, http.StatusBadRequest, "icon must be a small PNG, JPEG, or WebP data URL")
		return
	}
	s.setIcon(w, r, req.Icon)
}

func (s *server) deleteIcon(w http.ResponseWriter, r *http.Request) {
	s.setIcon(w, r, "")
}

func (s *server) setIcon(w http.ResponseWriter, r *http.Request, icon string) {
	var set func(*profile.Profile)
	switch r.PathValue("owner") {
	case "user":
		set = func(p *profile.Profile) { p.UserIcon = icon }
	case "agent":
		set = func(p *profile.Profile) { p.AgentIcon = icon }
	default:
		writeError(w, http.StatusNotFound, "icon owner must be user or agent")
		return
	}
	p, err := s.Profiles.Update(r.Context(), set)
	s.writeProfile(w, p, err)
}

// putGoogleAccount は表示用の名前と画像を保存する。
// ログインではなく表示にしか使わないため、IDトークンの検証はしない。
// アクセス制限に使うときは、サーバー側でIDトークンを受け取って検証すること。
func (s *server) putGoogleAccount(w http.ResponseWriter, r *http.Request) {
	var account profile.GoogleAccount
	if err := decodeJSON(w, r, &account); err != nil || account.Validate() != nil {
		writeError(w, http.StatusBadRequest, "picture must be an https URL")
		return
	}
	p, err := s.Profiles.Update(r.Context(), func(p *profile.Profile) { p.Google = &account })
	s.writeProfile(w, p, err)
}

func (s *server) deleteGoogleAccount(w http.ResponseWriter, r *http.Request) {
	p, err := s.Profiles.Update(r.Context(), func(p *profile.Profile) { p.Google = nil })
	s.writeProfile(w, p, err)
}
