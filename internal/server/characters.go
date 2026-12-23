package server

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"

	"github.com/stevelittlefish/lemon-chat/internal/store"
)

type characterWithMessages struct {
	store.Character
	HiddenMessages []store.CharacterHiddenMessage `json:"hidden_messages"`
}

func (s *Server) handleListCharacters(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	chars, err := s.store.ListCharacters(user.ID, user.IsAdmin)
	if err != nil {
		internalError(w, err)
		return
	}
	// ModelAvailable lets pickers grey out shared characters whose model this
	// user may not use (restricted models); sending to them is refused anyway.
	type characterListItem struct {
		store.Character
		ModelAvailable bool `json:"model_available"`
	}
	items := make([]characterListItem, 0, len(chars))
	for _, c := range chars {
		items = append(items, characterListItem{Character: c, ModelAvailable: s.userCanUseModel(user, c.Model)})
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleGetCharacter(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	char, err := s.store.GetCharacter(id)
	if notFoundOr500(w, err) {
		return
	}
	if char.Visibility == "private" && char.CreatedBy != user.ID && !user.IsAdmin {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	hiddenMsgs, err := s.store.ListCharacterHiddenMessages(id)
	if err != nil {
		internalError(w, err)
		return
	}
	if hiddenMsgs == nil {
		hiddenMsgs = []store.CharacterHiddenMessage{}
	}
	writeJSON(w, http.StatusOK, characterWithMessages{Character: *char, HiddenMessages: hiddenMsgs})
}

func (s *Server) handleCreateCharacter(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req struct {
		Name            string                         `json:"name"`
		Model           string                         `json:"model"`
		SystemPrompt    *string                        `json:"system_prompt"`
		FirstMessage    *string                        `json:"first_message"`
		TitlePrompt     *string                        `json:"title_prompt"`
		Visibility      string                         `json:"visibility"`
		AutoTitle       bool                           `json:"auto_title"`
		Tools           []string                       `json:"tools"`
		LoadMemories    bool                           `json:"load_memories"`
		ReasoningEffort string                         `json:"reasoning_effort"`
		HiddenMessages  []store.CharacterHiddenMessage `json:"hidden_messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	if req.Name == "" || req.Model == "" {
		writeError(w, http.StatusBadRequest, "name and model are required")
		return
	}
	if s.denyRestrictedModel(w, user, req.Model) {
		return
	}
	if !s.refuseUnlistedReasoning(w, req.Model, req.ReasoningEffort) {
		return
	}
	if !validVisibility(req.Visibility) {
		req.Visibility = "private"
	}
	char, err := s.store.CreateCharacter(req.Name, req.Model, req.SystemPrompt, req.FirstMessage, req.TitlePrompt, user.ID, req.Visibility, req.AutoTitle, req.Tools)
	if err != nil {
		internalError(w, err)
		return
	}
	if req.LoadMemories {
		if err := s.store.SetCharacterLoadMemories(char.ID, true); err != nil {
			internalError(w, err)
			return
		}
		char.LoadMemories = true
	}
	if req.ReasoningEffort != "" {
		if err := s.store.SetCharacterReasoningEffort(char.ID, req.ReasoningEffort); err != nil {
			internalError(w, err)
			return
		}
		char.ReasoningEffort = req.ReasoningEffort
	}
	if len(req.HiddenMessages) > 0 {
		if err := s.store.ReplaceCharacterHiddenMessages(char.ID, req.HiddenMessages); err != nil {
			internalError(w, err)
			return
		}
	}
	log.Printf("Creating character id=%d name=%q user_id=%d", char.ID, char.Name, user.ID)
	writeJSON(w, http.StatusCreated, char)
}

func (s *Server) handleUpdateCharacter(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	existing, err := s.store.GetCharacter(id)
	if notFoundOr500(w, err) {
		return
	}

	isOwnerOrAdmin := existing.CreatedBy == user.ID || user.IsAdmin
	canEdit := isOwnerOrAdmin || existing.Visibility == "readwrite"
	if !canEdit {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}

	// Seed with existing values so partial updates work.
	req := struct {
		Name            string                          `json:"name"`
		Model           string                          `json:"model"`
		SystemPrompt    *string                         `json:"system_prompt"`
		FirstMessage    *string                         `json:"first_message"`
		TitlePrompt     *string                         `json:"title_prompt"`
		Visibility      string                          `json:"visibility"`
		AutoTitle       bool                            `json:"auto_title"`
		Tools           []string                        `json:"tools"`
		LoadMemories    bool                            `json:"load_memories"`
		ReasoningEffort *string                         `json:"reasoning_effort"`
		HiddenMessages  *[]store.CharacterHiddenMessage `json:"hidden_messages"`
	}{
		Name:         existing.Name,
		Model:        existing.Model,
		SystemPrompt: existing.SystemPrompt,
		FirstMessage: existing.FirstMessage,
		TitlePrompt:  existing.TitlePrompt,
		Visibility:   existing.Visibility,
		AutoTitle:    existing.AutoTitle,
		Tools:        existing.Tools,
		LoadMemories: existing.LoadMemories,
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	if req.Name == "" || req.Model == "" {
		writeError(w, http.StatusBadRequest, "name and model are required")
		return
	}
	// Keeping a restricted model someone else chose is fine (the user still
	// can't chat with it); switching to one is not.
	if req.Model != existing.Model && s.denyRestrictedModel(w, user, req.Model) {
		return
	}
	// A level that was sent must be one the model lists. One left over from
	// before a model change is dropped rather than refused.
	reasoning := existing.ReasoningEffort
	if req.ReasoningEffort != nil {
		if !s.refuseUnlistedReasoning(w, req.Model, *req.ReasoningEffort) {
			return
		}
		reasoning = *req.ReasoningEffort
	} else if m := s.cfg.ModelByName(req.Model); reasoning != "" && (m == nil || !m.HasReasoning(reasoning)) {
		reasoning = ""
	}
	// Only owner or admin may change visibility.
	if !isOwnerOrAdmin {
		req.Visibility = existing.Visibility
	} else if !validVisibility(req.Visibility) {
		req.Visibility = existing.Visibility
	}
	if existing.IsDefault && req.Visibility == "private" {
		writeError(w, http.StatusBadRequest, "cannot set visibility to private while this is the default character")
		return
	}
	if existing.IsRecommended && req.Visibility == "private" {
		writeError(w, http.StatusBadRequest, "cannot set visibility to private while this character is recommended")
		return
	}
	log.Printf("Updating character id=%d name=%q user_id=%d", id, req.Name, user.ID)
	if err := s.store.UpdateCharacter(id, req.Name, req.Model, req.SystemPrompt, req.FirstMessage, req.TitlePrompt, req.Visibility, req.AutoTitle, req.Tools); err != nil {
		internalError(w, err)
		return
	}
	if req.LoadMemories != existing.LoadMemories {
		if err := s.store.SetCharacterLoadMemories(id, req.LoadMemories); err != nil {
			internalError(w, err)
			return
		}
	}
	if reasoning != existing.ReasoningEffort {
		if err := s.store.SetCharacterReasoningEffort(id, reasoning); err != nil {
			internalError(w, err)
			return
		}
	}
	if req.HiddenMessages != nil {
		if err := s.store.ReplaceCharacterHiddenMessages(id, *req.HiddenMessages); err != nil {
			internalError(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// refuseUnlistedReasoning writes a 400 and returns false when level is set
// but isn't one of the model's reasoning levels. "" (the model's default) is
// always accepted.
func (s *Server) refuseUnlistedReasoning(w http.ResponseWriter, modelName, level string) bool {
	if level == "" {
		return true
	}
	if m := s.cfg.ModelByName(modelName); m != nil && m.HasReasoning(level) {
		return true
	}
	writeError(w, http.StatusBadRequest, fmt.Sprintf("reasoning level %q is not offered by %s", level, modelName))
	return false
}

func (s *Server) handleDeleteCharacter(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	existing, err := s.store.GetCharacter(id)
	if notFoundOr500(w, err) {
		return
	}
	// Only owner or admin may delete.
	if existing.CreatedBy != user.ID && !user.IsAdmin {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	log.Printf("Deleting character id=%d name=%q user_id=%d", existing.ID, existing.Name, user.ID)
	if existing.AvatarFilename != nil {
		s.deleteAvatarFile(*existing.AvatarFilename)
	}
	if err := s.store.DeleteCharacter(id); err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleServeCharacterAvatar(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	char, err := s.store.GetCharacter(id)
	if notFoundOr500(w, err) {
		return
	}
	if char.AvatarFilename == nil {
		writeError(w, http.StatusNotFound, "no avatar")
		return
	}
	s.serveAvatarFile(w, r, *char.AvatarFilename)
}

func (s *Server) handleUploadCharacterAvatar(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	existing, err := s.store.GetCharacter(id)
	if notFoundOr500(w, err) {
		return
	}
	if existing.CreatedBy != user.ID && !user.IsAdmin && existing.Visibility != "readwrite" {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	data, ext, err := receiveAvatar(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	prefix := fmt.Sprintf("character-%d", id)
	filename, err := s.writeAvatar(prefix, data, ext)
	if err != nil {
		internalError(w, err)
		return
	}
	if err := s.store.SetCharacterAvatar(id, filename); err != nil {
		internalError(w, err)
		return
	}
	log.Printf("Uploading character avatar id=%d crop=%q user_id=%d", id, r.URL.Query().Get("crop"), user.ID)
	writeJSON(w, http.StatusOK, map[string]any{"has_avatar": true})
}

func (s *Server) handleDeleteCharacterAvatar(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	existing, err := s.store.GetCharacter(id)
	if notFoundOr500(w, err) {
		return
	}
	if existing.CreatedBy != user.ID && !user.IsAdmin && existing.Visibility != "readwrite" {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	log.Printf("Deleting character avatar id=%d user_id=%d", id, user.ID)
	if existing.AvatarFilename != nil {
		s.deleteAvatarFile(*existing.AvatarFilename)
	}
	if err := s.store.ClearCharacterAvatar(id); err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSetDefaultCharacter(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	char, err := s.store.GetCharacter(id)
	if notFoundOr500(w, err) {
		return
	}
	if char.Visibility == "private" {
		writeError(w, http.StatusBadRequest, "cannot set a private character as the default")
		return
	}
	if char.IsDisabled {
		writeError(w, http.StatusBadRequest, "cannot set a disabled character as the default")
		return
	}
	log.Printf("Setting default character id=%d name=%q", id, char.Name)
	if err := s.store.SetDefaultCharacter(id); err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSetCharacterPlacement lets an admin recommend a character (silver star
// in the picker's top section) or disable it (hidden from every picker, no new
// conversations, but kept). Omitted fields keep their current value.
func (s *Server) handleSetCharacterPlacement(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	char, err := s.store.GetCharacter(id)
	if notFoundOr500(w, err) {
		return
	}
	var req struct {
		Recommended *bool `json:"recommended"`
		Disabled    *bool `json:"disabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	recommended, disabled := char.IsRecommended, char.IsDisabled
	if req.Recommended != nil {
		recommended = *req.Recommended
	}
	if req.Disabled != nil {
		disabled = *req.Disabled
	}
	if disabled && char.IsDefault {
		writeError(w, http.StatusBadRequest, "cannot disable the default character — choose another default first")
		return
	}
	if disabled {
		recommended = false
	}
	if recommended && char.Visibility == "private" {
		writeError(w, http.StatusBadRequest, "cannot recommend a private character")
		return
	}
	log.Printf("Setting character placement id=%d name=%q recommended=%t disabled=%t admin_id=%d", id, char.Name, recommended, disabled, currentUser(r).ID)
	if err := s.store.SetCharacterPlacement(id, recommended, disabled); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"is_recommended": recommended, "is_disabled": disabled})
}

// refuseDisabledCharacter writes a 400 and returns true if id names a disabled
// character, for handlers that would start using it.
func (s *Server) refuseDisabledCharacter(w http.ResponseWriter, id int64) bool {
	char, err := s.store.GetCharacter(id)
	if err != nil || !char.IsDisabled {
		return false // missing characters fail later with their usual error
	}
	writeError(w, http.StatusBadRequest, fmt.Sprintf("%s is disabled", char.Name))
	return true
}

func (s *Server) handleClearDefaultCharacter(w http.ResponseWriter, r *http.Request) {
	log.Println("Clearing default character")
	if err := s.store.ClearDefaultCharacter(); err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func validVisibility(v string) bool {
	return v == "private" || v == "readonly" || v == "readwrite"
}
