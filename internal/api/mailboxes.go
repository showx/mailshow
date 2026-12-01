package api

import (
	"net/http"

	"mailshow/internal/store"
)

// The login identity stays separate from the mailbox being operated on.
type actorKey struct{}

func delegatedActor(r *http.Request) *store.Mailbox {
	actor, _ := r.Context().Value(actorKey{}).(*store.Mailbox)
	return actor
}

func (s *Server) accessibleMailboxes(w http.ResponseWriter, _ *http.Request, actor *store.Mailbox, _ map[string]string) {
	others, err := s.store.ListDelegatedMailboxes(actor.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	type choice struct {
		ID          int64  `json:"id"`
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
	}
	items := []choice{{actor.ID, actor.Email, actor.DisplayName}}
	for _, mb := range others {
		items = append(items, choice{mb.ID, mb.Email, mb.DisplayName})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) senders(w http.ResponseWriter, _ *http.Request, mb *store.Mailbox, _ map[string]string) {
	aliases, err := s.store.SenderAliases(mb.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": append([]string{mb.Email}, aliases...)})
}
